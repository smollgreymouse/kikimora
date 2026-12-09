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

// DisconnectAllResourceReleaser retains the activation-fenced empty selected-
// route checkpoint after the role has been drained. DisconnectAll uses this
// capability so a following ConnectAll can prove the durable all-off baseline;
// ordinary disconnect and graceful process shutdown continue to retire the
// checkpoint.
type DisconnectAllResourceReleaser interface {
	ReleaseResourcesForDisconnectAll(context.Context, string) error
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
	ctx = WithRecoveryAttemptUnderlay(ctx, underlay)
	return e.runRecovery(ctx, role, operation, epoch, action, false)
}

// runRecovery is the one recovery implementation: it selects the sequence for
// the action (managed or legacy) and commits the resulting product state.
func (e Engine) runRecovery(
	ctx context.Context,
	role string,
	operation, epoch uint64,
	action RecoveryAction,
	deferReadyCommit bool,
) error {
	if e.Controller == nil || e.Driver == nil {
		return fmt.Errorf("recovery engine is not configured")
	}
	if _, ok := e.Controller.Role(role); !ok {
		return fmt.Errorf("unknown role %q", role)
	}
	steps := RecoverySequenceForAction(action)
	if e.ManagedSelectedRoutes != nil && e.ManagedSelectedRoutes(role) {
		steps = ManagedRecoverySequenceForAction(action)
	}
	if len(steps) == 0 {
		return nil
	}
	return e.runRecoverySteps(ctx, role, operation, epoch, steps, deferReadyCommit, nil)
}

// RecoverManagedReplacementDeferredReady resumes a replacement after its new
// Toad has published RouteReady. The supplied finalizer owns the explicit last
// UnfreezeSelected step, so the step barrier cannot fire before the selected
// route and product Ready commit succeeds.
func (e Engine) RecoverManagedReplacementDeferredReady(
	ctx context.Context,
	role string,
	operation, epoch uint64,
	finalize func(context.Context, string) error,
) error {
	if e.ManagedSelectedRoutes == nil || !e.ManagedSelectedRoutes(role) {
		return fmt.Errorf("managed replacement continuation requires managed selected routes for %q", role)
	}
	if finalize == nil {
		return fmt.Errorf("managed replacement continuation requires its atomic finalizer")
	}
	steps := []RecoveryStep{
		RecoveryValidate,
		RecoveryRestoreSelected,
		RecoveryObserveRestore,
		RecoveryPublish,
		RecoveryResyncLeshy,
		RecoveryUnfreezeSelected,
	}
	return e.runRecoverySteps(ctx, role, operation, epoch, steps, true, finalize)
}

func (e Engine) runRecoverySteps(
	ctx context.Context,
	role string,
	operation, epoch uint64,
	steps []RecoveryStep,
	deferReadyCommit bool,
	finalizeUnfreeze func(context.Context, string) error,
) error {
	if e.Controller == nil || e.Driver == nil {
		return fmt.Errorf("recovery engine is not configured")
	}
	current, ok := e.Controller.Role(role)
	if !ok {
		return fmt.Errorf("unknown role %q", role)
	}
	if len(steps) == 0 {
		return nil
	}
	attemptUnderlay, ok := RecoveryAttemptUnderlay(ctx)
	if !ok {
		attemptUnderlay = e.Controller.Snapshot().Underlay
		ctx = WithRecoveryAttemptUnderlay(ctx, attemptUnderlay)
	}
	underlayStillCurrent := func() bool {
		return e.Controller.Snapshot().Underlay.Epoch == attemptUnderlay.Epoch
	}
	state := &current
	cancelled := e.Cancelled
	finalized := false
	work := func(ctx context.Context, step RecoveryStep) error {
		if cancelled != nil && cancelled() {
			return ErrRecoveryCancelled
		}
		if recoveryStepRequiresCurrentUnderlay(step) && !underlayStillCurrent() {
			return ErrUnderlayChanged
		}
		finalizeStep := finalizeUnfreeze != nil && step == RecoveryUnfreezeSelected
		var err error
		if finalizeStep {
			err = finalizeUnfreeze(ctx, role)
		} else {
			err = e.dispatchRecoveryStep(ctx, role, step)
		}
		if err != nil {
			return err
		}
		if finalizeStep {
			// The callback atomically verified the same reservation/underlay and
			// committed Ready plus admission reopening. Do not treat consumption of
			// that reservation as cancellation after the terminal commit.
			finalized = true
		} else if recoveryStepRequiresCurrentUnderlay(step) && !underlayStillCurrent() {
			return ErrUnderlayChanged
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
		case errors.Is(err, ErrUnderlayChanged):
			// A newer material underlay arrived while this attempt was in flight.
			// Keep the role recoverable; its owner will replay endpoint and transport
			// steps against the latest snapshot before publication or admission.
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
	if finalized {
		return nil
	}
	if !underlayStillCurrent() {
		state.Recovery.Step = RecoveryApplyEndpoint
		state.Recovery.LastError = ErrUnderlayChanged.Error()
		_ = e.Controller.SetRecovery(role, state.Recovery, RoleRecovering, state.Recovery.LastError)
		return ErrUnderlayChanged
	}
	if cancelled != nil && cancelled() {
		return ErrRecoveryCancelled
	}
	if !deferReadyCommit {
		_ = e.Controller.SetRecovery(role, state.Recovery, RoleReady, "recovery complete")
	}
	return nil
}

func recoveryStepRequiresCurrentUnderlay(step RecoveryStep) bool {
	switch step {
	case RecoveryApplyEndpoint, RecoveryRebind, RecoveryStartTransport, RecoveryReloadConfig,
		RecoveryValidate, RecoveryRestoreSelected, RecoveryObserveRestore,
		RecoveryPublish, RecoveryResyncLeshy, RecoveryUnfreezeSelected:
		return true
	default:
		return false
	}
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
	return e.runRecovery(ctx, role, operation, epoch, action, false)
}

// RecoverActionDeferredReady runs one managed recovery action but leaves the
// product role Recovering when its steps succeed. The manager that owns the
// selected-route reservation commits Ready only after its final route and
// publication proof; ordinary Recover and RecoverAction keep their existing
// commit behavior.
func (e Engine) RecoverActionDeferredReady(
	ctx context.Context,
	role string,
	operation, epoch uint64,
	action RecoveryAction,
) error {
	if action != ActionValidate && action != ActionRestartToad {
		return fmt.Errorf("deferred-ready recovery does not support action %q", action)
	}
	if e.ManagedSelectedRoutes == nil || !e.ManagedSelectedRoutes(role) {
		return fmt.Errorf("deferred-ready recovery requires managed selected routes for %q", role)
	}
	return e.runRecovery(ctx, role, operation, epoch, action, true)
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
