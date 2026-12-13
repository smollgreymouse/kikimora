package control

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

// R8B §2.8 permanent rows (2026-11-17 residual audit): the startup
// desired/default policy validation, the all-off dormancy decision and the
// pre-reconciler synthetic-bypass drain.

const startupHandoverActivation = "0123456789abcdef0123456789abcdef"

// allOffStartupManager seeds the same strict policy caches startup loads
// before the intent preparation runs, so the focused tests exercise the
// exact production sequence without a state dir.
func allOffStartupManager(t *testing.T) (*Manager, *selectedRoutesFake) {
	t.Helper()
	manager, fake := managedBypassManager(t)
	if err := config.WriteBypassMode(manager.bypassConfigPath, "one"); err != nil {
		t.Fatalf("seed bypass.conf: %v", err)
	}
	// StartupManagedAuthority loads the strict caches before the intent
	// preparation runs; mirror that load here.
	manager.mu.Lock()
	manager.bypassMode = "one"
	manager.bypassModeLoaded = true
	manager.mu.Unlock()
	manager.selectedRoutes.SetActivationFence(func(string) (selectedActivationFence, bool) {
		return selectedActivationFence{ActivationID: startupHandoverActivation, ModeGeneration: 1}, true
	})
	return manager, fake
}

func prepareAllOffHandoverJournal(
	t *testing.T,
	manager *Manager,
	fake *selectedRoutesFake,
	outcome string,
	seedKernelRows bool,
) (string, BypassHandoverJournal, netip.Prefix) {
	t.Helper()
	stateDir := t.TempDir()
	manager.SetStateDir(stateDir)
	manager.selectedRoutes.stateDir = func(role string) (string, bool) {
		if role != "one" && role != "two" {
			return "", false
		}
		return filepath.Join(stateDir, "roles", role), true
	}
	manager.SetManagedSelectedRole("one", true)
	manager.SetManagedSelectedRole("two", true)
	manager.mu.Lock()
	manager.managedSocket = filepath.Join(stateDir, "core.sock")
	manager.managedActivationID = startupHandoverActivation
	manager.modeGeneration = 1
	manager.startupCommitted = committedManagedState{
		Managed: true,
		Marker: &managedModeMarker{
			Socket:         manager.managedSocket,
			ActivationID:   startupHandoverActivation,
			ModeGeneration: 1,
		},
	}
	manager.mu.Unlock()

	prefix := netip.MustParsePrefix("203.0.113.214/32")
	source, err := fake.NormalizeSelectedRoute(context.Background(), routing.SelectedRouteDesired{
		Role: "one", Prefix: prefix, IfIndex: 11,
	})
	if err != nil {
		t.Fatalf("normalize source route: %v", err)
	}
	target, err := fake.NormalizeSelectedRoute(context.Background(), routing.SelectedRouteDesired{
		Role: "two", Prefix: prefix, IfIndex: 12,
	})
	if err != nil {
		t.Fatalf("normalize target route: %v", err)
	}
	park, err := fake.NormalizeManagedPark(context.Background(), prefix)
	if err != nil {
		t.Fatalf("normalize park: %v", err)
	}
	entry := BypassHandoverJournalEntry{
		Prefix: prefix, Source: routing.SelectedDNS, SourceIdentity: source, ExpectedPark: park, TargetIdentity: target,
	}
	if outcome == "" {
		entry.ParkConfirmed = true
		entry.SourceRouteAbsent = true
		entry.TargetRouteConfirmed = true
		entry.ParkRemoved = true
	}
	handover := BypassHandoverJournal{
		SourceRole: "one", TargetRole: "two", ActivationID: startupHandoverActivation,
		ModeGeneration: 1, Zone: config.BypassList, SourceZone: "one-zone", PermitRevision: 1,
		Outcome: outcome, Entries: []BypassHandoverJournalEntry{entry},
	}
	journal := ProfileSwitchJournal{
		Operation: BypassModeOperation, Phase: ProfileSwitchBypassCommitted,
		ID: "0123456789abcdef0123456789abcdef", FromDefault: "one", ToDefault: "two",
		BypassHandover: &handover,
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write bypass journal: %v", err)
	}
	if seedKernelRows {
		fake.mu.Lock()
		fake.rows[prefix.String()] = []routing.SelectedKernelRow{
			{Kind: routing.SelectedKernelRoute, Route: source},
			{Kind: routing.SelectedKernelRoute, Route: target},
			{Kind: routing.SelectedKernelPark, Park: park},
		}
		fake.mu.Unlock()
	}
	return stateDir, handover, prefix
}

func restoreAllOffHandoverState(t *testing.T, manager *Manager, stateDir string) {
	t.Helper()
	marker := &managedModeMarker{
		Socket: filepath.Join(stateDir, "core.sock"), ActivationID: startupHandoverActivation, ModeGeneration: 1,
	}
	if err := manager.restoreManagedCheckpoints(marker); err != nil {
		t.Fatalf("restore managed bypass checkpoints: %v", err)
	}
	desired := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"one": false, "two": false}}
	if err := manager.PrepareStartupRoutingIntent(desired); err != nil {
		t.Fatalf("prepare all-off startup: %v", err)
	}
}

