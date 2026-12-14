package control

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"sync"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

const bypassReplayActivationID = "0123456789abcdef0123456789abcdef"

type targetVanishAfterParkRemovalFake struct {
	*selectedRoutesFake
}

type bypassHandoverReplayFaults struct {
	*selectedRoutesFake
	mu                           sync.Mutex
	failTargetReconcile          int
	failParkRemoval              int
	failSnapshotAfterParkRemoval int
	failSourceWithdrawAt         int
	sourceWithdrawCalls          int
	failNextSnapshot             bool
}

func (f *bypassHandoverReplayFaults) ReconcileTransferredSelectedRoute(
	ctx context.Context,
	desired routing.SelectedRouteDesired,
	record *routing.SelectedRoute,
	auth routing.HandoverParkAuthorization,
) (routing.SelectedReconcileResult, error) {
	f.mu.Lock()
	if f.failTargetReconcile > 0 {
		f.failTargetReconcile--
		f.mu.Unlock()
		return routing.SelectedReconcileResult{}, errors.New("injected target-route apply failure")
	}
	f.mu.Unlock()
	return f.selectedRoutesFake.ReconcileTransferredSelectedRoute(ctx, desired, record, auth)
}

func (f *bypassHandoverReplayFaults) WithdrawHandoverSourceRoute(
	ctx context.Context,
	record routing.SelectedRoute,
	auth routing.HandoverParkAuthorization,
) error {
	f.mu.Lock()
	f.sourceWithdrawCalls++
	fail := f.failSourceWithdrawAt > 0 && f.sourceWithdrawCalls == f.failSourceWithdrawAt
	f.mu.Unlock()
	if fail {
		return errors.New("injected source-route withdrawal failure")
	}
	return f.selectedRoutesFake.WithdrawHandoverSourceRoute(ctx, record, auth)
}

func (f *bypassHandoverReplayFaults) RemoveManagedPark(
	ctx context.Context,
	role string,
	prefix netip.Prefix,
	park routing.SelectedPark,
) error {
	f.mu.Lock()
	if f.failParkRemoval > 0 {
		f.failParkRemoval--
		f.mu.Unlock()
		return errors.New("injected park-removal failure")
	}
	injectSnapshotFailure := f.failSnapshotAfterParkRemoval > 0
	if injectSnapshotFailure {
		f.failSnapshotAfterParkRemoval--
	}
	f.mu.Unlock()
	if err := f.selectedRoutesFake.RemoveManagedPark(ctx, role, prefix, park); err != nil {
		return err
	}
	if injectSnapshotFailure {
		f.mu.Lock()
		f.failNextSnapshot = true
		f.mu.Unlock()
	}
	return nil
}

func (f *bypassHandoverReplayFaults) SnapshotSelectedRoutes(
	ctx context.Context,
) (map[netip.Prefix][]routing.SelectedKernelRow, error) {
	f.mu.Lock()
	if f.failNextSnapshot {
		f.failNextSnapshot = false
		f.mu.Unlock()
		return nil, errors.New("injected post-removal observation failure")
	}
	f.mu.Unlock()
	return f.selectedRoutesFake.SnapshotSelectedRoutes(ctx)
}

func restartManagedBypassManagerForReplay(
	t *testing.T,
	previous *Manager,
	routes *bypassHandoverReplayFaults,
) *Manager {
	t.Helper()
	previous.mu.Lock()
	paths := []string{previous.roles["one"].configPath, previous.roles["two"].configPath}
	stateDir := previous.stateDir
	routingDir := previous.routingDir
	bypassConfigPath := previous.bypassConfigPath
	leshyConfigPath := previous.leshyConfigPath
	reloadHook := previous.reloadHook
	previous.mu.Unlock()

	restarted, err := NewManager(paths, &fakeLauncher{}, "")
	if err != nil {
		t.Fatalf("recreate manager from persisted handover state: %v", err)
	}
	restarted.monitorCancel()
	t.Cleanup(func() { _ = restarted.Close() })
	restarted.SetStateDir(stateDir)
	restarted.SetDesiredStateStore(FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")})
	restarted.routingDir = routingDir
	restarted.bypassConfigPath = bypassConfigPath
	restarted.leshyConfigPath = leshyConfigPath
	restarted.reloadHook = reloadHook
	restarted.selectedRoutes.SetRoutes(routes)
	restarted.selectedRoutes.SetRouteAuthorityReady()
	restarted.selectedRoutes.SetManagedRoleCheck(func(string) bool { return true })
	restarted.selectedRoutes.SetActivationFence(func(string) (selectedActivationFence, bool) {
		return selectedActivationFence{ActivationID: bypassReplayActivationID, ModeGeneration: 1}, true
	})
	restarted.selectedRoutes.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		runtime := readyRuntime(role, true, true)
		if role == "two" {
			runtime.Toad.IfIndex = 8
		}
		return runtime, true
	}
	restarted.mu.Lock()
	restarted.managedSelectedRoles = map[string]bool{"one": true, "two": true}
	restarted.managedActivationID = bypassReplayActivationID
	restarted.modeGeneration = 1
	restarted.mu.Unlock()
	marker := &managedModeMarker{
		Schema: managedModeMarkerSchema, Socket: "test.sock", CoreVersion: BuildVersion,
		ManagedZones: []string{"one", "two", config.BypassList},
		ActivationID: bypassReplayActivationID, ModeGeneration: 1,
	}
	if err := restarted.restoreManagedCheckpoints(marker); err != nil {
		t.Fatalf("restore handover checkpoints on recreated manager: %v", err)
	}
	return restarted
}

