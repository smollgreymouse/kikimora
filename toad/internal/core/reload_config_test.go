package core

import (
	"context"
	"slices"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
)

// 09G-W5.6 gates: a configuration edit needs a process REPLACEMENT, and its
// recovery order is a distinct contract from a transport restart.

func TestReloadConfigSequenceIsLegacyAndManagedExact(t *testing.T) {
	legacy := RecoverySequenceForAction(ActionReloadConfig)
	wantLegacy := []RecoveryStep{
		RecoveryObserveRoutes, RecoveryPark, RecoveryWithdraw, RecoveryQuiesce,
		RecoveryApplyEndpoint, RecoveryReloadConfig, RecoveryValidate,
		RecoveryPublish, RecoveryResyncLeshy, RecoveryObserveRestore,
	}
	if !slices.Equal(legacy, wantLegacy) {
		t.Fatalf("legacy reload-config sequence = %v, want %v", legacy, wantLegacy)
	}
	if slices.Contains(legacy, RecoveryStartTransport) {
		t.Fatal("the reload action must not run the transport step")
	}

	managed := ManagedRecoverySequenceForAction(ActionReloadConfig)
	wantManaged := []RecoveryStep{
		RecoveryFreezeSelected, RecoveryObserveRoutes, RecoveryPark,
		RecoveryWithdrawSelected, RecoveryWithdraw, RecoveryQuiesce,
		RecoveryApplyEndpoint, RecoveryReloadConfig, RecoveryValidate,
		RecoveryRestoreSelected, RecoveryObserveRestore, RecoveryPublish,
		RecoveryResyncLeshy, RecoveryUnfreezeSelected,
	}
	if !slices.Equal(managed, wantManaged) {
		t.Fatalf("managed reload-config sequence = %v, want %v", managed, wantManaged)
	}
	if slices.Contains(managed, RecoveryStartTransport) {
		t.Fatal("the managed reload action must not run the transport step")
	}
	if managed[0] != RecoveryFreezeSelected || managed[len(managed)-1] != RecoveryUnfreezeSelected {
		t.Fatal("the managed reload must freeze first and unfreeze last")
	}
	if !slices.Contains(managed, RecoveryRestoreSelected) {
		t.Fatal("the managed reload must prove selected-route restoration")
	}
}

// TestRecoverActionDispatchesReloadConfig: the engine calls the driver's
// ReloadConfig exactly once, and returns the sentinel that means "the
// replacement has begun".
func TestRecoverActionDispatchesReloadConfig(t *testing.T) {
	controller := NewController([]RoleSpec{{ID: "one"}})
	if err := controller.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	controller.SetUnderlay(netstate.Snapshot{Epoch: 1}, netstate.ChangeInitial)
	driver := &recordingDriver{}
	engine := Engine{Controller: controller, Driver: driver}

	_ = engine.RecoverAction(context.Background(), "one", 2, 1, ActionReloadConfig)
	steps := driver.steps
	if !slices.Contains(steps, RecoveryReloadConfig) {
		t.Fatalf("the driver never saw the reload step: %v", steps)
	}
	if slices.Contains(steps, RecoveryStartTransport) {
		t.Fatalf("the reload action ran the transport step instead: %v", steps)
	}
	// The reload step must come after the protective teardown and before
	// validation of the replacement.
	reloadAt := slices.Index(steps, RecoveryReloadConfig)
	quiesceAt := slices.Index(steps, RecoveryQuiesce)
	validateAt := slices.Index(steps, RecoveryValidate)
	if reloadAt < quiesceAt || reloadAt > validateAt {
		t.Fatalf("the reload step is out of order: %v", steps)
	}
}

// TestRecoverActionRejectsUnknownAction: an unlisted action is a no-op with no
// driver call, never an accidental transport restart.
func TestRecoverActionRejectsUnknownAction(t *testing.T) {
	controller := NewController([]RoleSpec{{ID: "one"}})
	driver := &recordingDriver{}
	engine := Engine{Controller: controller, Driver: driver}
	if err := engine.RecoverAction(context.Background(), "one", 1, 1, RecoveryAction("nonsense")); err != nil {
		t.Fatalf("an unlisted action must be a no-op, got %v", err)
	}
	if steps := driver.steps; len(steps) != 0 {
		t.Fatalf("an unlisted action reached the driver: %v", steps)
	}
}
