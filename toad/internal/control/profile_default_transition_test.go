package control

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

const profileDefaultTestActivation = "0123456789abcdef0123456789abcdef"

func newProfileDefaultTestJournal(t *testing.T, phase ProfileSwitchPhase) ProfileSwitchJournal {
	t.Helper()
	journal := newProfileSwitchTestJournal(t, phase)
	desired := profileSwitchTestDesired("work", map[string]bool{"one": false, "two": true})
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentSetProfileDefault
	journal.Schema = ProfileSwitchJournalDefaultPolicySchema
	journal.FromProfile, journal.ToProfile = "work", "work"
	journal.FromDefault, journal.ToDefault = config.BypassDirect, "two"
	journal.FromDefaultPresent = false
	journal.ConfiguredDefault = "two"
	journal.ActivationID = profileDefaultTestActivation
	journal.ModeGeneration = 7
	journal.PreviousDesired = clonePersistedDesiredState(desired)
	journal.TargetDesired = clonePersistedDesiredState(desired)
	return journal
}

func TestSetProfileDefaultJournalRequiresIndependentIntentAndGeneration(t *testing.T) {
	_, stateDir, _ := writeProfileSwitchFixture(t)
	journal := newProfileDefaultTestJournal(t, ProfileSwitchPrepared)
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write schema-7 set-profile-default journal: %v", err)
	}

	invalid := journal
	invalid.Schema = ProfileSwitchJournalSchema
	if err := WriteProfileSwitchJournal(t.TempDir(), invalid); err == nil {
		t.Fatal("accepted a set-profile-default journal under the old schema")
	}
	invalid = journal
	invalid.ActivationID = ""
	if err := WriteProfileSwitchJournal(t.TempDir(), invalid); err == nil {
		t.Fatal("accepted a set-profile-default journal without activation identity")
	}
	invalid = journal
	invalid.Phase = ProfileSwitchRollbackPending
	invalid.Intent = ProfileSwitchIntentConnectRole
	if err := WriteProfileSwitchJournal(t.TempDir(), invalid); err == nil {
		t.Fatal("accepted rollback_pending on an existing ConnectRole intent")
	}
}