func checkpointParkedBypassOwnerForRecovery(t *testing.T, manager *Manager, route string) {
	t.Helper()
	manager.selectedRoutes.SetActivationFence(func(string) (selectedActivationFence, bool) {
		return selectedActivationFence{ActivationID: bypassReplayActivationID, ModeGeneration: 1}, true
	})
	manager.mu.Lock()
	manager.managedSelectedRoles = map[string]bool{"one": true, "two": true}
	manager.managedActivationID = bypassReplayActivationID
	manager.modeGeneration = 1
	manager.mu.Unlock()
	connectBypassRoles(t, manager, "one")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: route, Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
		t.Fatalf("Ensure checkpoint route: %v", err)
	}
	if _, _, err := manager.selectedRoutes.Freeze(context.Background(), "one"); err != nil {
		t.Fatalf("Freeze source selected routes: %v", err)
	}
	if err := manager.selectedRoutes.ParkRegistered(context.Background(), "one"); err != nil {
		t.Fatalf("Park source selected routes: %v", err)
	}
}

func TestCheckpointOnlyBypassRecoveryUsesCommittedOwnerRestoreTarget(t *testing.T) {
	manager, fake := managedBypassManager(t)
	checkpointParkedBypassOwnerForRecovery(t, manager, "203.0.113.217/32")
	restarted := restartManagedBypassManagerForReplay(t, manager, &bypassHandoverReplayFaults{selectedRoutesFake: fake})
	// Startup restores the durable role/profile intent before recovery may
	// convert this checkpoint into a journal. The successful status is proof,
	// not an unresolved-state blocker.
	restarted.SetDesiredStateStatus("restored")
	keys := restarted.pendingBypassRecoveryKeys()
	if len(keys) != 1 || keys[0].SourceRole != "one" {
		t.Fatalf("checkpoint recovery keys = %#v, want the source owner", keys)
	}
	restarted.mu.Lock()
	transition := restarted.bypassTransition
	restarted.mu.Unlock()
	if transition.To != "one" {
		t.Fatalf("checkpoint recovery target = %q, want the committed source owner", transition.To)
	}
	if err := restarted.resumeBypassHandoverOperation(context.Background(), keys[0]); err != nil {
		t.Fatalf("persist checkpoint-derived committed-owner restoration: %v", err)
	}
	dir, err := restarted.selectedRoutes.handoverJournalDir()
	if err != nil {
		t.Fatal(err)
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil || !exists || journal.BypassHandover == nil {
		t.Fatalf("read committed-owner restore journal: exists=%v err=%v", exists, err)
	}
	handover := journal.BypassHandover
	if journal.Operation != BypassModeOperation || journal.FromDefault != "one" || journal.ToDefault != "one" ||
		handover.TargetKind != routing.HandoverTargetRestoreCommittedOwner || handover.TargetRole != "" ||
		handover.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner ||
		handover.RecoveryPhase != BypassHandoverRecoveryPhaseSourceRestorePending || len(handover.Entries) != 1 {
		t.Fatalf("checkpoint-derived restore journal has the wrong policy intent: %#v", journal)
	}
	entry := handover.Entries[0]
	if entry.TargetIdentity != (routing.SelectedRouteIdentity{}) || entry.DirectDrainProof != nil {
		t.Fatalf("source restoration claims a target or direct-drain proof: %#v", entry)
	}
	keys = restarted.pendingBypassRecoveryKeys()
	if len(keys) != 1 || keys[0].OperationID != journal.ID {
		t.Fatalf("recovery blocker was not rebound to durable operation %q: %#v", journal.ID, keys)
	}
	if err := restarted.resumeBypassHandoverOperation(context.Background(), keys[0]); err != nil {
		t.Fatalf("restore checkpointed source routes under the durable committed-owner journal: %v", err)
	}
	if pending := restarted.pendingBypassRecoveryKeys(); len(pending) != 0 {
		t.Fatalf("committed-owner recovery left bypass blockers: %#v", pending)
	}
	if got := restarted.selectedRoutes.RegistrySnapshot("one"); len(got) != 1 ||
		got[0].Prefix.String() != "203.0.113.217/32" || got[0].State != routing.SelectedActive || got[0].Park != nil {
		t.Fatalf("committed-owner recovery did not restore the exact active source row: %#v", got)
	}
}

func TestCheckpointOnlyBypassRecoveryRebindsCommittedOwnerAfterTunRecreation(t *testing.T) {
	manager, fake := managedBypassManager(t)
	checkpointParkedBypassOwnerForRecovery(t, manager, "203.0.113.219/32")
	restarted := restartManagedBypassManagerForReplay(t, manager, &bypassHandoverReplayFaults{selectedRoutesFake: fake})
	// TUN teardown removes rows attached to the old ifindex while the exact
	// journal-owned park remains as the fail-closed recovery anchor.
	fake.mu.Lock()
	kernelRows := fake.rows[keyFor(netip.MustParsePrefix("203.0.113.219/32"))]
	kept := kernelRows[:0]
	for _, row := range kernelRows {
		if row.Kind == routing.SelectedKernelRoute && row.Route.IfIndex == 7 {
			continue
		}
		kept = append(kept, row)
	}
	fake.rows[keyFor(netip.MustParsePrefix("203.0.113.219/32"))] = kept
	fake.mu.Unlock()
	restarted.selectedRoutes.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		runtime := readyRuntime(role, true, true)
		if role == "one" {
			runtime.Toad.IfIndex = 9
			runtime.ToadGeneration = 2
		} else if role == "two" {
			runtime.Toad.IfIndex = 8
		}
		return runtime, true
	}
	restarted.SetDesiredStateStatus("restored")
	keys := restarted.pendingBypassRecoveryKeys()
	if len(keys) != 1 || keys[0].SourceRole != "one" {
		t.Fatalf("checkpoint rebind recovery keys = %#v", keys)
	}
	if err := restarted.resumeBypassHandoverOperation(context.Background(), keys[0]); err != nil {
		t.Fatalf("persist checkpoint-derived committed-owner rebind: %v", err)
	}
	dir, err := restarted.selectedRoutes.handoverJournalDir()
	if err != nil {
		t.Fatal(err)
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil || !exists || journal.BypassHandover == nil {
		t.Fatalf("read rebind journal: exists=%v err=%v", exists, err)
	}
	if journal.Schema != ProfileSwitchJournalRestoreRebindSchema || len(journal.BypassHandover.Entries) != 1 {
		t.Fatalf("rebind journal schema/entries = %d/%d", journal.Schema, len(journal.BypassHandover.Entries))
	}
	entry := journal.BypassHandover.Entries[0]
	if entry.SourceIdentity.IfIndex != 7 || entry.RestoreIdentity.IfIndex != 9 ||
		entry.RestoreToadGeneration != 2 || entry.TargetIdentity != (routing.SelectedRouteIdentity{}) {
		t.Fatalf("journal did not preserve old identity and bind the new restore identity: %#v", entry)
	}
	keys = restarted.pendingBypassRecoveryKeys()
	if len(keys) != 1 || keys[0].OperationID != journal.ID {
		t.Fatalf("restore blocker was not rebound to operation %q: %#v", journal.ID, keys)
	}
	if err := restarted.resumeBypassHandoverOperation(context.Background(), keys[0]); err != nil {
		t.Fatalf("restore routes to recreated TUN identity: %v", err)
	}
	rows := restarted.selectedRoutes.RegistrySnapshot("one")
	if len(rows) != 1 || rows[0].State != routing.SelectedActive || rows[0].Owned == nil ||
		*rows[0].Owned != entry.RestoreIdentity || rows[0].Desired != entry.RestoreIdentity ||
		rows[0].ToadGeneration != entry.RestoreToadGeneration || rows[0].Park != nil {
		t.Fatalf("rebound route checkpoint was not committed to the new TUN identity: %#v", rows)
	}
}

func TestCheckpointOnlyAllOffRecoveryCreatesDirectDrainOnly(t *testing.T) {
	manager, fake := managedBypassManager(t)
	checkpointParkedBypassOwnerForRecovery(t, manager, "203.0.113.218/32")
	if err := (FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}).Save(
		context.Background(), PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"one": false, "two": false}},
	); err != nil {
		t.Fatalf("persist all-off desired state: %v", err)
	}
	if err := config.WriteBypassMode(manager.bypassConfigPath, config.BypassDirect); err != nil {
		t.Fatalf("commit strict direct owner: %v", err)
	}
	restarted := restartManagedBypassManagerForReplay(t, manager, &bypassHandoverReplayFaults{selectedRoutesFake: fake})
	keys := restarted.pendingBypassRecoveryKeys()
	if len(keys) != 1 {
		t.Fatalf("all-off checkpoint recovery keys = %#v, want one", keys)
	}
	if err := restarted.resumeBypassHandoverOperation(context.Background(), keys[0]); err != nil {
		t.Fatalf("persist all-off direct drain: %v", err)
	}
	drained, err := restarted.selectedRoutes.DrainBypassHandoverForAllOff(context.Background())
	if err != nil || !drained {
		t.Fatalf("repeat the exact all-off direct drain: drained=%v err=%v", drained, err)
	}
	dir, err := restarted.selectedRoutes.handoverJournalDir()
	if err != nil {
		t.Fatal(err)
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil || !exists || journal.BypassHandover == nil {
		t.Fatalf("read all-off direct-drain journal: exists=%v err=%v", exists, err)
	}
	if journal.BypassHandover.TargetKind != routing.HandoverTargetDirect ||
		journal.BypassHandover.RecoveryAction != "" || journal.ToDefault != config.BypassDirect {
		t.Fatalf("all-off recovery obtained source-restoration authority: %#v", journal.BypassHandover)
	}
}

