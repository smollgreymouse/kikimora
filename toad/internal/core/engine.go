package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

// RecoveryDriver is the only contract the product controller needs from
// platform and protocol adapters. Drivers own resources; core owns ordering.
type RecoveryDriver interface {
	ObserveRoutes(context.Context, string) error
	Park(context.Context, string) error
	Withdraw(context.Context, string) error
	Quiesce(context.Context, string) error
	ApplyEndpoint(context.Context, string) error
	Rebind(context.Context, string) error
	StartTransport(context.Context, string) error
	// ReloadConfig replaces the Toad process so it reads the edited
	// configuration from disk (09G-W5.6). It must never be implemented as a
	// no-op that leaves the old in-memory configuration running.
	ReloadConfig(context.Context, string) error
	Validate(context.Context, string) error
	Publish(context.Context, string) error
	ResyncLeshy(context.Context, string) error
	ObserveRestoration(context.Context, string) error
	// FreezeSelected closes the role's managed selected-route surface:
	// in-flight Ensure transactions finish, new ones are denied, and the
	// stable explicit ownership set is returned. RestoreSelected re-applies
	// the registered destinations of the Ready families onto the current
	// interface; UnfreezeSelected re-opens the surface under a new route
	// generation and always runs last. Legacy (non-managed) drivers may
	// no-op them.
	FreezeSelected(context.Context, string) error
	// WithdrawSelected removes only the exact registered selected
	// identities after every record's park is proven present (08D1 §7.3);
	// the park then becomes the winning same-prefix protection. Legacy
	// (non-managed) drivers may no-op it.
	WithdrawSelected(context.Context, string) error
	RestoreSelected(context.Context, string) error
	UnfreezeSelected(context.Context, string) error
	// ReleaseResources removes every resource the driver owns for the role as
	// part of an explicit disconnect: the Leshy publication, the endpoint
	// policy (rules, host routes and the table sentinels when this role is the
	// last owner), the fail-closed parks and the ownership checkpoint. An
	// incomplete release must return an error, never a clean result.
	ReleaseResources(context.Context, string) error
}

type Engine struct {
	Controller *Controller
	Driver     RecoveryDriver
	// Cancelled, when set, is consulted before every product-state commit and
	// between recovery steps. An aborted transaction (operator disconnect,
	// role replacement) must leave the role state untouched instead of
	// overwriting the terminal state the cancellation just published.
	Cancelled func() bool
	// ManagedSelectedRoutes reports whether the role runs the managed
	// selected-route backend; when it does, recovery wraps the sequence in
	// Freeze/Restore/UnfreezeSelected and parks from the explicit registry.
	ManagedSelectedRoutes func(role string) bool
}

// Recover selects the least disruptive action from the current Toad capability
// report and underlay identity. Protocol names never enter this decision.
func (e Engine) Recover(ctx context.Context, role string, operation, epoch uint64) error {
	if e.Controller == nil || e.Driver == nil {
		return fmt.Errorf("recovery engine is not configured")
	}
	if _, ok := e.Controller.Role(role); !ok {
		return fmt.Errorf("unknown role %q", role)
	}
	current, ok := e.Controller.Role(role)
	if !ok {
		return fmt.Errorf("unknown role %q", role)
	}
	underlay := e.Controller.Snapshot().Underlay
	action := SelectTransportAction(current, underlay, current.Toad.Capabilities)
	return e.runRecovery(ctx, role, operation, epoch, action)
}

