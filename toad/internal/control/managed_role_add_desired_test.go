package control

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A staged managed role is promoted at startup. Like a live add, it joins the
// durable desired state, explicitly false. Without that entry the all-off
// drain replayed after the promotion compares the in-memory desired set
// (which carries the new role) with a durable state that lacks it, and the
// core refuses to start (R8A, W6.7 row 12 after a DISCONNECT, crash loop on
// the lab VM 2026-12-12: "durable desired state does not match the in-memory
// all-off policy").
func TestStagedManagedRoleAddJoinsTheDurableDesiredState(t *testing.T) {
	fixture := prepareManagedRetirementCrashFixture(t, t.TempDir())
	paths := []string{fixture.keepPath, fixture.retiringPath}
	manager, _ := openManagedRetirementCrashManager(t, fixture, paths,
		func(context.Context) error { return nil }, &managedRetirementCrashDriver{ledgerPath: fixture.resourceLedgerPath})
	defer manager.Close()

	data, err := os.ReadFile(fixture.retiringPath)
	if err != nil {
		t.Fatalf("read staged role TOML: %v", err)
	}
	add := managedRoleAdd{
		OperationID: "0123456789abcdef0123456789abcdef", Role: "retiring", Zone: "retiring-zone",
		ActivationID: lifecycleTestActivation, Generation: 1, ConfigSHA256: managedRoleConfigHash(data),
	}
	store := FileDesiredStateStore{Path: filepath.Join(fixture.stateDir, "desired.json")}
	manager.SetDesiredStateStore(store)
	if err := store.Save(context.Background(), PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default", Roles: map[string]bool{"keep": false},
	}); err != nil {
		t.Fatalf("write the durable desired state without the staged role: %v", err)
	}

	// The durable record of a staged add, as a live import leaves it.
	if err := writeManagedRoleLifecycle(fixture.stateDir, managedRoleLifecycleRecord{
		Schema: managedRoleLifecycleSchema, Adds: []managedRoleAdd{add},
	}); err != nil {
		t.Fatalf("write the staged-add record: %v", err)
	}
	if err := manager.ResumeManagedRoleRetirements(context.Background()); err != nil {
		t.Fatalf("promote the staged add: %v", err)
	}

	durable, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("load the durable desired state after the promotion: %v", err)
	}
	if enabled, present := durable.Roles["retiring"]; !present || enabled {
		t.Fatalf("durable desired roles after the promotion = %v, want the staged role present and false", durable.Roles)
	}
}