func prepareAllOffStopRequestFinalizer(t *testing.T) (*Manager, string, ProfileSwitchJournal) {
	t.Helper()
	manager, fake := allOffStartupManager(t)
	stateDir, _, _ := prepareAllOffHandoverJournal(t, manager, fake, "", false)
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists {
		t.Fatalf("read all-off startup journal fixture: exists=%t err=%v", exists, err)
	}
	journal.Schema = ProfileSwitchJournalSchema
	journal.Phase = ProfileSwitchBypassInProgress
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentDisconnectAll
	journal.FromProfile, journal.ToProfile = "default", "default"
	journal.FromDefault, journal.ToDefault = "one", config.BypassDirect
	journal.ConfiguredDefault = "one"
	journal.PreviousDesired = profileSwitchTestDesired("default", map[string]bool{"one": true, "two": true})
	journal.TargetDesired = profileSwitchTestDesired("default", map[string]bool{"one": false, "two": false})
	journal.StopRequest = &ProfileSwitchStopRequest{
		ID: strings.Repeat("b", 32), SwitchID: journal.ID,
		ActivationID: startupHandoverActivation, ModeGeneration: 1, Intent: "all_off",
	}
	journal.BypassHandover = nil
	journal.DrainReceipt = nil
	journal.CheckpointCleanup = nil
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write same-journal pending StopRequest fixture: %v", err)
	}
	target := journal.TargetDesired
	if err := manager.desiredStore.Save(context.Background(), target); err != nil {
		t.Fatalf("persist all-off target for StopRequest: %v", err)
	}
	restoreAllOffHandoverState(t, manager, stateDir)
	manager.mu.Lock()
	request := *journal.StopRequest
	manager.pendingStopRequest = &request
	manager.disconnectAllPending = true
	manager.managedActivationID = startupHandoverActivation
	manager.modeGeneration = 1
	manager.recoveryDriver = NewRecoveryDriver(manager, RecoveryServices{})
	manager.bypassTransition = bypassTransition{}
	manager.mu.Unlock()
	return manager, stateDir, journal
}

func TestStartupAllOffStopRequestProofRejectsIdentityAndTargetMismatch(t *testing.T) {
	manager, _, journal := prepareAllOffStopRequestFinalizer(t)
	for _, tc := range []struct {
		name   string
		mutate func(*ProfileSwitchJournal)
	}{
		{name: "request switch identity", mutate: func(j *ProfileSwitchJournal) { j.StopRequest.SwitchID = strings.Repeat("c", 32) }},
		{name: "request activation", mutate: func(j *ProfileSwitchJournal) { j.StopRequest.ActivationID = strings.Repeat("d", 32) }},
		{name: "request mode generation", mutate: func(j *ProfileSwitchJournal) { j.StopRequest.ModeGeneration++ }},
		{name: "enabled target role", mutate: func(j *ProfileSwitchJournal) { j.TargetDesired.Roles["one"] = true }},
		{name: "desired committed without release proof", mutate: func(j *ProfileSwitchJournal) {
			j.Phase = ProfileSwitchDesiredCommitted
		}},
		{name: "in-progress phase claims released roles", mutate: func(j *ProfileSwitchJournal) {
			j.RolesReleased = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := journal
			request := *journal.StopRequest
			candidate.StopRequest = &request
			candidate.TargetDesired = clonePersistedDesiredState(journal.TargetDesired)
			tc.mutate(&candidate)
			if err := manager.validateStartupAllOffStopRequestJournal(context.Background(), candidate, startupHandoverActivation, 1); err == nil {
				t.Fatal("mismatched StopRequest identity or non-all-off target was accepted")
			}
		})
	}
}

func TestStartupAllOffAbsenceProofRejectsForeignRouteRow(t *testing.T) {
	manager, fake := allOffStartupManager(t)
	stateDir, _, _ := prepareAllOffHandoverJournal(t, manager, fake, "", false)
	restoreAllOffHandoverState(t, manager, stateDir)
	// Only a park row or a row that may be a selected-writer is ambiguous
	// ownership; a bare foreign route is not a candidate and is skipped by
	// the proof. The earlier body seeded a foreign row, so this test could
	// only have passed because the missing checkpoint aborted the proof
	// first (fixed in the same change).
	prefix := netip.MustParsePrefix("203.0.113.214/32")
	park := routing.SelectedParkIdentity{
		Kind:     routing.SelectedParkUnreachable,
		Table:    routing.ManagedSelectedRouteTable,
		Protocol: selectedRouteProtocol,
		Metric:   routing.ManagedParkMetric,
	}
	fake.mu.Lock()
	fake.rows[prefix.String()] = []routing.SelectedKernelRow{{
		Kind: routing.SelectedKernelPark, Park: park, Description: "unowned unreachable park",
	}}
	fake.mu.Unlock()
	if err := manager.selectedRoutes.verifyStartupAllOffBypassAbsence(
		context.Background(), []string{"one", "two"}, startupHandoverActivation, 1,
	); err == nil {
		t.Fatal("all-off startup accepted a foreign selected-route row")
	}
}