func (f *targetVanishAfterParkRemovalFake) RemoveManagedPark(ctx context.Context, role string, prefix netip.Prefix, park routing.SelectedPark) error {
	if err := f.selectedRoutesFake.RemoveManagedPark(ctx, role, prefix, park); err != nil {
		return err
	}
	f.mu.Lock()
	rows := f.rows[keyFor(prefix)]
	kept := rows[:0]
	for _, row := range rows {
		if row.Kind != routing.SelectedKernelRoute {
			kept = append(kept, row)
		}
	}
	f.rows[keyFor(prefix)] = kept
	f.mu.Unlock()
	return nil
}

// PC8B §2.5 mandatory row (2026-11-17 post-X1 audit): bypass one->two with an
// already-resolved catch-all prefix must install the SAME prefix Active on
// two with NO new DNS Ensure — the protected handover transfers the row.
func TestBypassHandoverTransfersResolvedPrefixWithoutNewEnsure(t *testing.T) {
	manager, fake := managedBypassManager(t)
	connectBypassRoles(t, manager, "one", "two")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("initial SetBypassMode(one): %v", err)
	}
	intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.95/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
		t.Fatalf("Ensure under one: %v", err)
	}
	if got := manager.selectedRoutes.registrySnapshotState("one", "203.0.113.95/32"); got != routing.SelectedActive {
		t.Fatalf("pre-switch record = %q, want active", got)
	}

	// The protected handover: the prefix moves to two with no DNS query.
	if err := manager.SetBypassMode("two"); err != nil {
		t.Fatalf("SetBypassMode(two): %v", err)
	}
	if got := manager.selectedRoutes.registrySnapshotState("two", "203.0.113.95/32"); got != routing.SelectedActive {
		t.Fatalf("the transferred prefix is not Active on two: %q", got)
	}
	if got := manager.selectedRoutes.registrySnapshotState("one", "203.0.113.95/32"); got != "" {
		t.Fatalf("the old owner record survived the handover: %q", got)
	}
	fake.mu.Lock()
	var withdrawn *routing.SelectedRoute
	for i := range fake.removes {
		entry := fake.removes[i]
		if entry.Role == "one" && entry.Prefix.String() == "203.0.113.95/32" {
			withdrawn = &entry
			break
		}
	}
	fake.mu.Unlock()
	if withdrawn == nil {
		t.Fatal("the old owner's selected row was not withdrawn")
	}
	if withdrawn.State != routing.SelectedActive || withdrawn.Owned == nil || withdrawn.Park == nil {
		t.Fatalf("withdrawal did not preserve the complete active parked record: state=%q owned=%#v park=%#v", withdrawn.State, withdrawn.Owned, withdrawn.Park)
	}

	// Reverse handover two -> one keeps the same guarantee.
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("reverse SetBypassMode(one): %v", err)
	}
	if got := manager.selectedRoutes.registrySnapshotState("one", "203.0.113.95/32"); got != routing.SelectedActive {
		t.Fatalf("the reverse-transferred prefix is not Active on one: %q", got)
	}
	_ = fake
}