// runRecovery is the one recovery implementation: it selects the sequence for
// the action (managed or legacy) and commits the resulting product state.
func (e Engine) runRecovery(
	ctx context.Context,
	role string,
	operation, epoch uint64,
	action RecoveryAction,
) error {
	if e.Controller == nil || e.Driver == nil {
		return fmt.Errorf("recovery engine is not configured")
	}
	current, ok := e.Controller.Role(role)
	if !ok {
		return fmt.Errorf("unknown role %q", role)
	}
	steps := RecoverySequenceForAction(action)
	if e.ManagedSelectedRoutes != nil && e.ManagedSelectedRoutes(role) {
		steps = ManagedRecoverySequenceForAction(action)
	}
	if len(steps) == 0 {
		return nil
	}
	state := &current
	cancelled := e.Cancelled
	work := func(ctx context.Context, step RecoveryStep) error {
		if cancelled != nil && cancelled() {
			return ErrRecoveryCancelled
		}
		if err := e.dispatchRecoveryStep(ctx, role, step); err != nil {
			return err
		}
		// R2 (08D1 post-739e1ab audit): the tagged test barrier lives at the
		// step boundary — only after the driver method completed successfully
		// and before the next step advances. The default build is a no-op.
		return processRecoveryBarrier(ctx, role, step)
	}
	if err := RunRecoverySteps(ctx, state, operation, epoch, steps, work); err != nil {
		if errors.Is(err, ErrRecoveryCancelled) || (cancelled != nil && cancelled()) {
			// The transaction was aborted (operator disconnect, role
			// replacement). The canceller owns the role's terminal state;
			// committing anything here would overwrite it — most importantly
			// the Stopped state an explicit disconnect just published.
			return err
		}
		failedState := RoleFailed
		switch {
		case errors.Is(err, parking.ErrRoutesStillParked):
			failedState = RoleRecovering
		case errors.Is(err, ErrValidationPending):
			failedState = RoleRecovering
		case errors.Is(err, ErrUnderlayPathUnavailable):
			// Underlay convergence may expose one address family before the
			// family required by this endpoint. Keep the role recoverable so a
			// later material underlay epoch can replay endpoint reconciliation.
			failedState = RoleRecovering
		case errors.Is(err, ErrEndpointResolutionPending):
			// DNS may lag behind link/address convergence. Keep the role in the
			// recovery state so the next material underlay epoch can retry it.
			failedState = RoleRecovering
		case errors.Is(err, ErrToadRestartPending):
			// A full process replacement has begun successfully. The old
			// generation is invalidated; the replacement will continue through the
			// normal RouteReady -> validation -> activation path.
			failedState = RoleStarting
		}
		_ = e.Controller.SetRecovery(role, state.Recovery, failedState, state.Recovery.LastError)
		return err
	}
	if cancelled != nil && cancelled() {
		return ErrRecoveryCancelled
	}
	_ = e.Controller.SetRecovery(role, state.Recovery, RoleReady, "recovery complete")
	return nil
}

// RecoverAction runs one explicit recovery action for a role (09G-W5.6). It
// shares the whole implementation with Recover so ordering, cancellation and
// product-state commits cannot drift between a policy-driven recovery and an
// operator-driven reconfiguration.
func (e Engine) RecoverAction(
	ctx context.Context,
	role string,
	operation, epoch uint64,
	action RecoveryAction,
) error {
	return e.runRecovery(ctx, role, operation, epoch, action)
}

// dispatchRecoveryStep runs the one RecoveryDriver method the step names.
func (e Engine) dispatchRecoveryStep(ctx context.Context, role string, step RecoveryStep) error {
	switch step {
	case RecoveryObserveRoutes:
		return e.Driver.ObserveRoutes(ctx, role)
	case RecoveryPark:
		return e.Driver.Park(ctx, role)
	case RecoveryWithdrawSelected:
		return e.Driver.WithdrawSelected(ctx, role)
	case RecoveryWithdraw:
		return e.Driver.Withdraw(ctx, role)
	case RecoveryQuiesce:
		return e.Driver.Quiesce(ctx, role)
	case RecoveryApplyEndpoint:
		return e.Driver.ApplyEndpoint(ctx, role)
	case RecoveryRebind:
		return e.Driver.Rebind(ctx, role)
	case RecoveryStartTransport:
		return e.Driver.StartTransport(ctx, role)
	case RecoveryReloadConfig:
		return e.Driver.ReloadConfig(ctx, role)
	case RecoveryValidate:
		return e.Driver.Validate(ctx, role)
	case RecoveryPublish:
		return e.Driver.Publish(ctx, role)
	case RecoveryResyncLeshy:
		return e.Driver.ResyncLeshy(ctx, role)
	case RecoveryObserveRestore:
		return e.Driver.ObserveRestoration(ctx, role)
	case RecoveryFreezeSelected:
		return e.Driver.FreezeSelected(ctx, role)
	case RecoveryRestoreSelected:
		return e.Driver.RestoreSelected(ctx, role)
	case RecoveryUnfreezeSelected:
		return e.Driver.UnfreezeSelected(ctx, role)
	default:
		return fmt.Errorf("unknown recovery step %q", step)
	}
}

// SelectTransportAction uses only the Toad capability report and underlay
// identity, never protocol names.
func SelectTransportAction(role RoleRuntime, underlay netstate.Snapshot, caps toadctl.Capabilities) RecoveryAction {
	return DecideRole(role, underlay, caps)
}
