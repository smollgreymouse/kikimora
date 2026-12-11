package control

import (
	"context"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// A managed owner whose bypass registry is empty (nothing has been resolved
// since the core started, or every bypass route was already drained) has no
// protected prefix to hand over, so no durable handover journal is written.
// The default-route change must then take the ordinary Leshy reload. It used
// to take the handover reload, whose permit requires exactly that journal:
// "the active owner handover has no matching durable journal", a failed
// rollback and a quarantined policy authority until the next core start
// (R8A, row 11 after a core restart, 2026-12-11).
func TestBypassOwnerWithoutRecordsChangesDefaultThroughOrdinaryReload(t *testing.T) {
	manager, _ := managedBypassManager(t)
	connectBypassRoles(t, manager, "one")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	if got := manager.selectedRoutes.RegistrySnapshot("one"); len(got) != 0 {
		t.Fatalf("the fixture already owns bypass records: %#v", got)
	}

	// Only the ordinary reload is stubbed. The handover reload stays real, so
	// without a journal it fails on the journal read itself, before any
	// service identity is needed.
	manager.reloadHook = nil
	ordinaryReloads := 0
	manager.ordinaryReloadHook = func(context.Context) error {
		ordinaryReloads++
		return nil
	}

	if err := manager.SetBypassMode(config.BypassDirect); err != nil {
		t.Fatalf("SetBypassMode(direct) with no bypass record: %v", err)
	}
	if ordinaryReloads != 1 {
		t.Fatalf("ordinary Leshy reloads = %d, want 1", ordinaryReloads)
	}
	if got := config.ReadBypassMode(manager.bypassConfigPath); got != config.BypassDirect {
		t.Fatalf("durable bypass mode = %q, want direct", got)
	}
	manager.mu.Lock()
	fenced := manager.bypassTransition.Active
	quarantine := manager.policyAuthorityError
	blockers := len(manager.bypassHandoverBlockers)
	manager.mu.Unlock()
	if fenced || quarantine != "" || blockers != 0 {
		t.Fatalf("the change left authority pending: fence=%v quarantine=%q blockers=%d",
			fenced, quarantine, blockers)
	}
}