// R8B §2.3/§2.5 (2026-11-17 residual audit): the handover refuses to start
// when the target lacks family readiness for a transferred prefix — BEFORE
// any park/withdraw, with old routes and policy unchanged.
func TestBypassHandoverPreflightRejectsUnreadyTargetFamily(t *testing.T) {
	manager, fake := managedBypassManager(t)
	connectBypassRoles(t, manager, "one", "two")
	// one holds a v6 catch-all prefix; two's runtime claims no IPv6 readiness.
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	v6Intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "2001:db8:dead::95/128", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), v6Intent); err != nil {
		t.Fatalf("Ensure v6 under one: %v", err)
	}
	if got := manager.selectedRoutes.registrySnapshotState("one", "2001:db8:dead::95/128"); got != routing.SelectedActive {
		t.Fatalf("pre-switch v6 record = %q, want active", got)
	}

	// Flip the target runtime to IPv6-not-ready for every role read.
	manager.selectedRoutes.roleRuntime = func(name string) (core.RoleRuntime, bool) {
		rt := readyRuntime(name, true, true)
		rt.Validation.Families.IPv6.Ready = false
		rt.Validation.Families.IPv6.Reason = "v6 preflight fixture"
		return rt, true
	}

	if err := manager.SetBypassMode("two"); err == nil {
		t.Fatal("the handover to an IPv6-unready target must be refused")
	}
	// Old routes unchanged, no parks created, bypass.conf still one.
	if got := manager.selectedRoutes.registrySnapshotState("one", "2001:db8:dead::95/128"); got != routing.SelectedActive {
		t.Fatalf("the old v6 record was disturbed: %q", got)
	}
	if got := config.ReadBypassMode(manager.bypassConfigPath); got != "one" {
		t.Fatalf("bypass.conf moved despite the preflight refusal: %q", got)
	}
	if snapshot := manager.selectedRoutes.RegistrySnapshot("one"); len(snapshot) > 0 {
		for _, entry := range snapshot {
			if entry.Park != nil {
				t.Fatalf("the refused handover created a park: %#v", entry.Park)
			}
		}
	}
	_ = fake
}

func TestBypassHandoverPreflightRejectsTargetDNSCapacity(t *testing.T) {
	manager, fake := managedBypassManager(t)
	connectBypassRoles(t, manager, "one", "two")
	manager.selectedRoutes.capacity = 1
	manager.selectedRoutes.zoneRoles["two"] = []string{"two"}

	targetIntent := LeshyRouteIntent{Zone: "two", Prefix: "203.0.113.120/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), targetIntent); err != nil {
		t.Fatalf("Ensure target's existing DNS prefix: %v", err)
	}
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	bypassIntent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.121/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), bypassIntent); err != nil {
		t.Fatalf("Ensure source bypass prefix: %v", err)
	}

	if err := manager.SetBypassMode("two"); err == nil {
		t.Fatal("handover must refuse a target whose DNS capacity is exhausted")
	}
	if got := config.ReadBypassMode(manager.bypassConfigPath); got != "one" {
		t.Fatalf("bypass.conf changed despite capacity refusal: %q", got)
	}
	if got := manager.selectedRoutes.registrySnapshotState("one", bypassIntent.Prefix); got != routing.SelectedActive {
		t.Fatalf("source route state = %q, want active", got)
	}
	if got := manager.selectedRoutes.registrySnapshotState("two", targetIntent.Prefix); got != routing.SelectedActive {
		t.Fatalf("target's existing route state = %q, want active", got)
	}
	for _, entry := range manager.selectedRoutes.RegistrySnapshot("one") {
		if entry.Park != nil {
			t.Fatalf("capacity refusal parked the source route: %#v", entry.Park)
		}
	}
	if got := manager.selectedRoutes.registrySnapshotState("two", bypassIntent.Prefix); got != "" {
		t.Fatalf("bypass prefix reached the target despite capacity refusal: %q", got)
	}
	_ = fake
}

