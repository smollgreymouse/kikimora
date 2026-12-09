package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

type checkpointCleanupTestFixture struct {
	journal  ProfileSwitchJournal
	selected *SelectedRouteManager
	stateDir string
	paths    map[string]string
	sources  map[string][]byte
	targets  map[string][]byte
}

func newCheckpointCleanupTestFixture(t *testing.T, roles []string) checkpointCleanupTestFixture {
	t.Helper()
	stateDir := t.TempDir()
	root := t.TempDir()
	activationID := strings.Repeat("a", 32)
	stateDirs := make(map[string]string, len(roles))
	paths := make(map[string]string, len(roles))
	sources := make(map[string][]byte, len(roles))
	targets := make(map[string][]byte, len(roles))
	witnesses := make([]BypassDrainCheckpointWitness, 0, len(roles))
	plan := BypassDrainCheckpointCleanupPlan{Version: 1, Entries: make([]BypassDrainCheckpointCleanupPlanEntry, 0, len(roles))}

	for i, role := range roles {
		roleDir := filepath.Join(root, role)
		if err := os.MkdirAll(roleDir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(roleDir, "selected-routes.json")
		source := routing.SelectedRoutesCheckpoint{
			Schema: routing.SelectedRoutesCheckpointSchema, Role: role, RouteGeneration: uint64(90 + i),
			Entries: make([]routing.SelectedRoute, 0), ActivationID: activationID,
			ModeGeneration: 1, Platform: routing.RuntimeCheckpointPlatform(),
		}
		if err := routing.WriteSelectedRoutesCheckpoint(path, source); err != nil {
			t.Fatal(err)
		}
		sourceBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sourceDigest := sha256.Sum256(sourceBytes)
		witness := BypassDrainCheckpointWitness{Role: role, SHA256: hex.EncodeToString(sourceDigest[:])}
		witnesses = append(witnesses, witness)
		target := source
		target.RouteGeneration++
		targetBytes, err := json.Marshal(target)
		if err != nil {
			t.Fatal(err)
		}
		targetBytes = append(targetBytes, '\n')
		targetDigest := sha256.Sum256(targetBytes)
		plan.Entries = append(plan.Entries, BypassDrainCheckpointCleanupPlanEntry{
			Role: role, Path: path, ActivationID: activationID, ModeGeneration: 1,
			SourceRouteGeneration: source.RouteGeneration, TargetRouteGeneration: target.RouteGeneration,
			SourceSHA256: witness.SHA256, TargetSHA256: hex.EncodeToString(targetDigest[:]), TargetBytes: targetBytes,
		})
		stateDirs[role] = roleDir
		paths[role] = path
		sources[role] = sourceBytes
		targets[role] = targetBytes
	}

	journal := newBypassDrainReceiptJournal(t)
	journal.Schema = ProfileSwitchJournalCheckpointCleanupSchema
	journal.Phase = ProfileSwitchCheckpointCleanupPending
	journal.RolesReleased = true
	journal.FromDefault = roles[0]
	journal.ConfiguredDefault = roles[0]
	journal.PreviousDesired = profileSwitchTestDesired("home", func() map[string]bool {
		values := make(map[string]bool, len(roles))
		for _, role := range roles {
			values[role] = true
		}
		return values
	}())
	journal.TargetDesired = profileSwitchTestDesired("home", func() map[string]bool {
		values := make(map[string]bool, len(roles))
		for _, role := range roles {
			values[role] = false
		}
		return values
	}())
	journal.StopRequest.ActivationID = activationID
	journal.StopRequest.ModeGeneration = 1
	journal.DrainReceipt.Hold.ActivationID = activationID
	journal.DrainReceipt.Hold.ModeGeneration = 1
	journal.DrainReceipt.Hold.SourceRole = roles[0]
	journal.DrainReceipt.Hold.SourceZone = roles[0]
	journal.DrainReceipt.CheckpointWitnesses = witnesses
	journal.BypassHandover.SourceRole = roles[0]
	journal.BypassHandover.SourceZone = roles[0]
	journal.BypassHandover.ActivationID = activationID
	journal.BypassHandover.ModeGeneration = 1
	journal.CheckpointCleanup = &plan
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write schema-5 cleanup journal: %v", err)
	}
	selected := &SelectedRouteManager{
		registry:       routing.NewMemorySelectedRegistry(),
		routes:         newSelectedRoutesFake(),
		routesResolved: true,
		stateDir: func(role string) (string, bool) {
			dir, ok := stateDirs[role]
			return dir, ok
		},
		handoverJournalStateDir: func() string { return stateDir },
		roles:                   make(map[string]*selectedRoleState, len(roles)),
	}
	for i, role := range roles {
		selected.roles[role] = &selectedRoleState{routeGeneration: uint64(91 + i)}
	}
	return checkpointCleanupTestFixture{
		journal: journal, selected: selected, stateDir: stateDir,
		paths: paths, sources: sources, targets: targets,
	}
}

