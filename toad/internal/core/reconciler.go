package core

import (
	"context"

	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

type RecoveryAction string

const (
	ActionStop             RecoveryAction = "stop"
	ActionWaitForUnderlay  RecoveryAction = "wait-for-underlay"
	ActionValidate         RecoveryAction = "validate"
	ActionRebind           RecoveryAction = "rebind"
	ActionRestartTransport RecoveryAction = "restart-transport"
	ActionRestartToad      RecoveryAction = "restart-toad"
	// ActionReloadConfig always REPLACES the Toad process so it reads the new
	// configuration from disk (09G-W5.6). Ordinary RestartTransport may leave a
	// process running with its old loaded TOML, which is why the config-edit
	// path cannot reuse it.
	ActionReloadConfig RecoveryAction = "reload-config"
	ActionNone         RecoveryAction = "none"
)

func DecideRole(r RoleRuntime, underlay netstate.Snapshot, caps toadctl.Capabilities) RecoveryAction {
	if !r.Desired {
		return ActionStop
	}
	if underlay.IPv4 == nil && underlay.IPv6 == nil {
		return ActionWaitForUnderlay
	}
	if r.State == RoleStopped || r.State == RoleFailed {
		return ActionRestartToad
	}
	if r.State == RoleValidating {
		return ActionValidate
	}
	if r.State == RoleRecovering && r.ToadGeneration != 0 && !r.Toad.RouteReady {
		// Structural route-target loss is not an underlay rebind. Rebind only
		// acknowledges that endpoint routing moved to a new physical path; it
		// cannot recreate a missing negotiated/configured TUN address. Prefer a
		// transport restart that preserves TUN identity when the backend supports
		// it, otherwise replace the Toad/process so the protocol recreates its
		// owned route target.
		if caps.RestartTransportKeepingTUN {
			return ActionRestartTransport
		}
		return ActionRestartToad
	}
	if r.ToadGeneration != 0 && r.Toad.RouteReady && r.Toad.State == "reconnecting" {
		// The Toad reports a session that was established and has gone stale
		// behind an intact managed route target. Rebind re-acknowledges an
		// underlay binding and Validate only observes; neither recreates a
		// dead session. Prefer a transport restart that preserves TUN identity
		// when supported, otherwise replace the Toad/process.
		if caps.RestartTransportKeepingTUN {
			return ActionRestartTransport
		}
		return ActionRestartToad
	}
	if r.ValidatedEpoch != underlay.Epoch {
		if caps.Rebind {
			return ActionRebind
		}
		if caps.RestartTransportKeepingTUN {
			return ActionRestartTransport
		}
		return ActionRestartToad
	}
	if r.State == RoleReady {
		return ActionNone
	}
	return ActionValidate
}

type Reconciler struct{ Controller *Controller }

func (r Reconciler) UnderlayChanged(old, next netstate.Snapshot, reason netstate.ChangeReason) {
	if r.Controller != nil {
		_ = r.Controller.Submit(context.Background(), UnderlayChanged{Old: old, New: next, Reason: reason})
	}
}
func (r Reconciler) Resume() {
	if r.Controller != nil {
		_ = r.Controller.Submit(context.Background(), ResumeValidation{})
	}
}
func (r Reconciler) Completion(role string, op, epoch uint64, result OperationResult) bool {
	if r.Controller == nil {
		return false
	}
	return r.Controller.Complete(role, op, epoch, result)
}
