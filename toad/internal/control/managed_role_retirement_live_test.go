package control

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A live managed role removal restarts Leshy while its own fence closes route
// authority. That reload used to be the ordinary one, which the startup gate
// refuses ("permit-absent") until systemd gives up; the removal then stopped
// at resources_clean with the TOML already gone, stayed pending until the
// next core start and refused every further removal (R8A, W6.7 row 17,
// traced on the lab VM 2026-12-12).
func TestLiveManagedRoleRemovalReloadsOnItsOwnPermit(t *testing.T) {
	fixture := prepareManagedRetirementCrashFixture(t, t.TempDir())
	driver := &managedRetirementCrashDriver{ledgerPath: fixture.resourceLedgerPath}
	paths := []string{fixture.keepPath, fixture.retiringPath}
	var leshy *ownerChangeLeshy
	manager, _ := openManagedRetirementCrashManager(t, fixture, paths,
		func(ctx context.Context) error { return leshy.reload(ctx) }, driver)
	defer manager.Close()

	binary := filepath.Join(t.TempDir(), "leshy-test-binary")
	if err := os.WriteFile(binary, []byte("leshy test binary identity\n"), 0o700); err != nil {
		t.Fatalf("write fake Leshy binary: %v", err)
	}
	leshy = &ownerChangeLeshy{manager: manager, binary: binary}
	manager.SetStartupLeshyObserver(leshy)

	manager.mu.Lock()
	role := manager.roles["retiring"]
	role.enabled = true
	role.process = &fakeProcess{done: make(chan error, 1)}
	manager.managedSelectedRoles["retiring"] = true
	keep := manager.roles["keep"]
	keep.enabled = true
	manager.managedSocket = "/run/kikimora/core.sock"
	manager.startupReady = true
	manager.mu.Unlock()
	for _, name := range []string{"retiring", "keep"} {
		if err := manager.product.SetRoleDesired(context.Background(), name, true); err != nil {
			t.Fatalf("seed desired role %q: %v", name, err)
		}
	}
	manager.mu.Lock()
	desired := manager.desiredStateLocked()
	store := manager.desiredStore
	manager.mu.Unlock()
	if store == nil {
		t.Fatal("managed retirement fixture has no desired-state store")
	}
	if err := store.Save(context.Background(), desired); err != nil {
		t.Fatalf("persist desired roles: %v", err)
	}
	manager.policyMu.Lock()
	proofErr := manager.publishDesiredDefaultPolicyProofLocked(context.Background())
	manager.policyMu.Unlock()
	if proofErr != nil {
		t.Fatalf("prove the seeded managed desired/default state: %v", proofErr)
	}
	manager.selectedRoutes.SetRouteAuthorityReady()
	manager.mu.Lock()
	manager.leshyConfigPath = filepath.Join(fixture.runtimeDir, "leshy.toml")
	manager.mu.Unlock()

	message, err := manager.RemoveTunnelCtx(context.Background(), "retiring")
	if err != nil {
		t.Fatalf("live removal: %v", err)
	}
	if message != "removed retiring" {
		t.Fatalf("removal message = %q, want a completed removal", message)
	}
	if leshy.refusals != 0 || !slices.Equal(leshy.kinds, []string{"managed-role-retirement"}) {
		t.Fatalf("gate refusals = %d, permits consumed = %v; want one managed-role-retirement permit and no refusal",
			leshy.refusals, leshy.kinds)
	}
	record, err := readManagedRoleLifecycle(fixture.stateDir)
	if err != nil {
		t.Fatalf("read lifecycle after the removal: %v", err)
	}
	if _, found := findManagedRoleRetirement(record, "retiring"); found {
		t.Fatalf("the completed removal left its tombstone: %+v", record.Retirements)
	}
	manager.mu.Lock()
	_, retiringLoaded := manager.roles["retiring"]
	_, keepLoaded := manager.roles["keep"]
	quarantine := manager.policyAuthorityError
	manager.mu.Unlock()
	if retiringLoaded || !keepLoaded || quarantine != "" {
		t.Fatalf("after the removal: retiring loaded=%v keep loaded=%v quarantine=%q",
			retiringLoaded, keepLoaded, quarantine)
	}
	if snapshot := manager.Snapshot(); !snapshot.RouteAuthorityReady {
		t.Fatalf("route authority is not ready after a completed removal: %s", snapshot.RouteAuthorityError)
	}
}