func TestRecoverSetProfileDefaultBeforeCommitReplaysRollbackAndKeepsDesired(t *testing.T) {
	configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
	journal := newProfileDefaultTestJournal(t, ProfileSwitchBypassInProgress)
	if err := config.WriteProfileDefaults(configDir, config.ProfileDefaults{
		Profiles: map[string]string{"work": "two"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteBypassMode(bypassPath, "two"); err != nil {
		t.Fatal(err)
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatal(err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	if err := store.Save(context.Background(), journal.TargetDesired); err != nil {
		t.Fatal(err)
	}

	for replay := 0; replay < 2; replay++ {
		if err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store); err != nil {
			t.Fatalf("startup replay %d: %v", replay+1, err)
		}
		got, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil || !exists || got.ID != journal.ID || got.Phase != ProfileSwitchRollbackPending {
			t.Fatalf("rollback journal after replay %d = (%+v, exists=%t), err=%v", replay+1, got, exists, err)
		}
		owner, err := config.ReadBypassModeStrict(bypassPath)
		if err != nil || owner != config.BypassDirect {
			t.Fatalf("rollback owner after replay %d = %q, err=%v", replay+1, owner, err)
		}
		defaults, err := config.ReadProfileDefaults(configDir)
		if err != nil || defaults.Profiles["work"] != "" {
			t.Fatalf("rollback preference after replay %d = %+v, err=%v", replay+1, defaults.Profiles, err)
		}
		persisted, err := store.Load(context.Background())
		if err != nil || !persistedDesiredStatesEqual(persisted, journal.TargetDesired) || !persisted.Roles["two"] {
			t.Fatalf("rollback changed the still-desired owner after replay %d: %+v, err=%v", replay+1, persisted, err)
		}
	}
}

func TestRecoverCommittedSetProfileDefaultKeepsForwardDecision(t *testing.T) {
	configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
	journal := newProfileDefaultTestJournal(t, ProfileSwitchBypassCommitted)
	if err := config.WriteProfileDefaults(configDir, config.ProfileDefaults{
		Profiles: map[string]string{"work": "direct"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteBypassMode(bypassPath, "two"); err != nil {
		t.Fatal(err)
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatal(err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	if err := store.Save(context.Background(), journal.TargetDesired); err != nil {
		t.Fatal(err)
	}

	if err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store); err != nil {
		t.Fatal(err)
	}
	got, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || got.ID != journal.ID || got.Phase != ProfileSwitchBypassCommitted {
		t.Fatalf("committed journal = (%+v, exists=%t), err=%v", got, exists, err)
	}
	defaults, err := config.ReadProfileDefaults(configDir)
	if err != nil || defaults.Profiles["work"] != "two" {
		t.Fatalf("committed preference = %+v, err=%v", defaults.Profiles, err)
	}
	owner, err := config.ReadBypassModeStrict(bypassPath)
	if err != nil || owner != "two" {
		t.Fatalf("committed owner = %q, err=%v", owner, err)
	}
}

func TestRecoverSetProfileDefaultRejectsChangedDesiredState(t *testing.T) {
	configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
	journal := newProfileDefaultTestJournal(t, ProfileSwitchBypassInProgress)
	if err := config.WriteBypassMode(bypassPath, "two"); err != nil {
		t.Fatal(err)
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatal(err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	changed := clonePersistedDesiredState(journal.TargetDesired)
	changed.Roles["two"] = false
	if err := store.Save(context.Background(), changed); err != nil {
		t.Fatal(err)
	}

	if err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store); err == nil {
		t.Fatal("recovery accepted desired-state drift")
	}
	got, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || got.ID != journal.ID || got.Phase != ProfileSwitchBypassInProgress {
		t.Fatalf("failed recovery changed its source journal: (%+v, exists=%t), err=%v", got, exists, err)
	}
}

func newLiveProfileDefaultTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	configPath := writeConfigWithZone(t, dir, "primary", "amneziawg2", "primary")
	manager, err := NewManagerWithLegacyAndDeps(dir, []string{configPath}, &fakeLauncher{}, "", "", "", managerDependencies{
		restorePolicy: DeferManagedRestore,
	})
	if err != nil {
		t.Fatalf("new deferred manager: %v", err)
	}
	manager.monitorCancel()
	t.Cleanup(func() { _ = manager.Close() })
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager.SetStateDir(stateDir)
	manager.SetDesiredStateStore(FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")})
	manager.writerLockPath = filepath.Join(dir, "leshy-writer.lock")
	manager.leshyConfigPath = filepath.Join(dir, "leshy", "config.toml")
	manager.routingDir = filepath.Join(dir, "leshy", "domains")
	manager.bypassConfigPath = filepath.Join(dir, "leshy", "bypass.conf")

	activationID := strings.Repeat("a", 32)
	if err := WriteCommittedModeGeneration(stateDir, 7); err != nil {
		t.Fatalf("write committed mode generation: %v", err)
	}
	marker := managedModeMarker{
		Schema: managedModeMarkerSchema, Socket: "/run/kikimora/core.sock", CoreVersion: "test",
		ManagedZones: []string{"primary"}, ActivationID: activationID, ModeGeneration: 7,
	}
	writeMarkerFile(t, manager.managedMarkerPath(), marker)
	manager.applyManagedMarker(&marker)

	if err := config.WriteBypassMode(manager.bypassPath(), config.BypassDirect); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteProfileDefaults(manager.configDir, config.ProfileDefaults{
		Schema: config.ProfileDefaultsSchema, Profiles: map[string]string{},
	}); err != nil {
		t.Fatal(err)
	}
	desired := profileSwitchTestDesired("default", map[string]bool{"primary": true})
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	if err := store.Save(context.Background(), desired); err != nil {
		t.Fatalf("stage desired state: %v", err)
	}
	manager.SetDesiredStateStore(store)
	if err := manager.product.SetRoleDesired(context.Background(), "primary", true); err != nil {
		t.Fatalf("mark AWG role desired: %v", err)
	}
	process := &fakeProcess{done: make(chan error, 1)}
	manager.mu.Lock()
	manager.activeProfile = "default"
	manager.profileDefaults = map[string]string{}
	manager.bypassMode = config.BypassDirect
	manager.bypassModeLoaded = true
	manager.configuredBypassOwner = config.BypassDirect
	role := manager.roles["primary"]
	role.enabled = true
	role.process = process
	role.controlSocket = filepath.Join(dir, "primary.sock")
	manager.roles["primary"] = role
	manager.mu.Unlock()
	snapshot := toadctl.Snapshot{
		Generation: 10, Revision: 1, State: "online", RouteReady: true,
		InterfaceName: "kkprimary", IfIndex: 7, MTU: 1380,
		Addresses: []string{"10.0.0.1/24"},
	}
	if live, accepted := manager.observeToadSnapshotForProcess("primary", process, snapshot); !live || !accepted {
		t.Fatalf("ready AWG snapshot rejected: live=%v accepted=%v", live, accepted)
	}
	if !manager.product.UpdateRoleResources("primary", endpoint.State{}, leshy.PublicationState{}, parking.State{},
		toadctl.ValidationResult{Healthy: true}) {
		t.Fatal("could not mark the connected AWG role healthy")
	}

	fakeRoutes := newSelectedRoutesFake()
	manager.selectedRoutes.SetRoutes(fakeRoutes)
	manager.selectedRoutes.SetRouteAuthorityReady()
	manager.selectedRoutes.SetActivationFence(func(string) (selectedActivationFence, bool) {
		return selectedActivationFence{ActivationID: activationID, ModeGeneration: 7}, true
	})
	checkpointDir, ok := manager.selectedRoutes.stateDir("primary")
	if !ok || checkpointDir == "" {
		t.Fatal("primary role has no selected-route checkpoint directory")
	}
	if err := os.MkdirAll(checkpointDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkpoint := routing.SelectedRoutesCheckpoint{
		Schema: routing.SelectedRoutesCheckpointSchema, Role: "primary", RouteGeneration: 1,
		ActivationID: activationID, ModeGeneration: 7, Entries: []routing.SelectedRoute{},
		Platform: routing.RuntimeCheckpointPlatform(),
	}
	if err := routing.WriteSelectedRoutesCheckpoint(filepath.Join(checkpointDir, "selected-routes.json"), checkpoint); err != nil {
		t.Fatalf("write initial all-off bypass checkpoint: %v", err)
	}
	manager.mu.Lock()
	manager.desiredDefaultPolicyRequired = true
	manager.desiredDefaultPolicyProven = true
	manager.desiredDefaultPolicyProofState = manager.desiredDefaultPolicyProofStateLocked()
	manager.mu.Unlock()
	return manager, stateDir
}

func TestSetProfileDefaultLiveTransitionKeepsReadyRoleDesiredAndFencesAdmission(t *testing.T) {
	manager, stateDir := newLiveProfileDefaultTestManager(t)
	reloads := 0
	manager.reloadHook = func(context.Context) error {
		reloads++
		journal, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil || !exists || journal.Intent != ProfileSwitchIntentSetProfileDefault ||
			journal.Phase != ProfileSwitchBypassInProgress {
			return fmt.Errorf("forward reload did not have its durable in-progress journal: journal=%+v exists=%t err=%v", journal, exists, err)
		}
		manager.mu.Lock()
		admissionReady := manager.routeAuthorityReadyLocked()
		transitionID := manager.compositionTransition.ID
		manager.mu.Unlock()
		productRole, ok := manager.product.Role("primary")
		if admissionReady || transitionID != journal.ID || !ok || !productRole.Desired {
			return fmt.Errorf("forward reload lost the admission fence or desired AWG role: ready=%t transition=%q role=%+v present=%t",
				admissionReady, transitionID, productRole, ok)
		}
		return nil
	}

	if err := manager.SetProfileDefault(context.Background(), "default", "primary"); err != nil {
		t.Fatalf("set connected AWG as the active profile default: %v", err)
	}
	if reloads != 1 {
		t.Fatalf("Leshy reload count = %d, want one forward reload", reloads)
	}
	productRole, ok := manager.product.Role("primary")
	if !ok || !productRole.Desired {
		t.Fatalf("default policy change altered desired AWG state: role=%+v present=%t", productRole, ok)
	}
	if got := manager.ProfileDefault("default"); got != "primary" {
		t.Fatalf("active profile default = %q, want primary", got)
	}
	if owner, err := config.ReadBypassModeStrict(manager.bypassPath()); err != nil || owner != "primary" {
		t.Fatalf("durable effective owner = %q, err=%v", owner, err)
	}
	if _, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || exists {
		t.Fatalf("completed transition journal remains: exists=%t err=%v", exists, err)
	}
	if !manager.Snapshot().RouteAuthorityReady {
		t.Fatal("successful policy proof did not reopen route admission")
	}
}

func TestSetProfileDefaultLiveTransitionRollsBackForwardReloadFailure(t *testing.T) {
	manager, stateDir := newLiveProfileDefaultTestManager(t)
	reloads := 0
	manager.reloadHook = func(context.Context) error {
		reloads++
		journal, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil || !exists || journal.Intent != ProfileSwitchIntentSetProfileDefault {
			return fmt.Errorf("reload %d has no set-profile-default journal: journal=%+v exists=%t err=%v", reloads, journal, exists, err)
		}
		wantPhase, wantOwner := ProfileSwitchBypassInProgress, "primary"
		if reloads == 2 {
			wantPhase, wantOwner = ProfileSwitchRollbackPending, config.BypassDirect
		} else if reloads > 2 {
			return fmt.Errorf("unexpected Leshy reload %d", reloads)
		}
		if journal.Phase != wantPhase {
			return fmt.Errorf("reload %d journal phase = %q, want %q", reloads, journal.Phase, wantPhase)
		}
		owner, err := config.ReadBypassModeStrict(manager.bypassPath())
		if err != nil || owner != wantOwner {
			return fmt.Errorf("reload %d configured owner = %q, want %q, err=%v", reloads, owner, wantOwner, err)
		}
		manager.mu.Lock()
		admissionReady := manager.routeAuthorityReadyLocked()
		transitionID := manager.compositionTransition.ID
		manager.mu.Unlock()
		productRole, ok := manager.product.Role("primary")
		if admissionReady || transitionID != journal.ID || !ok || !productRole.Desired {
			return fmt.Errorf("reload %d lost the transition fence or desired AWG role: ready=%t transition=%q role=%+v present=%t",
				reloads, admissionReady, transitionID, productRole, ok)
		}
		if reloads == 1 {
			return fmt.Errorf("synthetic forward reload failure")
		}
		return nil
	}

	err := manager.SetProfileDefault(context.Background(), "default", "primary")
	if err == nil || !strings.Contains(err.Error(), "synthetic forward reload failure") {
		t.Fatalf("SetProfileDefault error = %v, want the forward reload failure after a proved rollback", err)
	}
	if reloads != 2 {
		t.Fatalf("Leshy reload count = %d, want forward and rollback reloads", reloads)
	}
	productRole, ok := manager.product.Role("primary")
	if !ok || !productRole.Desired {
		t.Fatalf("rollback altered desired AWG state: role=%+v present=%t", productRole, ok)
	}
	if got := manager.ProfileDefault("default"); got != config.BypassDirect {
		t.Fatalf("active profile default after rollback = %q, want direct", got)
	}
	if owner, err := config.ReadBypassModeStrict(manager.bypassPath()); err != nil || owner != config.BypassDirect {
		t.Fatalf("durable owner after rollback = %q, err=%v", owner, err)
	}
	defaults, err := config.ReadProfileDefaults(manager.configDir)
	if err != nil || len(defaults.Profiles) != 0 {
		t.Fatalf("profile defaults after rollback = %+v, err=%v", defaults.Profiles, err)
	}
	if _, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || exists {
		t.Fatalf("proved rollback left a transition journal: exists=%t err=%v", exists, err)
	}
	if !manager.Snapshot().RouteAuthorityReady {
		t.Fatal("proved rollback did not reopen route admission")
	}
}