func TestRestoreBypassDrainCheckpointCleanupPlanReplaysMixedSourceAndTarget(t *testing.T) {
	fixture := newCheckpointCleanupTestFixture(t, []string{"alpha", "beta"})
	if err := os.WriteFile(fixture.paths["beta"], fixture.targets["beta"], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fixture.selected.restoreBypassDrainCheckpointCleanupPlan(
		context.Background(), fixture.journal, []string{"alpha", "beta"}, strings.Repeat("a", 32), 1, false,
	); err != nil {
		t.Fatalf("replay mixed source/target cleanup state: %v", err)
	}
	for _, role := range []string{"alpha", "beta"} {
		data, err := os.ReadFile(fixture.paths[role])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, fixture.targets[role]) {
			t.Fatalf("checkpoint %q did not reach the planned target", role)
		}
	}
	if err := fixture.selected.restoreBypassDrainCheckpointCleanupPlan(
		context.Background(), fixture.journal, []string{"alpha", "beta"}, strings.Repeat("a", 32), 1, false,
	); err != nil {
		t.Fatalf("accept all-target cleanup replay: %v", err)
	}
}

func TestRestoreBypassDrainCheckpointCleanupPlanRejectsUnknownBytesBeforeAnyWrite(t *testing.T) {
	fixture := newCheckpointCleanupTestFixture(t, []string{"alpha", "beta"})
	unknown := []byte("not a planned checkpoint\n")
	if err := os.WriteFile(fixture.paths["beta"], unknown, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fixture.selected.restoreBypassDrainCheckpointCleanupPlan(
		context.Background(), fixture.journal, []string{"alpha", "beta"}, strings.Repeat("a", 32), 1, false,
	); err == nil {
		t.Fatal("cleanup replay accepted an unrecognized checkpoint digest")
	}
	data, err := os.ReadFile(fixture.paths["alpha"])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, fixture.sources["alpha"]) {
		t.Fatal("cleanup replay wrote an earlier source checkpoint before classifying every file")
	}
}

func TestRecoverProfileSwitchJournalPreservesCheckpointCleanupOperation(t *testing.T) {
	configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
	if err := os.WriteFile(filepath.Join(configDir, "profiles.list"), []byte("home\nwork\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteBypassMode(bypassPath, "one"); err != nil {
		t.Fatal(err)
	}
	journal := newCheckpointCleanupTestFixture(t, []string{"one"}).journal
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write cleanup journal: %v", err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	if err := store.Save(context.Background(), journal.TargetDesired); err != nil {
		t.Fatal(err)
	}
	if err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store); err != nil {
		t.Fatalf("recover cleanup journal: %v", err)
	}
	recovered, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !exists || recovered.ID != journal.ID || recovered.Phase != ProfileSwitchCheckpointCleanupPending {
		t.Fatalf("recovery replaced or removed the checkpoint cleanup operation: exists=%t journal=%#v", exists, recovered)
	}
	persisted, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !persistedDesiredStatesEqual(persisted, journal.TargetDesired) {
		t.Fatal("recovery changed the already-committed all-off desired state")
	}
}