func TestStartupAllOffAbsenceProofAcceptsRoleWithoutCheckpoint(t *testing.T) {
	// A managed role that never owned a selected route has no
	// selected-routes.json at all. Refusing that state made the first
	// default-route change to such a role impossible: the core answered
	// "found existing bypass route ownership: ... no such file or directory"
	// while the role owned nothing.
	manager, fake := allOffStartupManager(t)
	stateDir, _, _ := prepareAllOffHandoverJournal(t, manager, fake, "", false)
	restoreAllOffHandoverState(t, manager, stateDir)
	if err := manager.selectedRoutes.verifyStartupAllOffBypassAbsence(
		context.Background(), []string{"one", "two"}, startupHandoverActivation, 1,
	); err != nil {
		t.Fatalf("a role without a selected-route checkpoint was rejected: %v", err)
	}

	// The absent checkpoint must not hide live ownership: an unowned park row
	// in the managed table still fails the proof.
	prefix := netip.MustParsePrefix("203.0.113.215/32")
	park := routing.SelectedParkIdentity{
		Kind:     routing.SelectedParkUnreachable,
		Table:    routing.ManagedSelectedRouteTable,
		Protocol: selectedRouteProtocol,
		Metric:   routing.ManagedParkMetric,
	}
	fake.mu.Lock()
	fake.rows[prefix.String()] = []routing.SelectedKernelRow{{
		Kind: routing.SelectedKernelPark, Park: park, Description: "unaccounted park next to a missing checkpoint",
	}}
	fake.mu.Unlock()
	if err := manager.selectedRoutes.verifyStartupAllOffBypassAbsence(
		context.Background(), []string{"one", "two"}, startupHandoverActivation, 1,
	); err == nil {
		t.Fatal("a missing checkpoint hid an unaccounted selected-route row")
	}
}

func TestCompleteStartupAllOffStopRequestRetainsJournalUntilRolesAreStopped(t *testing.T) {
	manager, stateDir, journal := prepareAllOffStopRequestFinalizer(t)
	process := &fakeProcess{done: make(chan error, 1)}
	manager.mu.Lock()
	manager.roles["one"].process = process
	manager.mu.Unlock()
	if err := manager.completeStartupAllOffStopRequest(
		context.Background(), stateDir, journal.ID, journal.StopRequest.ID,
		[]string{"one", "two"}, "one", startupHandoverActivation, 1,
	); err == nil {
		t.Fatal("post-reload finalizer accepted a still-running role process")
	}
	retained, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || retained.ID != journal.ID || retained.StopRequest == nil || retained.StopRequest.ID != journal.StopRequest.ID {
		t.Fatalf("incomplete teardown did not retain the exact original journal: exists=%t err=%v journal=%#v", exists, err, retained)
	}
	manager.mu.Lock()
	manager.roles["one"].process = nil
	manager.mu.Unlock()
	if err := manager.completeStartupAllOffStopRequest(
		context.Background(), stateDir, journal.ID, journal.StopRequest.ID,
		[]string{"one", "two"}, "one", startupHandoverActivation, 1,
	); err != nil {
		t.Fatalf("retry post-reload finalization after role stopped: %v", err)
	}
	if _, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || exists {
		t.Fatalf("fully proven StopRequest journal remains: exists=%t err=%v", exists, err)
	}
}

func TestCompleteStartupAllOffStopRequestProvesLinkedRoleUpdateBeforeRemovingJournal(t *testing.T) {
	manager, stateDir, journal := prepareAllOffStopRequestFinalizer(t)
	manager.mu.Lock()
	configPath := manager.roles["one"].configPath
	request := *journal.StopRequest
	manager.pendingStopRequest = &request
	manager.mu.Unlock()
	oldConfig, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("load role config: %v", err)
	}
	oldImage, err := snapshotPolicyFile(configPath)
	if err != nil {
		t.Fatalf("snapshot role config: %v", err)
	}
	candidate, fieldErrors, err := applyRolePatch(oldConfig, RolePatch{Role: "one", MTU: patchInt(1400)})
	if err != nil {
		t.Fatalf("prepare candidate role config (fields=%+v): %v", fieldErrors, err)
	}
	updateID, err := manager.prepareRoleConfigUpdateJournal("one", 1, oldImage, candidate, nil)
	if err != nil {
		t.Fatalf("prepare interrupted role update: %v", err)
	}
	if err := config.ReplaceTunnelConfig(configPath, candidate); err != nil {
		t.Fatalf("write candidate role config: %v", err)
	}
	if err := markRoleConfigUpdatePhase(stateDir, updateID, roleConfigUpdateRollbackUnknown); err != nil {
		t.Fatalf("mark interrupted role update unproved: %v", err)
	}
	update, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil || !exists {
		t.Fatalf("read interrupted role update: exists=%v err=%v", exists, err)
	}
	stopJournal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || stopJournal.ID != journal.ID || stopJournal.StopRequest == nil {
		t.Fatalf("read StopRequest before linking role update: exists=%v err=%v", exists, err)
	}
	stopJournal.StopRequest.InterruptedRoleUpdate = &InterruptedRoleUpdate{
		ID: update.ID, Role: update.Role, Token: update.Token,
		ActivationID: update.ActivationID, ModeGeneration: update.ModeGeneration,
	}
	if err := WriteProfileSwitchJournal(stateDir, stopJournal); err != nil {
		t.Fatalf("link StopRequest to interrupted role update: %v", err)
	}
	if err := RecoverRoleConfigUpdateJournal(stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("restore the exact old config under the queued StopRequest: %v", err)
	}

	if err := manager.completeStartupAllOffStopRequest(
		context.Background(), stateDir, journal.ID, journal.StopRequest.ID,
		[]string{"one", "two"}, "one", startupHandoverActivation, 1,
	); err != nil {
		t.Fatalf("complete all-off StopRequest with linked role update: %v", err)
	}
	if _, exists, err := readRoleConfigUpdateJournal(stateDir); err != nil || exists {
		t.Fatalf("proven linked role update journal remains after StopRequest completion: exists=%v err=%v", exists, err)
	}
	if got := readRecoveryTestFile(t, configPath); hashImage(got) != update.ConfigOldHash {
		t.Fatal("all-off proof changed the exact original role config")
	}
	if _, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || exists {
		t.Fatalf("fully proven StopRequest journal remains: exists=%v err=%v", exists, err)
	}
}