func TestBypassHandoverRechecksTargetReadinessAfterPreflight(t *testing.T) {
	manager, fake := managedBypassManager(t)
	connectBypassRoles(t, manager, "one", "two")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.122/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
		t.Fatalf("Ensure source bypass prefix: %v", err)
	}

	readyRuntimeForRole := manager.selectedRoutes.roleRuntime
	manager.reloadHook = func(context.Context) error {
		manager.selectedRoutes.roleRuntime = func(role string) (core.RoleRuntime, bool) {
			runtime, ok := readyRuntimeForRole(role)
			if role == "two" {
				runtime.Validation.Families.IPv4.Ready = false
				runtime.Validation.Families.IPv4.Reason = "readiness changed after preflight"
			}
			return runtime, ok
		}
		return nil
	}
	if err := manager.SetBypassMode("two"); err == nil {
		t.Fatal("handover must fail when the target loses family readiness after preflight")
	}
	manager.mu.Lock()
	pending := manager.bypassRecoveryOwners["one"]
	fenced := manager.bypassTransition.Active
	manager.mu.Unlock()
	if !pending || !fenced {
		t.Fatalf("failed handover is not retained for recovery: pending=%v fenced=%v", pending, fenced)
	}
	sourceRetained := false
	for _, entry := range manager.selectedRoutes.RegistrySnapshot("one") {
		if entry.Prefix == netip.MustParsePrefix(intent.Prefix) {
			sourceRetained = true
			if entry.Park == nil || entry.Park.State != routing.SelectedParkActive {
				t.Fatalf("failed target apply did not retain an active source park: %#v", entry)
			}
		}
	}
	if !sourceRetained {
		t.Fatal("failed target apply retired the source ownership evidence")
	}

	if err := manager.ReprovePolicyAuthority(context.Background()); err == nil {
		t.Fatal("reproof must not clear authority while the target is unready")
	}
	manager.selectedRoutes.roleRuntime = readyRuntimeForRole
	manager.reloadHook = func(context.Context) error { return nil }
	if err := manager.ReprovePolicyAuthority(context.Background()); err != nil {
		t.Fatalf("reprove after the target becomes ready: %v", err)
	}
	manager.mu.Lock()
	pending = manager.bypassRecoveryOwners["one"]
	fenced = manager.bypassTransition.Active
	manager.mu.Unlock()
	if pending || fenced {
		t.Fatalf("recovered handover remains pending/fenced: pending=%v fenced=%v", pending, fenced)
	}
	if got := manager.selectedRoutes.registrySnapshotState("two", intent.Prefix); got != routing.SelectedActive {
		t.Fatalf("target route state = %q, want active after recovery", got)
	}
	_ = fake
}

// R8A regression: if the target row disappears immediately after park
// removal, the handover must restore the exact park before it returns and keep
// the source record/journal fenced for recovery.
func TestBypassHandoverRestoresParkWhenTargetDisappearsAfterRemoval(t *testing.T) {
	manager, fake := managedBypassManager(t)
	connectBypassRoles(t, manager, "one", "two")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.196/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
		t.Fatalf("Ensure under one: %v", err)
	}
	manager.selectedRoutes.SetRoutes(&targetVanishAfterParkRemovalFake{selectedRoutesFake: fake})

	handoverErr := manager.SetBypassMode("two")
	if handoverErr == nil {
		t.Fatal("handover must report the missing target after restoring the park")
	}

	prefix := netip.MustParsePrefix(intent.Prefix)
	rows, err := fake.SnapshotSelectedRoutes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var observedPark *routing.SelectedParkIdentity
	var observedRoutes []routing.SelectedRouteIdentity
	for _, row := range rows[prefix] {
		switch row.Kind {
		case routing.SelectedKernelPark:
			park := row.Park
			observedPark = &park
		case routing.SelectedKernelRoute:
			observedRoutes = append(observedRoutes, row.Route)
		}
	}
	if got := manager.selectedRoutes.registrySnapshotState("one", intent.Prefix); got != routing.SelectedRetiring {
		t.Fatalf("source teardown record state = %q, want retained retiring record; handover error: %v", got, handoverErr)
	}
	proof, err := manager.selectedRoutes.bypassHandoverJournalEntry(prefix)
	if err != nil {
		t.Fatal(err)
	}
	sourcePresent, targetPresent := false, false
	for _, identity := range observedRoutes {
		sourcePresent = sourcePresent || identity == proof.SourceIdentity
		targetPresent = targetPresent || identity == proof.TargetIdentity
	}
	if observedPark == nil || *observedPark != proof.ExpectedPark || sourcePresent || targetPresent {
		t.Fatalf("post-race kernel rows: park=%#v source=%t target=%t rows=%#v", observedPark, sourcePresent, targetPresent, rows[prefix])
	}
	if proof.ParkRemoved || proof.ParkRemovalPending || proof.ParkRestorePending || proof.TargetRouteConfirmed {
		t.Fatalf("journal advanced despite the missing target: %#v", proof)
	}
	manager.mu.Lock()
	transitionActive := manager.bypassTransition.Active
	manager.mu.Unlock()
	if !transitionActive {
		t.Fatal("the bypass transition fence opened after the failed handover")
	}

	// Replay the crash shape produced by the pre-fix ordering: the source
	// checkpoint no longer has its row, while the journal still owns recovery.
	manager.selectedRoutes.registry.Remove("one", prefix)
	if err := manager.selectedRoutes.writeCheckpoint("one", manager.selectedRoutes.routeGenerationLocked("one")); err != nil {
		t.Fatalf("checkpoint missing source row: %v", err)
	}
	intents, sourceRole, _, err := manager.selectedRoutes.BypassHandoverIntentsFromJournal()
	if err != nil {
		t.Fatalf("rebuild handover from journal: %v", err)
	}
	if err := manager.selectedRoutes.CommitBypassHandover(context.Background(), sourceRole, intents); err == nil {
		t.Fatal("replay must keep the handover pending while the target route is missing")
	}
	if got := manager.selectedRoutes.registrySnapshotState("one", intent.Prefix); got != routing.SelectedRetiring {
		t.Fatalf("reconstructed source teardown record state = %q, want retiring", got)
	}
	rows, err = fake.SnapshotSelectedRoutes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows[prefix]) != 1 || rows[prefix][0].Kind != routing.SelectedKernelPark || rows[prefix][0].Park != proof.ExpectedPark {
		t.Fatalf("replayed source park was not exact: %#v", rows[prefix])
	}
}