func TestDrainReceiptCheckpointGenerationWriteIsExplicitlyDeferred(t *testing.T) {
	fixture := newDrainReceiptCheckpointFixture(t)
	if _, err := fixture.manager.StartupManagedAuthority(fixture.stateDir); err != nil {
		t.Fatalf("restore receipt guard: %v", err)
	}
	generation, deferred, err := fixture.manager.selectedRoutes.RetireRoleOwnership(context.Background(), "primary")
	if err != nil {
		t.Fatalf("retire empty receipt-protected role: %v", err)
	}
	if !deferred {
		t.Fatal("receipt-protected generation write was not explicitly deferred")
	}
	if generation != 92 {
		t.Fatalf("retirement generation = %d, want 92", generation)
	}
	assertCheckpointBytes(t, fixture.path, fixture.bytes)
}

func schema4DrainReceiptCleanupFixture(t *testing.T) checkpointCleanupTestFixture {
	t.Helper()
	fixture := newCheckpointCleanupTestFixture(t, []string{"alpha", "beta"})
	fixture.journal.Schema = ProfileSwitchJournalSchema
	fixture.journal.Phase = ProfileSwitchDesiredCommitted
	fixture.journal.CheckpointCleanup = nil
	if err := WriteProfileSwitchJournal(fixture.stateDir, fixture.journal); err != nil {
		t.Fatalf("write schema-4 receipt journal: %v", err)
	}
	return fixture
}

func selectedForCheckpointCleanupFixture(fixture checkpointCleanupTestFixture, roles []string) *SelectedRouteManager {
	stateDirs := make(map[string]string, len(roles))
	for role, path := range fixture.paths {
		stateDirs[role] = filepath.Dir(path)
	}
	selected := &SelectedRouteManager{
		registry:       routing.NewMemorySelectedRegistry(),
		routes:         newSelectedRoutesFake(),
		routesResolved: true,
		stateDir: func(role string) (string, bool) {
			dir, ok := stateDirs[role]
			return dir, ok
		},
		handoverJournalStateDir: func() string { return fixture.stateDir },
		roles:                   make(map[string]*selectedRoleState, len(roles)),
	}
	for _, role := range roles {
		selected.roles[role] = &selectedRoleState{routeGeneration: 100}
	}
	return selected
}