func TestCompleteStartupBypassDrainFlushesRestoredCheckpointForPendingStop(t *testing.T) {
	manager, fake := allOffStartupManager(t)
	stateDir, handover, prefix := prepareAllOffHandoverJournal(t, manager, fake, "", false)
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists {
		t.Fatalf("read all-off fixture journal: exists=%v err=%v", exists, err)
	}
	stopID, err := NewProfileSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	journal.Schema = ProfileSwitchJournalSchema
	journal.Phase = ProfileSwitchBypassInProgress
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentDisconnectAll
	journal.FromProfile, journal.ToProfile = "default", "default"
	journal.FromDefault, journal.ToDefault = "one", config.BypassDirect
	journal.ConfiguredDefault = "one"
	journal.PreviousDesired = profileSwitchTestDesired("default", map[string]bool{"one": true, "two": true})
	journal.TargetDesired = profileSwitchTestDesired("default", map[string]bool{"one": false, "two": false})
	journal.StopRequest = &ProfileSwitchStopRequest{
		ID: stopID, SwitchID: journal.ID, ActivationID: startupHandoverActivation,
		ModeGeneration: 1, Intent: "all_off",
	}
	journal.BypassHandover = nil
	journal.DrainReceipt = nil
	journal.CheckpointCleanup = nil
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write pending DisconnectAll without a handover journal: %v", err)
	}
	if err := manager.desiredStore.Save(context.Background(), journal.TargetDesired); err != nil {
		t.Fatalf("persist all-off target for pending StopRequest: %v", err)
	}

	entry := handover.Entries[0]
	manager.mu.Lock()
	iface := manager.roles["one"].cfg.Interface
	manager.mu.Unlock()
	owned := entry.SourceIdentity
	park := entry.ExpectedPark
	checkpointEntry := routing.SelectedRoute{
		Role: "one", Zone: config.BypassList, Prefix: prefix, Source: routing.SelectedDNS,
		ToadGeneration: 17, RouteGeneration: 2, Interface: iface,
		Desired: owned, Owned: &owned, State: routing.SelectedActive,
		Park: &routing.SelectedPark{State: routing.SelectedParkActive, Desired: park, Owned: &park},
	}
	roleDir, ok := manager.selectedRoutes.stateDir("one")
	if !ok || roleDir == "" {
		t.Fatal("fixture role has no selected-route checkpoint directory")
	}
	if err := os.MkdirAll(roleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkpoint := routing.SelectedRoutesCheckpoint{
		Schema: 2, Role: "one", RouteGeneration: 2, Entries: []routing.SelectedRoute{checkpointEntry},
		ActivationID: startupHandoverActivation, ModeGeneration: 1,
		Platform: routing.RuntimeCheckpointPlatform(),
	}
	if err := routing.WriteSelectedRoutesCheckpoint(filepath.Join(roleDir, "selected-routes.json"), checkpoint); err != nil {
		t.Fatalf("write pre-existing bypass ownership checkpoint: %v", err)
	}
	fake.mu.Lock()
	fake.rows[prefix.String()] = []routing.SelectedKernelRow{{
		Kind: routing.SelectedKernelPark, Park: park, Description: "exact checkpoint-owned park",
	}}
	fake.mu.Unlock()
	restoreAllOffHandoverState(t, manager, stateDir)
	manager.mu.Lock()
	request := *journal.StopRequest
	manager.pendingStopRequest = &request
	manager.disconnectAllPending = true
	manager.managedActivationID = startupHandoverActivation
	manager.modeGeneration = 1
	manager.recoveryDriver = NewRecoveryDriver(manager, RecoveryServices{})
	manager.mu.Unlock()
	if got := manager.selectedRoutes.RegistrySnapshot("one"); len(got) != 1 || got[0].Prefix != prefix {
		t.Fatalf("startup did not restore the checkpoint-owned bypass entry: %#v", got)
	}

	if err := manager.CompleteStartupBypassDrain(context.Background()); err != nil {
		t.Fatalf("drain the exact restored bypass checkpoint under DisconnectAll: %v", err)
	}
	if got := manager.selectedRoutes.RegistrySnapshot("one"); len(got) != 0 {
		t.Fatalf("checkpoint-owned bypass entry survived all-off startup: %#v", got)
	}
	rows, err := fake.SnapshotSelectedRoutes(context.Background())
	if err != nil || len(rows) != 0 {
		t.Fatalf("exact selected park survived all-off startup: rows=%#v err=%v", rows, err)
	}
	clean, err := routing.ReadSelectedRoutesCheckpoint(filepath.Join(roleDir, "selected-routes.json"))
	if err != nil || len(clean.Entries) != 0 {
		t.Fatalf("all-off startup did not persist an empty checkpoint: entries=%#v err=%v", clean.Entries, err)
	}
	if _, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || exists {
		t.Fatalf("completed pending StopRequest journal remains: exists=%v err=%v", exists, err)
	}
}