// R8B crash/restart replay: a durable handover may be resumed after source
// withdrawal, after target installation, or after the park was removed but
// before that removal phase was durably recorded.
func TestResumeBypassHandoverReplaysDurableCrashBoundaries(t *testing.T) {
	tests := []struct {
		name                         string
		failTargetReconcile          int
		failParkRemoval              int
		failSnapshotAfterParkRemoval int
		wantTargetConfirmed          bool
		wantParkRemoved              bool
		wantParkPresent              bool
	}{
		{
			name:                "source withdrawn before target install",
			failTargetReconcile: 1,
			wantParkPresent:     true,
		},
		{
			name:                "target installed before park removal",
			failParkRemoval:     1,
			wantTargetConfirmed: true,
			wantParkPresent:     true,
		},
		{
			name:                         "park removed before durable phase update",
			failSnapshotAfterParkRemoval: 1,
			wantTargetConfirmed:          true,
			wantParkPresent:              false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager, fake := managedBypassManager(t)
			manager.selectedRoutes.SetActivationFence(func(string) (selectedActivationFence, bool) {
				return selectedActivationFence{ActivationID: bypassReplayActivationID, ModeGeneration: 1}, true
			})
			manager.mu.Lock()
			manager.managedSelectedRoles = map[string]bool{"one": true, "two": true}
			manager.managedActivationID = bypassReplayActivationID
			manager.modeGeneration = 1
			manager.mu.Unlock()
			connectBypassRoles(t, manager, "one", "two")
			if err := manager.SetBypassMode("one"); err != nil {
				t.Fatalf("SetBypassMode(one): %v", err)
			}
			intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.201/32", Source: LeshyRouteDNS}
			if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
				t.Fatalf("Ensure under one: %v", err)
			}

			faults := &bypassHandoverReplayFaults{
				selectedRoutesFake:           fake,
				failTargetReconcile:          tt.failTargetReconcile,
				failParkRemoval:              tt.failParkRemoval,
				failSnapshotAfterParkRemoval: tt.failSnapshotAfterParkRemoval,
			}
			manager.selectedRoutes.SetRoutes(faults)
			if err := manager.SetBypassMode("two"); err == nil {
				t.Fatal("injected handover interruption unexpectedly completed")
			}
			if got := manager.BypassMode(); got != "two" {
				t.Fatalf("durable target owner = %q, want two", got)
			}
			manager.mu.Lock()
			pending := manager.bypassRecoveryOwners["one"]
			fenced := manager.bypassTransition.Active
			manager.mu.Unlock()
			if !pending || !fenced {
				t.Fatalf("interrupted handover is not pending/fenced: pending=%v fenced=%v", pending, fenced)
			}

			dir, err := manager.selectedRoutes.handoverJournalDir()
			if err != nil {
				t.Fatal(err)
			}
			journal, exists, err := ReadProfileSwitchJournal(dir)
			if err != nil || !exists || journal.BypassHandover == nil || len(journal.BypassHandover.Entries) != 1 {
				t.Fatalf("read interrupted handover journal: exists=%v journal=%#v err=%v", exists, journal.BypassHandover, err)
			}
			proof := journal.BypassHandover.Entries[0]
			if proof.TargetRouteConfirmed != tt.wantTargetConfirmed || proof.ParkRemoved != tt.wantParkRemoved {
				t.Fatalf("journal phase does not match injected crash boundary: %#v", proof)
			}
			prefix := netip.MustParsePrefix(intent.Prefix)
			if tt.failTargetReconcile > 0 {
				record, exists := manager.selectedRoutes.registryEntry("two", prefix)
				if !exists {
					t.Fatal("interrupted target handover has no target record")
				}
				authorization, err := manager.selectedRoutes.handoverAuthorization("two", record)
				if err != nil {
					t.Fatalf("build target handover authorization: %v", err)
				}
				fake.mu.Lock()
				fence, exists := fake.handoverFences[journal.ID+"/"+prefix.String()]
				fake.mu.Unlock()
				if !exists {
					t.Fatal("interrupted target handover has no writer fence")
				}
				if authorization.LookupDestination != fence.LookupDestination || authorization.WriteAction != routing.HandoverWriteTargetInstall {
					t.Fatalf("target authorization does not match the installed writer fence: authorization=%#v fence=%#v", authorization, fence)
				}
			}
			rows, err := faults.SnapshotSelectedRoutes(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			targetPresent, parkPresent := false, false
			for _, row := range rows[prefix] {
				parkPresent = parkPresent || row.Kind == routing.SelectedKernelPark
				if row.Kind == routing.SelectedKernelRoute && row.Route == proof.TargetIdentity {
					targetPresent = true
				}
				if row.Kind == routing.SelectedKernelRoute && row.Route == proof.SourceIdentity {
					t.Fatalf("source route survived the interrupted handover: %#v", rows[prefix])
				}
			}
			if targetPresent != tt.wantTargetConfirmed {
				t.Fatalf("target route present=%v, want %v; rows=%#v", targetPresent, tt.wantTargetConfirmed, rows[prefix])
			}
			if parkPresent != tt.wantParkPresent {
				t.Fatalf("source park present=%v, want %v; rows=%#v", parkPresent, tt.wantParkPresent, rows[prefix])
			}

			restarted := restartManagedBypassManagerForReplay(t, manager, faults)
			restarted.mu.Lock()
			pending = restarted.bypassRecoveryOwners["one"]
			fenced = restarted.bypassTransition.Active
			restarted.mu.Unlock()
			if !pending || !fenced {
				t.Fatalf("startup did not reconstruct pending/fenced handover: pending=%v fenced=%v", pending, fenced)
			}
			keys := restarted.pendingBypassRecoveryKeys()
			if len(keys) != 1 {
				t.Fatalf("recreated manager has %d bypass recovery keys, want one", len(keys))
			}
			if err := restarted.resumeBypassHandoverOperation(context.Background(), keys[0]); err == nil {
				t.Fatal("recovery unexpectedly passed before the target became healthy")
			}
			restarted.mu.Lock()
			targetEnabled := restarted.roles["two"] != nil && restarted.roles["two"].enabled
			sourceEnabled := restarted.roles["one"] != nil && restarted.roles["one"].enabled
			sourceProcess := restarted.roles["one"] != nil && restarted.roles["one"].process != nil
			restarted.mu.Unlock()
			if !targetEnabled || sourceEnabled || sourceProcess {
				t.Fatalf("recovery warmup enabled wrong roles: target=%v source=%v source-process=%v", targetEnabled, sourceEnabled, sourceProcess)
			}
			productTarget, ok := restarted.product.Role("two")
			if !ok || !restarted.product.UpdateRoleResources(
				"two", productTarget.Endpoint, productTarget.Publication, productTarget.Parking,
				readyRuntime("two", true, true).Validation,
			) {
				t.Fatal("could not mark the recovery-only target ready")
			}
			if err := restarted.resumeBypassHandoverOperation(context.Background(), keys[0]); err != nil {
				t.Fatalf("resume durable handover after manager reconstruction and target convergence: %v", err)
			}
			if got := restarted.selectedRoutes.registrySnapshotState("two", intent.Prefix); got != routing.SelectedActive {
				t.Fatalf("target record state = %q, want active", got)
			}
			if got := restarted.selectedRoutes.registrySnapshotState("one", intent.Prefix); got != "" {
				t.Fatalf("source record remains after replay: %q", got)
			}
			rows, err = faults.SnapshotSelectedRoutes(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			targetPresent, parkPresent = false, false
			for _, row := range rows[prefix] {
				if row.Kind == routing.SelectedKernelRoute && row.Route == proof.TargetIdentity {
					targetPresent = true
				}
				parkPresent = parkPresent || row.Kind == routing.SelectedKernelPark
			}
			if !targetPresent || parkPresent {
				t.Fatalf("replayed rows are not target-only: %#v", rows[prefix])
			}
			if _, exists, err := ReadProfileSwitchJournal(dir); err != nil || exists {
				t.Fatalf("completed handover journal remains: exists=%v err=%v", exists, err)
			}
			restarted.mu.Lock()
			pending = restarted.bypassRecoveryOwners["one"]
			fenced = restarted.bypassTransition.Active
			restarted.mu.Unlock()
			if pending || fenced {
				t.Fatalf("completed handover still pending/fenced: pending=%v fenced=%v", pending, fenced)
			}
		})
	}
}