func TestSchema4DrainReceiptCleanupPlanSurvivesBothRestartBoundaries(t *testing.T) {
	roles := []string{"alpha", "beta"}
	activationID := strings.Repeat("a", 32)
	fixture := schema4DrainReceiptCleanupFixture(t)
	originalID := fixture.journal.ID
	originalStopID := fixture.journal.StopRequest.ID

	// A process may stop after preparing the plan but before its durable journal
	// write. Re-entry must still see the same schema-4 receipt and StopRequest.
	selected := selectedForCheckpointCleanupFixture(fixture, roles)
	plan, err := selected.prepareBypassDrainCheckpointCleanupPlan(fixture.journal, roles, activationID, 1)
	if err != nil {
		t.Fatalf("prepare schema-5 cleanup plan from schema-4 receipt: %v", err)
	}
	if len(plan.Entries) != len(roles) {
		t.Fatalf("cleanup plan entries = %d, want %d", len(plan.Entries), len(roles))
	}
	beforePlanRestart, exists, err := ReadProfileSwitchJournal(fixture.stateDir)
	if err != nil || !exists {
		t.Fatalf("read journal before plan persistence: exists=%t err=%v", exists, err)
	}
	if beforePlanRestart.Schema != ProfileSwitchJournalSchema || beforePlanRestart.CheckpointCleanup != nil ||
		beforePlanRestart.ID != originalID || beforePlanRestart.StopRequest.ID != originalStopID {
		t.Fatalf("pre-plan restart changed the durable operation: %#v", beforePlanRestart)
	}
	if _, err := selectedForCheckpointCleanupFixture(fixture, roles).prepareBypassDrainCheckpointCleanupPlan(
		beforePlanRestart, roles, activationID, 1,
	); err != nil {
		t.Fatalf("retry schema-5 plan preparation after pre-persist restart: %v", err)
	}
	for role, want := range fixture.sources {
		assertCheckpointBytes(t, fixture.paths[role], want)
	}

	// Any byte change before the plan becomes durable invalidates the schema-4
	// receipt; recovery must preserve every still-valid source checkpoint.
	changed := routing.SelectedRoutesCheckpoint{
		Schema: routing.SelectedRoutesCheckpointSchema, Role: "beta", RouteGeneration: 92,
		Entries: make([]routing.SelectedRoute, 0), ActivationID: activationID,
		ModeGeneration: 1, Platform: routing.RuntimeCheckpointPlatform(),
	}
	if err := routing.WriteSelectedRoutesCheckpoint(fixture.paths["beta"], changed); err != nil {
		t.Fatal(err)
	}
	if _, err := selectedForCheckpointCleanupFixture(fixture, roles).prepareBypassDrainCheckpointCleanupPlan(
		beforePlanRestart, roles, activationID, 1,
	); err == nil {
		t.Fatal("schema-4 receipt accepted a checkpoint changed before plan persistence")
	}
	assertCheckpointBytes(t, fixture.paths["alpha"], fixture.sources["alpha"])
	unchangedJournal, exists, err := ReadProfileSwitchJournal(fixture.stateDir)
	if err != nil || !exists || unchangedJournal.Schema != ProfileSwitchJournalSchema ||
		unchangedJournal.CheckpointCleanup != nil || unchangedJournal.ID != originalID ||
		unchangedJournal.StopRequest.ID != originalStopID {
		t.Fatalf("failed pre-plan proof replaced the schema-4 stop: exists=%t err=%v journal=%#v", exists, err, unchangedJournal)
	}

	// Restore the witnessed source bytes, durably write the schema-5 plan, then
	// emulate a crash after one target checkpoint is replaced but before the
	// journal is removed. A new manager must replay that mixed state in place.
	if err := os.WriteFile(fixture.paths["beta"], fixture.sources["beta"], 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err = selectedForCheckpointCleanupFixture(fixture, roles).prepareBypassDrainCheckpointCleanupPlan(
		beforePlanRestart, roles, activationID, 1,
	)
	if err != nil {
		t.Fatalf("re-prepare schema-5 cleanup plan after restoring exact source: %v", err)
	}
	cleanupJournal := beforePlanRestart
	cleanupJournal.Schema = ProfileSwitchJournalCheckpointCleanupSchema
	cleanupJournal.Phase = ProfileSwitchCheckpointCleanupPending
	cleanupJournal.CheckpointCleanup = &plan
	if err := WriteProfileSwitchJournal(fixture.stateDir, cleanupJournal); err != nil {
		t.Fatalf("persist schema-5 cleanup plan: %v", err)
	}
	if err := os.WriteFile(fixture.paths["alpha"], plan.Entries[0].TargetBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	restartedJournal, exists, err := ReadProfileSwitchJournal(fixture.stateDir)
	if err != nil || !exists {
		t.Fatalf("read schema-5 journal after simulated crash: exists=%t err=%v", exists, err)
	}
	if restartedJournal.ID != originalID || restartedJournal.StopRequest.ID != originalStopID ||
		restartedJournal.Phase != ProfileSwitchCheckpointCleanupPending {
		t.Fatalf("checkpoint replay replaced the original StopRequest: %#v", restartedJournal)
	}
	restarted := selectedForCheckpointCleanupFixture(fixture, roles)
	if err := restarted.restoreBypassDrainCheckpointCleanupPlan(
		context.Background(), restartedJournal, roles, activationID, 1, false,
	); err != nil {
		t.Fatalf("replay mixed source/target cleanup state after restart: %v", err)
	}
	for _, entry := range plan.Entries {
		assertCheckpointBytes(t, fixture.paths[entry.Role], entry.TargetBytes)
	}
	if err := restarted.restoreBypassDrainCheckpointCleanupPlan(
		context.Background(), restartedJournal, roles, activationID, 1, false,
	); err != nil {
		t.Fatalf("replay all-target cleanup state after second restart: %v", err)
	}
	finalJournal, exists, err := ReadProfileSwitchJournal(fixture.stateDir)
	if err != nil || !exists || finalJournal.ID != originalID || finalJournal.StopRequest.ID != originalStopID {
		t.Fatalf("cleanup replay changed the original StopRequest: exists=%t err=%v journal=%#v", exists, err, finalJournal)
	}
}

func prepareCheckpointCleanupStartup(t *testing.T) (*Manager, *selectedRoutesFake, string, ProfileSwitchJournal) {
	t.Helper()
	manager, fake := allOffStartupManager(t)
	stateDir, _, _ := prepareAllOffHandoverJournal(t, manager, fake, BypassHandoverOutcomeDrainedAllOff, false)
	restoreAllOffHandoverState(t, manager, stateDir)
	activationID := startupHandoverActivation
	roles := []string{"one", "two"}
	witnesses := make([]BypassDrainCheckpointWitness, 0, len(roles))
	plan := BypassDrainCheckpointCleanupPlan{Version: 1, Entries: make([]BypassDrainCheckpointCleanupPlanEntry, 0, len(roles))}
	for _, role := range roles {
		path := filepath.Join(stateDir, "roles", role, "selected-routes.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		source := routing.SelectedRoutesCheckpoint{
			Schema: routing.SelectedRoutesCheckpointSchema, Role: role, RouteGeneration: 90,
			Entries: make([]routing.SelectedRoute, 0), ActivationID: activationID,
			ModeGeneration: 1, Platform: routing.RuntimeCheckpointPlatform(),
		}
		if err := routing.WriteSelectedRoutesCheckpoint(path, source); err != nil {
			t.Fatal(err)
		}
		sourceBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sourceDigest := sha256.Sum256(sourceBytes)
		sourceSHA := hex.EncodeToString(sourceDigest[:])
		witnesses = append(witnesses, BypassDrainCheckpointWitness{Role: role, SHA256: sourceSHA})
		target := source
		target.RouteGeneration = 91
		targetBytes, err := json.Marshal(target)
		if err != nil {
			t.Fatal(err)
		}
		targetBytes = append(targetBytes, '\n')
		targetDigest := sha256.Sum256(targetBytes)
		plan.Entries = append(plan.Entries, BypassDrainCheckpointCleanupPlanEntry{
			Role: role, Path: path, ActivationID: activationID, ModeGeneration: 1,
			SourceRouteGeneration: 90, TargetRouteGeneration: 91,
			SourceSHA256: sourceSHA, TargetSHA256: hex.EncodeToString(targetDigest[:]), TargetBytes: targetBytes,
		})
		manager.selectedRoutes.mu.Lock()
		manager.selectedRoutes.roleState(role).routeGeneration = 91
		manager.selectedRoutes.mu.Unlock()
	}

	journal := newBypassDrainReceiptJournal(t)
	journal.Schema = ProfileSwitchJournalCheckpointCleanupSchema
	journal.Phase = ProfileSwitchCheckpointCleanupPending
	journal.RolesReleased = true
	journal.FromProfile, journal.ToProfile = "default", "default"
	journal.FromDefault, journal.ToDefault = "one", config.BypassDirect
	journal.ConfiguredDefault = "one"
	journal.PreviousDesired = profileSwitchTestDesired("default", map[string]bool{"one": true, "two": true})
	journal.TargetDesired = profileSwitchTestDesired("default", map[string]bool{"one": false, "two": false})
	journal.StopRequest.ActivationID = activationID
	journal.StopRequest.ModeGeneration = 1
	journal.DrainReceipt.Hold.ActivationID = activationID
	journal.DrainReceipt.Hold.ModeGeneration = 1
	journal.DrainReceipt.Hold.SourceRole = "one"
	journal.DrainReceipt.Hold.SourceZone = "one-zone"
	journal.DrainReceipt.CheckpointWitnesses = witnesses
	journal.BypassHandover.SourceRole = "one"
	journal.BypassHandover.SourceZone = "one-zone"
	journal.BypassHandover.ActivationID = activationID
	journal.BypassHandover.ModeGeneration = 1
	journal.BypassHandover.TargetKind = routing.HandoverTargetDirect
	journal.BypassHandover.TargetRole = ""
	for i := range journal.BypassHandover.Entries {
		journal.BypassHandover.Entries[i].TargetIdentity = routing.SelectedRouteIdentity{}
	}
	journal.CheckpointCleanup = &plan
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write schema-5 startup cleanup journal: %v", err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	if err := store.Save(context.Background(), journal.TargetDesired); err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	manager.desiredStore = store
	manager.recoveryDriver = NewRecoveryDriver(manager, RecoveryServices{})
	request := *journal.StopRequest
	manager.pendingStopRequest = &request
	manager.disconnectAllPending = true
	// This fixture first prepared an unrelated bypass-mode journal; a fresh
	// startup manager has no in-memory transition until it binds the retained
	// receipt below.
	manager.bypassTransition = bypassTransition{}
	manager.mu.Unlock()
	if err := manager.selectedRoutes.restoreBypassDrainCheckpointCleanupPlan(
		context.Background(), journal, roles, activationID, 1, true,
	); err != nil {
		t.Fatalf("restore startup cleanup plan and deny-only hold: %v", err)
	}
	return manager, fake, stateDir, journal
}

func TestCompleteStartupBypassDrainFinishesOriginalCheckpointCleanupOperation(t *testing.T) {
	manager, fake, stateDir, journal := prepareCheckpointCleanupStartup(t)
	if err := manager.CompleteStartupBypassDrain(context.Background()); err != nil {
		t.Fatalf("finish receipt-backed startup cleanup: %v", err)
	}
	if _, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || exists {
		t.Fatalf("completed cleanup journal remains: exists=%t err=%v", exists, err)
	}
	manager.mu.Lock()
	pending := manager.pendingStopRequest
	drainOwner := manager.startupBypassDrainOwner
	transition := manager.bypassTransition
	manager.mu.Unlock()
	if pending != nil || drainOwner != "" || transition.Active {
		t.Fatalf("startup cleanup retained its stop or route fence: pending=%#v drain=%q transition=%#v", pending, drainOwner, transition)
	}
	if len(fake.reconciles) != 0 {
		t.Fatalf("cleanup replay started a route: %#v", fake.reconciles)
	}
	if len(fake.handoverHolds) != 0 {
		t.Fatalf("completed cleanup left a deny-only hold behind: %#v", fake.handoverHolds)
	}
	if journal.ID == "" {
		t.Fatal("fixture did not retain the original operation identity")
	}
}

func TestCompleteStartupBypassDrainKeepsCleanupJournalAndHoldWhenProofFails(t *testing.T) {
	manager, fake, stateDir, journal := prepareCheckpointCleanupStartup(t)
	corruptPath := filepath.Join(stateDir, "roles", "one", "selected-routes.json")
	if err := os.WriteFile(corruptPath, []byte("unknown checkpoint bytes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.CompleteStartupBypassDrain(context.Background()); err == nil {
		t.Fatal("startup cleanup accepted an unrecognized checkpoint")
	}
	retained, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || retained.ID != journal.ID || retained.Phase != ProfileSwitchCheckpointCleanupPending {
		t.Fatalf("failed proof replaced or removed the cleanup journal: exists=%t err=%v journal=%#v", exists, err, retained)
	}
	manager.mu.Lock()
	pending := manager.pendingStopRequest
	manager.mu.Unlock()
	if pending == nil || pending.ID != journal.StopRequest.ID {
		t.Fatalf("failed proof cleared the original pending stop request: %#v", pending)
	}
	if len(fake.handoverHolds) == 0 {
		t.Fatal("failed proof released the deny-only route hold")
	}
}