func TestRebindStartupAllOffCheckpointBlockersKeepsUnrelatedRecoveryBlocker(t *testing.T) {
	manager, stateDir, journal := prepareAllOffStopRequestFinalizer(t)
	key := bypassHandoverBlockerKey{
		SourceRole: "one", OperationID: strings.Repeat("c", 32), ActivationID: startupHandoverActivation,
	}
	manager.mu.Lock()
	if manager.bypassRecoveryOwners == nil {
		manager.bypassRecoveryOwners = make(map[string]bool)
	}
	if manager.bypassHandoverBlockers == nil {
		manager.bypassHandoverBlockers = make(map[bypassHandoverBlockerKey]string)
	}
	manager.bypassRecoveryOwners["one"] = true
	manager.bypassHandoverBlockers[key] = "durable handover journal is incomplete"
	manager.mu.Unlock()

	err := manager.rebindStartupAllOffCheckpointBlockers(
		context.Background(), stateDir, journal.ID, journal.StopRequest.ID,
		"one", startupHandoverActivation, 1, []string{"one", "two"},
	)
	if err == nil {
		t.Fatal("an unrelated handover blocker was rebound to DisconnectAll")
	}
	manager.mu.Lock()
	ownerPending := manager.bypassRecoveryOwners["one"]
	blocker, blockerPending := manager.bypassHandoverBlockers[key]
	manager.mu.Unlock()
	if !ownerPending || !blockerPending || blocker != "durable handover journal is incomplete" {
		t.Fatalf("the unrelated handover blocker was changed: owner=%t pending=%t reason=%q", ownerPending, blockerPending, blocker)
	}
}

func TestValidateStartupDesiredPolicyAllOffKeepsOwnerDormant(t *testing.T) {
	manager, _ := allOffStartupManager(t)
	// Every configured role desired=false: explicit all-off. The configured
	// owner stays dormant — validation must accept it (R8B §2.8 row 1).
	desired := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"one": false, "two": false}}
	if err := manager.ValidateStartupDesiredPolicy(desired); err != nil {
		t.Fatalf("all-off with a configured owner must validate: %v", err)
	}
	// Missing desired intent (nil Roles, the missing-desired.json synthesis):
	// the same safe all-off (R8B §2.8 row 2).
	if err := manager.ValidateStartupDesiredPolicy(PersistedDesiredState{ActiveProfile: "default"}); err != nil {
		t.Fatalf("missing desired intent must validate as all-off: %v", err)
	}
	// A bypass owner desired=false while a sibling stays desired IS a
	// contradiction (R8B §2.8 row 4).
	partial := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"one": false, "two": true}}
	if err := manager.ValidateStartupDesiredPolicy(partial); err == nil {
		t.Fatal("the bypass owner desired=false beside a desired sibling must fail startup")
	} else if !strings.Contains(err.Error(), "contradicts the operator intent") {
		t.Fatalf("unexpected contradiction error: %v", err)
	}
}

func TestPrepareStartupRoutingIntentAllOffFlipsEffectiveDirect(t *testing.T) {
	manager, _ := allOffStartupManager(t)
	desired := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"one": false, "two": false}}
	if err := manager.PrepareStartupRoutingIntent(desired); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	manager.mu.Lock()
	effective := manager.bypassMode
	configured := manager.configuredBypassOwner
	drain := manager.startupBypassDrainOwner
	status := manager.desiredStateStatus
	manager.mu.Unlock()
	if effective != config.BypassDirect {
		t.Fatalf("the effective bypass mode = %q, want direct", effective)
	}
	if configured != "one" {
		t.Fatalf("the configured owner was not retained dormant: %q", configured)
	}
	if drain != "one" {
		t.Fatalf("the drain owner = %q, want one", drain)
	}
	if !strings.Contains(status, "dormant") {
		t.Fatalf("the status must report the dormancy: %q", status)
	}
	// The operator configuration is never rewritten (R8B §2.8: dormant, not
	// deleted).
	mode, err := config.ReadBypassModeStrict(manager.bypassConfigPath)
	if err != nil {
		t.Fatalf("read back bypass.conf: %v", err)
	}
	if mode != "one" {
		t.Fatalf("bypass.conf was rewritten: %q", mode)
	}
	if err := manager.RegenerateLeshyConfig(); err != nil {
		t.Fatalf("render all-off Leshy config: %v", err)
	}
	data, err := os.ReadFile(manager.leshyConfigFile())
	if err != nil {
		t.Fatalf("read all-off Leshy config: %v", err)
	}
	bypassZone := "name = \"" + config.BypassList + "\""
	if strings.Contains(string(data), bypassZone) {
		t.Fatalf("all-off render kept the configured owner's synthetic catch-all zone:\n%s", data)
	}
	persistedDefaults, err := config.ReadProfileDefaults(manager.configDir)
	if err != nil {
		t.Fatalf("read migrated profile defaults: %v", err)
	}
	if persistedDefaults.Profiles["default"] != "one" {
		t.Fatalf("legacy bypass owner was not migrated to the active profile: %#v", persistedDefaults.Profiles)
	}
	// A non-all-off intent must not flip anything.
	manager2, _ := allOffStartupManager(t)
	desiredOn := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"one": true}}
	if err := manager2.PrepareStartupRoutingIntent(desiredOn); err != nil {
		t.Fatalf("prepare (owner desired): %v", err)
	}
	manager2.mu.Lock()
	mode = manager2.bypassMode
	manager2.mu.Unlock()
	if mode != "one" {
		t.Fatalf("a desired owner must keep the configured mode: %q", mode)
	}
	if err := manager2.RegenerateLeshyConfig(); err != nil {
		t.Fatalf("render active desired Leshy config before role process start: %v", err)
	}
	activeData, err := os.ReadFile(manager2.leshyConfigFile())
	if err != nil {
		t.Fatalf("read active desired Leshy config: %v", err)
	}
	if !strings.Contains(string(activeData), bypassZone) {
		t.Fatalf("active desired owner lost its catch-all before the role process started:\n%s", activeData)
	}
}

