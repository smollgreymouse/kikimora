package core

import (
	"context"
	"errors"
)

// RecoveryWork is the dependency-injected boundary for route, Toad and Leshy
// drivers. Keeping each step visible makes recovery auditable and retryable.
type RecoveryWork func(context.Context, RecoveryStep) error

// RecoverySequence is deliberately protocol-neutral; capability selection is
// done by the caller before choosing the transport step.
func RecoverySequence() []RecoveryStep {
	return []RecoveryStep{
		RecoveryObserveRoutes,
		RecoveryPark,
		RecoveryWithdraw,
		RecoveryQuiesce,
		RecoveryApplyEndpoint,
		RecoveryStartTransport,
		RecoveryValidate,
		RecoveryPublish,
		RecoveryResyncLeshy,
		RecoveryObserveRestore,
	}
}

// RecoverySequenceForAction keeps the safety boundary explicit while allowing
// the capability selector to avoid disruptive work for a healthy resume.
func RecoverySequenceForAction(action RecoveryAction) []RecoveryStep {
	switch action {
	case ActionValidate:
		return []RecoveryStep{RecoveryValidate}
	case ActionRebind:
		return []RecoveryStep{
			RecoveryObserveRoutes,
			RecoveryPark,
			RecoveryWithdraw,
			RecoveryQuiesce,
			RecoveryApplyEndpoint,
			RecoveryRebind,
			RecoveryValidate,
			RecoveryPublish,
			RecoveryResyncLeshy,
			RecoveryObserveRestore,
		}
	case ActionRestartTransport:
		return []RecoveryStep{
			RecoveryObserveRoutes,
			RecoveryPark,
			RecoveryWithdraw,
			RecoveryQuiesce,
			RecoveryApplyEndpoint,
			RecoveryStartTransport,
			RecoveryValidate,
			RecoveryPublish,
			RecoveryResyncLeshy,
			RecoveryObserveRestore,
		}
	case ActionRestartToad:
		return RecoverySequence()
	case ActionReloadConfig:
		// 09G-W5.6: the same protective order as a transport restart, but the
		// process is REPLACED so the new TOML reaches the protocol stack.
		return []RecoveryStep{
			RecoveryObserveRoutes,
			RecoveryPark,
			RecoveryWithdraw,
			RecoveryQuiesce,
			RecoveryApplyEndpoint,
			RecoveryReloadConfig,
			RecoveryValidate,
			RecoveryPublish,
			RecoveryResyncLeshy,
			RecoveryObserveRestore,
		}
	default:
		return nil
	}
}

// RunRecovery records the current step before invoking its driver. A failed
// step leaves the role unpublished/parked state to the caller and preserves
// enough identity to resume after a core restart.
func RunRecovery(ctx context.Context, role *RoleRuntime, operation, epoch uint64, work RecoveryWork) error {
	return RunRecoverySteps(ctx, role, operation, epoch, RecoverySequence(), work)
}

func RunRecoverySteps(ctx context.Context, role *RoleRuntime, operation, epoch uint64, steps []RecoveryStep, work RecoveryWork) error {
	if role == nil || work == nil {
		return errors.New("recovery role and work are required")
	}
	role.Recovery.Operation = operation
	role.Recovery.Epoch = epoch
	role.Recovery.Attempt++
	for _, step := range steps {
		role.Recovery.Step = step
		role.Recovery.LastError = ""
		if err := work(ctx, step); err != nil {
			role.Recovery.LastError = err.Error()
			return err
		}
	}
	role.Recovery.Step = ""
	role.Recovery.LastError = ""
	return nil
}

// ManagedRecoverySequenceForAction is the managed selected-route order
// (08D §8): the freeze comes first and closes the legacy baseline/delta
// race; the restore runs after validation brought the families back; the
// unfreeze happens last, under a new route generation. Even the least
// disruptive managed action (validate) finishes with Restore + ObserveRestore
// so a checkpointed or mid-cycle park transaction always gets its §7.5 proof
// instead of a silent Ready.
func ManagedRecoverySequenceForAction(action RecoveryAction) []RecoveryStep {
	switch action {
	case ActionValidate:
		// The least disruptive managed recovery still owns the park proof:
		// a role can carry a checkpointed or mid-cycle park transaction, and
		// the §7.5 cleanup cannot prove restoration until the exact row is
		// back. Restore re-applies verified parkless rows without churn
		// (skip) and reinstates withdrawn parked rows; ObserveRestore then
		// proves and retires the park or keeps the role recovering.
		return []RecoveryStep{RecoveryValidate, RecoveryRestoreSelected, RecoveryObserveRestore}
	case ActionRebind:
		return []RecoveryStep{
			RecoveryFreezeSelected,
			RecoveryObserveRoutes,
			RecoveryPark,
			RecoveryWithdrawSelected,
			RecoveryWithdraw,
			RecoveryQuiesce,
			RecoveryApplyEndpoint,
			RecoveryRebind,
			RecoveryValidate,
			RecoveryRestoreSelected,
			RecoveryObserveRestore,
			RecoveryPublish,
			RecoveryResyncLeshy,
			RecoveryUnfreezeSelected,
		}
	case ActionRestartTransport:
		return []RecoveryStep{
			RecoveryFreezeSelected,
			RecoveryObserveRoutes,
			RecoveryPark,
			RecoveryWithdrawSelected,
			RecoveryWithdraw,
			RecoveryQuiesce,
			RecoveryApplyEndpoint,
			RecoveryStartTransport,
			RecoveryValidate,
			RecoveryRestoreSelected,
			RecoveryObserveRestore,
			RecoveryPublish,
			RecoveryResyncLeshy,
			RecoveryUnfreezeSelected,
		}
	case ActionRestartToad:
		return []RecoveryStep{
			RecoveryFreezeSelected,
			RecoveryObserveRoutes,
			RecoveryPark,
			RecoveryWithdrawSelected,
			RecoveryWithdraw,
			RecoveryQuiesce,
			RecoveryApplyEndpoint,
			RecoveryStartTransport,
			RecoveryValidate,
			RecoveryRestoreSelected,
			RecoveryObserveRestore,
			RecoveryPublish,
			RecoveryResyncLeshy,
			RecoveryUnfreezeSelected,
		}
	case ActionReloadConfig:
		// 09G-W5.6 managed order: freeze closes the selected-route surface,
		// the park/withdraw pair protects existing traffic, reload-config
		// replaces the process so the edited TOML is the running one, and the
		// restore/unfreeze tail proves the destinations came back.
		return []RecoveryStep{
			RecoveryFreezeSelected,
			RecoveryObserveRoutes,
			RecoveryPark,
			RecoveryWithdrawSelected,
			RecoveryWithdraw,
			RecoveryQuiesce,
			RecoveryApplyEndpoint,
			RecoveryReloadConfig,
			RecoveryValidate,
			RecoveryRestoreSelected,
			RecoveryObserveRestore,
			RecoveryPublish,
			RecoveryResyncLeshy,
			RecoveryUnfreezeSelected,
		}
	default:
		return nil
	}
}