func TestBypassHandoverToDirectRetiresResolvedPrefix(t *testing.T) {
	manager, fake := managedBypassManager(t)
	connectBypassRoles(t, manager, "one")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.196/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
		t.Fatalf("Ensure source bypass prefix: %v", err)
	}

	if err := manager.SetBypassMode(config.BypassDirect); err != nil {
		t.Fatalf("SetBypassMode(direct): %v", err)
	}
	if got := config.ReadBypassMode(manager.bypassConfigPath); got != config.BypassDirect {
		t.Fatalf("durable bypass mode = %q, want direct", got)
	}
	if got := manager.selectedRoutes.RegistrySnapshot("one"); len(got) != 0 {
		t.Fatalf("source bypass ownership survived direct handover: %#v", got)
	}
	rows, err := fake.SnapshotSelectedRoutes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	prefix := netip.MustParsePrefix(intent.Prefix)
	if got := rows[prefix]; len(got) != 0 {
		t.Fatalf("selected route or park survived direct handover: %#v", got)
	}
	dir, err := manager.selectedRoutes.handoverJournalDir()
	if err != nil {
		t.Fatal(err)
	}
	if journal, exists, err := ReadProfileSwitchJournal(dir); err != nil || exists && journal.BypassHandover != nil {
		t.Fatalf("direct handover journal remains: exists=%v journal=%#v err=%v", exists, journal.BypassHandover, err)
	}
	manager.mu.Lock()
	pending := len(manager.bypassRecoveryOwners)
	fenced := manager.bypassTransition.Active
	blockers := len(manager.bypassHandoverBlockers)
	quarantine := manager.policyAuthorityError
	manager.mu.Unlock()
	if pending != 0 || fenced || blockers != 0 || quarantine != "" {
		t.Fatalf("direct handover left authority pending: owners=%d fence=%v blockers=%d quarantine=%q", pending, fenced, blockers, quarantine)
	}
}