func TestPrepareStartupRoutingIntentKeepsExplicitPreferenceOverLegacyOwner(t *testing.T) {
	manager, _ := allOffStartupManager(t)
	explicit := config.ProfileDefaults{
		Schema:   config.ProfileDefaultsSchema,
		Profiles: map[string]string{"default": "two"},
	}
	if err := config.WriteProfileDefaults(manager.configDir, explicit); err != nil {
		t.Fatalf("write explicit profile preference: %v", err)
	}
	manager.mu.Lock()
	manager.profileDefaults = map[string]string{"default": "two"}
	manager.mu.Unlock()
	desired := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"one": false, "two": false}}
	if err := manager.PrepareStartupRoutingIntent(desired); err != nil {
		t.Fatalf("prepare all-off startup with an explicit preference: %v", err)
	}
	manager.mu.Lock()
	configured := manager.configuredBypassOwner
	drain := manager.startupBypassDrainOwner
	effective := manager.bypassMode
	manager.mu.Unlock()
	if configured != "two" || drain != "one" || effective != config.BypassDirect {
		t.Fatalf("startup preference/drain/effective state = %q/%q/%q, want two/one/direct", configured, drain, effective)
	}
	persisted, err := config.ReadProfileDefaults(manager.configDir)
	if err != nil {
		t.Fatalf("read explicit profile preference: %v", err)
	}
	if persisted.Profiles["default"] != "two" {
		t.Fatalf("legacy bypass owner overwrote explicit profile preference: %#v", persisted.Profiles)
	}
}

func TestDisconnectAllRetainsSavedDormantDefault(t *testing.T) {
	manager, _ := managedBypassManager(t)
	connectBypassRoles(t, manager, "one", "two")
	if err := manager.SetBypassMode("two"); err != nil {
		t.Fatalf("set active profile default: %v", err)
	}
	if err := manager.DisconnectAll(); err != nil {
		t.Fatalf("DisconnectAll: %v", err)
	}
	configuredFileMode, err := config.ReadBypassModeStrict(manager.bypassConfigPath)
	if err != nil {
		t.Fatalf("read bypass.conf after DisconnectAll: %v", err)
	}
	if configuredFileMode != "two" {
		t.Fatalf("DisconnectAll changed the configured bypass owner: %q", configuredFileMode)
	}
	manager.mu.Lock()
	configured := manager.configuredBypassOwner
	effective := manager.effectiveBypassModeLocked()
	allOff := true
	for _, role := range manager.roles {
		if role != nil && role.enabled {
			allOff = false
		}
	}
	proofed := manager.desiredDefaultPolicyProven
	proof := manager.desiredDefaultPolicyProofState
	manager.mu.Unlock()
	if configured != "two" || effective != config.BypassDirect || !allOff || !proofed || proof.DormantOwner != "two" {
		t.Fatalf("DisconnectAll state configured=%q effective=%q allOff=%v proofed=%v dormant=%q", configured, effective, allOff, proofed, proof.DormantOwner)
	}
	defaults, err := config.ReadProfileDefaults(manager.configDir)
	if err != nil {
		t.Fatalf("read saved profile defaults: %v", err)
	}
	if defaults.Profiles["default"] != "two" {
		t.Fatalf("DisconnectAll changed the saved profile default: %#v", defaults.Profiles)
	}

	// Simulate the following startup: all-off remains durable, the explicit
	// profile preference stays dormant, and no role is started automatically.
	desired, err := manager.desiredStore.Load(context.Background())
	if err != nil {
		t.Fatalf("read desired state after DisconnectAll: %v", err)
	}
	if !desiredStateAllOff(desired) {
		t.Fatalf("DisconnectAll did not persist all-off desired state: %#v", desired)
	}
	if err := manager.PrepareStartupRoutingIntent(desired); err != nil {
		t.Fatalf("prepare restarted all-off state: %v", err)
	}
	if err := manager.RestoreDesiredState(context.Background(), desired); err != nil {
		t.Fatalf("restore the restarted all-off desired state: %v", err)
	}
	manager.mu.Lock()
	configured = manager.configuredBypassOwner
	effective = manager.effectiveBypassModeLocked()
	startedDuringStartup := false
	for _, role := range manager.roles {
		if role != nil && role.enabled {
			startedDuringStartup = true
		}
	}
	manager.mu.Unlock()
	if configured != "two" || effective != config.BypassDirect || startedDuringStartup {
		t.Fatalf("restarted all-off state configured=%q effective=%q started=%v, want two/direct/false", configured, effective, startedDuringStartup)
	}

	// An explicit ConnectAll restores the saved owner along with the roles.
	warmup := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			manager.mu.Lock()
			role := manager.roles["two"]
			var process Process
			transitionID := ""
			if role != nil {
				process = role.process
				transitionID = role.profileWarmupID
			}
			manager.mu.Unlock()
			if process == nil || transitionID == "" {
				time.Sleep(time.Millisecond)
				continue
			}

			snapshot := readyRuntime("", true, true).Toad
			snapshot.Generation = 1
			snapshot.RouteReady = true
			live, accepted := manager.observeToadSnapshotForProcess("two", process, snapshot)
			if !live || !accepted {
				warmup <- errors.New("test Toad snapshot was not accepted")
				return
			}
			productRole, ok := manager.product.Role("two")
			if !ok || !manager.product.UpdateRoleResources(
				"two", productRole.Endpoint, productRole.Publication, productRole.Parking,
				readyRuntime("", true, true).Validation,
			) {
				warmup <- errors.New("test target validation was not accepted")
				return
			}
			manager.mu.Lock()
			role = manager.roles["two"]
			if role == nil || role.process != process || role.profileWarmupID != transitionID {
				manager.mu.Unlock()
				warmup <- errors.New("test warmup target changed before readiness")
				return
			}
			role.profileWarmupReady = true
			manager.roles["two"] = role
			manager.bumpLocked()
			manager.mu.Unlock()
			warmup <- nil
			return
		}
		warmup <- errors.New("test target did not enter warmup")
	}()
	if err := manager.ConnectAll(context.Background()); err != nil {
		t.Fatalf("ConnectAll after all-off restart: %v", err)
	}
	if err := <-warmup; err != nil {
		t.Fatalf("prepare ConnectAll target readiness: %v", err)
	}
	manager.mu.Lock()
	configured = manager.configuredBypassOwner
	effective = manager.effectiveBypassModeLocked()
	allOn := true
	for _, role := range manager.roles {
		if role == nil || !role.enabled {
			allOn = false
		}
	}
	manager.mu.Unlock()
	if configured != "two" || effective != "two" || !allOn {
		t.Fatalf("ConnectAll restored configured=%q effective=%q allOn=%v, want two/two/true", configured, effective, allOn)
	}
	configuredFileMode, err = config.ReadBypassModeStrict(manager.bypassConfigPath)
	if err != nil {
		t.Fatalf("read bypass.conf after ConnectAll: %v", err)
	}
	if configuredFileMode != "two" {
		t.Fatalf("ConnectAll rewrote the configured bypass owner: %q", configuredFileMode)
	}
}