func TestBypassHandoverToDirectDefersExactSourceAudit(t *testing.T) {
	manager, _ := managedBypassManager(t)
	connectBypassRoles(t, manager, "one")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.197/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
		t.Fatalf("Ensure source bypass prefix: %v", err)
	}

	record, ok := manager.selectedRoutes.registryEntry("one", netip.MustParsePrefix(intent.Prefix))
	if !ok {
		t.Fatal("source bypass record is missing")
	}
	intents, err := manager.selectedRoutes.PrepareBypassDirectHandover(context.Background(), "one")
	if err != nil {
		t.Fatalf("PrepareBypassDirectHandover: %v", err)
	}
	manager.mu.Lock()
	manager.beginBypassTransitionLocked("one", config.BypassDirect)
	manager.mu.Unlock()
	if _, _, err := manager.selectedRoutes.BeginBypassHandoverJournal("one", config.BypassDirect, intents); err != nil {
		t.Fatalf("BeginBypassHandoverJournal: %v", err)
	}

	deferred, err := manager.selectedRoutes.bypassHandoverAuditDeferred("one", *record)
	if err != nil {
		t.Fatalf("bypassHandoverAuditDeferred: %v", err)
	}
	if !deferred {
		t.Fatal("the exact source record was not deferred during its direct handover")
	}

	changed := *record
	changed.Desired.Metric++
	if deferred, err := manager.selectedRoutes.bypassHandoverAuditDeferred("one", changed); err == nil || deferred {
		t.Fatalf("a source record with a changed identity was deferred: deferred=%v err=%v", deferred, err)
	}
}

func TestBypassHandoverRepairsPartialSourceWithdraw(t *testing.T) {
	manager, fake := managedBypassManager(t)
	connectBypassRoles(t, manager, "one", "two")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	intents := []LeshyRouteIntent{
		{Zone: config.BypassList, Prefix: "203.0.113.130/32", Source: LeshyRouteDNS},
		{Zone: config.BypassList, Prefix: "203.0.113.131/32", Source: LeshyRouteDNS},
	}
	for _, intent := range intents {
		if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
			t.Fatalf("Ensure source bypass prefix %s: %v", intent.Prefix, err)
		}
	}

	faults := &bypassHandoverReplayFaults{selectedRoutesFake: fake, failSourceWithdrawAt: 2}
	manager.selectedRoutes.SetRoutes(faults)
	if err := manager.SetBypassMode("two"); err == nil {
		t.Fatal("injected partial source withdrawal must be reported")
	}
	if got := config.ReadBypassMode(manager.bypassConfigPath); got != "one" {
		t.Fatalf("failed handover changed durable bypass mode to %q", got)
	}
	for _, intent := range intents {
		prefix := netip.MustParsePrefix(intent.Prefix)
		if got := manager.selectedRoutes.registrySnapshotState("one", intent.Prefix); got != routing.SelectedActive {
			t.Fatalf("source route %s state = %q, want active after repair", intent.Prefix, got)
		}
		for _, entry := range manager.selectedRoutes.RegistrySnapshot("one") {
			if entry.Prefix == prefix && entry.Park != nil {
				t.Fatalf("source route %s retained a park after repair: %#v", intent.Prefix, entry.Park)
			}
		}
		rows, err := faults.SnapshotSelectedRoutes(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		sourcePresent := false
		for _, row := range rows[prefix] {
			if row.Kind == routing.SelectedKernelPark {
				t.Fatalf("source route %s retained a kernel park after repair: %#v", intent.Prefix, row)
			}
			if row.Kind == routing.SelectedKernelRoute {
				sourcePresent = true
			}
		}
		if !sourcePresent {
			t.Fatalf("source route %s was not restored", intent.Prefix)
		}
	}
	manager.mu.Lock()
	pending := len(manager.bypassRecoveryOwners)
	fenced := manager.bypassTransition.Active
	blockers := len(manager.bypassHandoverBlockers)
	manager.mu.Unlock()
	if pending != 0 || fenced || blockers != 0 {
		t.Fatalf("repaired handover remains pending: owners=%d fence=%v blockers=%d", pending, fenced, blockers)
	}
}

func TestBypassHandoverToRoleDefersExactSourceAudit(t *testing.T) {
	manager, _ := managedBypassManager(t)
	connectBypassRoles(t, manager, "one", "two")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.198/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
		t.Fatalf("Ensure source bypass prefix: %v", err)
	}

	record, ok := manager.selectedRoutes.registryEntry("one", netip.MustParsePrefix(intent.Prefix))
	if !ok {
		t.Fatal("source bypass record is missing")
	}
	intents, err := manager.selectedRoutes.PrepareBypassHandover(context.Background(), "one", "two")
	if err != nil {
		t.Fatalf("PrepareBypassHandover: %v", err)
	}
	manager.mu.Lock()
	manager.beginBypassTransitionLocked("one", "two")
	manager.mu.Unlock()
	if _, _, err := manager.selectedRoutes.BeginBypassHandoverJournal("one", "two", intents); err != nil {
		t.Fatalf("BeginBypassHandoverJournal: %v", err)
	}

	deferred, err := manager.selectedRoutes.bypassHandoverAuditDeferred("one", *record)
	if err != nil {
		t.Fatalf("bypassHandoverAuditDeferred: %v", err)
	}
	if !deferred {
		t.Fatal("the exact source record was not deferred during its role-to-role handover")
	}

	changed := *record
	changed.Desired.Metric++
	if deferred, err := manager.selectedRoutes.bypassHandoverAuditDeferred("one", changed); err == nil || deferred {
		t.Fatalf("a source record with a changed identity was deferred: deferred=%v err=%v", deferred, err)
	}
}