func TestCompleteStartupBypassDrainKeepsUnrelatedPolicyBlocker(t *testing.T) {
	manager, fake := allOffStartupManager(t)
	stateDir, _, prefix := prepareAllOffHandoverJournal(t, manager, fake, "", true)
	restoreAllOffHandoverState(t, manager, stateDir)
	// Bypass rows may be removed only under the exact durable handover journal.
	// The completion may clear its own startup fence, but not this independent
	// profile-composition quarantine.
	manager.mu.Lock()
	manager.quarantinePolicyAuthorityLocked(policyAuthorityProfileComposition, "composition", "profile composition rollback remains unproved")
	manager.mu.Unlock()

	if err := manager.CompleteStartupBypassDrain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if snapshot := manager.selectedRoutes.RegistrySnapshot("one"); len(snapshot) != 0 {
		t.Fatalf("the synthetic bypass evidence survived the drain: %#v", snapshot)
	}
	rows, err := fake.SnapshotSelectedRoutes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows[prefix]) != 0 || len(fake.removes) == 0 || fake.parkRemoves == 0 {
		t.Fatalf("the exact journal-backed route and park were not drained: rows=%#v routeRemoves=%d parkRemoves=%d", rows[prefix], len(fake.removes), fake.parkRemoves)
	}
	// The drain resolved the decision: no second drain, no dormant fence.
	manager.mu.Lock()
	drain := manager.startupBypassDrainOwner
	transition := manager.bypassTransition
	quarantine := manager.policyAuthorityError
	effective := manager.bypassMode
	manager.mu.Unlock()
	if drain != "" {
		t.Fatalf("the drain owner stayed armed: %q", drain)
	}
	if transition.Active {
		t.Fatalf("the bypass fence survived the drain: %#v", transition)
	}
	if quarantine != "profile composition rollback remains unproved" {
		t.Fatalf("the bypass drain cleared an unrelated profile-composition blocker: %q", quarantine)
	}
	if effective != config.BypassDirect {
		t.Fatalf("the effective bypass mode = %q, want direct", effective)
	}
	// bypass.conf still carries the operator's decision.
	mode, err := config.ReadBypassModeStrict(manager.bypassConfigPath)
	if err != nil {
		t.Fatalf("read back bypass.conf: %v", err)
	}
	if mode != "one" {
		t.Fatalf("bypass.conf was rewritten by the drain: %q", mode)
	}
}

func TestCompleteStartupBypassDrainUsesJournalWhenRegistryRowsAreMissing(t *testing.T) {
	manager, fake := allOffStartupManager(t)
	stateDir, handover, prefix := prepareAllOffHandoverJournal(t, manager, fake, "", true)
	restoreAllOffHandoverState(t, manager, stateDir)

	if snapshot := manager.selectedRoutes.RegistrySnapshot("one"); len(snapshot) != 0 {
		t.Fatalf("fixture unexpectedly restored a source registry row: %#v", snapshot)
	}
	if snapshot := manager.selectedRoutes.RegistrySnapshot("two"); len(snapshot) != 0 {
		t.Fatalf("fixture unexpectedly restored a target registry row: %#v", snapshot)
	}
	if err := manager.CompleteStartupBypassDrain(context.Background()); err != nil {
		t.Fatalf("drain all-off handover: %v", err)
	}
	rows, err := fake.SnapshotSelectedRoutes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := rows[prefix]; len(got) != 0 {
		t.Fatalf("journal-owned kernel rows survived the all-off drain: %#v", got)
	}
	if len(fake.removes) != 2 || fake.parkRemoves == 0 {
		t.Fatalf("the drain did not remove the two exact routes and park: routes=%d parks=%d", len(fake.removes), fake.parkRemoves)
	}
	for _, role := range []string{"one", "two"} {
		checkpoint, err := routing.ReadSelectedRoutesCheckpoint(filepath.Join(stateDir, "roles", role, "selected-routes.json"))
		if err != nil {
			t.Fatalf("read %s checkpoint: %v", role, err)
		}
		for _, entry := range checkpoint.Entries {
			if entry.Zone == config.BypassList {
				t.Fatalf("%s checkpoint retained bypass record %s", role, entry.Prefix)
			}
		}
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || exists {
		t.Fatalf("completed all-off handover journal remains: exists=%t err=%v journal=%#v", exists, err, journal)
	}
	if len(fake.reconciles) != 0 {
		t.Fatalf("all-off startup replayed a selected route: %#v", fake.reconciles)
	}
	manager.mu.Lock()
	transition := manager.bypassTransition
	quarantine := manager.policyAuthorityError
	manager.mu.Unlock()
	if transition.Active || quarantine != "" {
		t.Fatalf("all-off proof did not clear the startup fence: transition=%#v quarantine=%q", transition, quarantine)
	}
	if len(handover.Entries) != 1 {
		t.Fatalf("unexpected fixture handover: %#v", handover)
	}
}

func TestCompleteStartupBypassDrainFinishesPersistedAllOffOutcomeWithoutTargetReplay(t *testing.T) {
	manager, fake := allOffStartupManager(t)
	stateDir, _, _ := prepareAllOffHandoverJournal(t, manager, fake, BypassHandoverOutcomeDrainedAllOff, false)
	restoreAllOffHandoverState(t, manager, stateDir)

	if err := manager.CompleteStartupBypassDrain(context.Background()); err != nil {
		t.Fatalf("finish interrupted all-off drain: %v", err)
	}
	if len(fake.reconciles) != 0 || len(fake.rows) != 0 {
		t.Fatalf("restart replayed the target route after all-off was durably recorded: reconciles=%#v rows=%#v", fake.reconciles, fake.rows)
	}
	if _, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || exists {
		t.Fatalf("persisted all-off journal was not retired: exists=%t err=%v", exists, err)
	}
	manager.mu.Lock()
	transition := manager.bypassTransition
	manager.mu.Unlock()
	if transition.Active {
		t.Fatalf("startup fence survived the completed all-off recovery: %#v", transition)
	}
}

func TestCompleteStartupBypassDrainPersistsReceiptAndRetainsStopFence(t *testing.T) {
	manager, fake := allOffStartupManager(t)
	stateDir, _, _ := prepareAllOffHandoverJournal(t, manager, fake, BypassHandoverOutcomeDrainedAllOff, false)
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists {
		t.Fatalf("read all-off fixture journal: exists=%t err=%v", exists, err)
	}
	stopID, err := NewProfileSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentDisconnectAll
	journal.Phase = ProfileSwitchBypassInProgress
	journal.FromProfile, journal.ToProfile = "default", "default"
	journal.FromDefault, journal.ToDefault = "one", config.BypassDirect
	journal.ConfiguredDefault = "one"
	journal.PreviousDesired = profileSwitchTestDesired("default", map[string]bool{"one": true, "two": true})
	journal.TargetDesired = profileSwitchTestDesired("default", map[string]bool{"one": false, "two": false})
	journal.StopRequest = &ProfileSwitchStopRequest{
		ID: stopID, SwitchID: journal.ID, ActivationID: startupHandoverActivation,
		ModeGeneration: 1, Intent: "all_off",
	}
	journal.BypassHandover.TargetKind = routing.HandoverTargetDirect
	journal.BypassHandover.TargetRole = ""
	for i := range journal.BypassHandover.Entries {
		journal.BypassHandover.Entries[i].TargetIdentity = routing.SelectedRouteIdentity{}
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write pending DisconnectAll fixture: %v", err)
	}
	restoreAllOffHandoverState(t, manager, stateDir)

	if err := manager.CompleteStartupBypassDrain(context.Background()); err != nil {
		t.Fatalf("complete pending all-off startup drain: %v", err)
	}
	completed, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || completed.DrainReceipt == nil || completed.StopRequest == nil {
		t.Fatalf("pending DisconnectAll receipt was not retained: exists=%t err=%v journal=%#v", exists, err, completed)
	}
	if completed.StopRequest.ID != stopID || completed.DrainReceipt.Hold.OperationID != completed.ID ||
		completed.DrainReceipt.Hold.OriginOperationID != completed.ID ||
		completed.DrainReceipt.Hold.StopRequestID != stopID || completed.DrainReceipt.Hold.Revision != 2 {
		t.Fatalf("receipt lost the stop or handover identity: %#v", completed.DrainReceipt)
	}
	if len(fake.handoverHolds) != len(completed.DrainReceipt.Hold.Entries) || len(fake.handoverFences) != 0 {
		t.Fatalf("startup did not convert writer fences to exact deny-only holds: holds=%#v fences=%#v", fake.handoverHolds, fake.handoverFences)
	}
	manager.mu.Lock()
	transition := manager.bypassTransition
	drainOwner := manager.startupBypassDrainOwner
	manager.mu.Unlock()
	if !transition.Active || transition.OperationID != completed.ID || drainOwner != "" {
		t.Fatalf("startup did not retain the stop admission fence after clearing its drain owner: transition=%#v drain=%q", transition, drainOwner)
	}
}
