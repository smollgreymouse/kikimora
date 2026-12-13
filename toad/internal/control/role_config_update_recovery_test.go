package control

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

func prepareOfflineRoleUpdateRecovery(t *testing.T) (*Manager, RoleConfigUpdateJournal, []byte, []byte) {
	t.Helper()
	manager, oldConfig := editableManager(t, "awg")
	manager.stateDir = filepath.Join(t.TempDir(), "state")
	manager.managedActivationID = "activation-test"
	manager.modeGeneration = 9
	configPath := filepath.Join(manager.configDir, "lab.toml")
	oldImage, err := snapshotPolicyFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	candidate, _, err := applyRolePatch(oldConfig, RolePatch{Role: "lab", MTU: patchInt(1400)})
	if err != nil {
		t.Fatal(err)
	}
	updateID, err := manager.prepareRoleConfigUpdateJournal("lab", 17, oldImage, candidate, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.ReplaceTunnelConfig(configPath, candidate); err != nil {
		t.Fatal(err)
	}
	if err := markRoleConfigUpdatePhase(manager.stateDir, updateID, roleConfigUpdateRollbackUnknown); err != nil {
		t.Fatal(err)
	}
	update, exists, err := readRoleConfigUpdateJournal(manager.stateDir)
	if err != nil || !exists {
		t.Fatalf("read interrupted role update: exists=%v err=%v", exists, err)
	}
	return manager, update, oldImage.Data, readRecoveryTestFile(t, configPath)
}

func readRecoveryTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestQueueInterruptedRoleUpdateDisconnectAllPreservesUndoAndQueuesAllOff(t *testing.T) {
	manager, update, _, _ := prepareOfflineRoleUpdateRecovery(t)
	store := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}
	previous := PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default",
		Roles: map[string]bool{"lab": true, "other": true},
	}
	if err := store.Save(context.Background(), previous); err != nil {
		t.Fatal(err)
	}

	requestID, err := QueueInterruptedRoleUpdateDisconnectAll(
		manager.stateDir, manager.configDir, manager.secretsDir, manager.bypassPath(),
	)
	if err != nil {
		t.Fatalf("queue offline DisconnectAll: %v", err)
	}
	journal, exists, err := ReadProfileSwitchJournal(manager.stateDir)
	if err != nil || !exists {
		t.Fatalf("read queued DisconnectAll: exists=%v err=%v", exists, err)
	}
	request := journal.StopRequest
	if journal.Intent != ProfileSwitchIntentDisconnectAll || journal.Phase != ProfileSwitchPrepared ||
		request == nil || request.ID != requestID || request.SwitchID != journal.ID || request.Intent != "all_off" ||
		request.InterruptedRoleUpdate == nil || !interruptedRoleUpdateMatches(*request.InterruptedRoleUpdate, update) {
		t.Fatalf("queued journal does not bind the exact interrupted update: %+v", journal)
	}
	if !desiredStateAllOff(journal.TargetDesired) || !persistedDesiredStatesEqual(journal.PreviousDesired, previous) {
		t.Fatalf("queued all-off sides are wrong: previous=%+v target=%+v", journal.PreviousDesired, journal.TargetDesired)
	}
	stillDesired, err := store.Load(context.Background())
	if err != nil || !persistedDesiredStatesEqual(stillDesired, previous) {
		t.Fatalf("queueing must preserve desired.json until Core replays the request: %+v err=%v", stillDesired, err)
	}
	if secondID, err := QueueInterruptedRoleUpdateDisconnectAll(
		manager.stateDir, manager.configDir, manager.secretsDir, manager.bypassPath(),
	); err != nil || secondID != requestID {
		t.Fatalf("repeat queue should return the same durable request: id=%q err=%v", secondID, err)
	}
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("startup should restore the exact old config under the queued stop: %v", err)
	}
	if got := readRecoveryTestFile(t, update.ConfigPath); hashImage(got) != update.ConfigOldHash {
		t.Fatal("startup did not restore the journaled original config")
	}
	recovered, exists, err := readRoleConfigUpdateJournal(manager.stateDir)
	if err != nil || !exists || recovered.Phase != roleConfigUpdateRollbackUnknown {
		t.Fatalf("the unproved update must remain until all-off proof: %+v exists=%v err=%v", recovered, exists, err)
	}
}

func TestOfflineInterruptedRoleUpdateDisconnectAllStartupCommitsAllOff(t *testing.T) {
	manager, update, _, _ := prepareOfflineRoleUpdateRecovery(t)
	store := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}
	previous := PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default",
		Roles: map[string]bool{"lab": true, "other": true},
	}
	if err := store.Save(context.Background(), previous); err != nil {
		t.Fatal(err)
	}
	if _, err := QueueInterruptedRoleUpdateDisconnectAll(
		manager.stateDir, manager.configDir, manager.secretsDir, manager.bypassPath(),
	); err != nil {
		t.Fatalf("queue offline DisconnectAll: %v", err)
	}
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("restore the exact original config under the queued stop: %v", err)
	}
	if err := RecoverProfileSwitchJournal(
		context.Background(), manager.stateDir, manager.configDir, manager.bypassPath(), store,
	); err != nil {
		t.Fatalf("recover the queued DisconnectAll before manager startup: %v", err)
	}
	durable, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("read desired state after startup recovery: %v", err)
	}
	if !desiredStateAllOff(durable) {
		t.Fatalf("explicit offline DisconnectAll did not commit its all-off target: %+v", durable)
	}
	if got := readRecoveryTestFile(t, update.ConfigPath); hashImage(got) != update.ConfigOldHash {
		t.Fatal("offline all-off recovery changed the exact original role config")
	}
	recovered, exists, err := readRoleConfigUpdateJournal(manager.stateDir)
	if err != nil || !exists || recovered.Phase != roleConfigUpdateRollbackUnknown {
		t.Fatalf("the unproved role update must remain until normal all-off proof: %+v exists=%v err=%v", recovered, exists, err)
	}
	stopJournal, exists, err := ReadProfileSwitchJournal(manager.stateDir)
	if err != nil || !exists || stopJournal.Phase != ProfileSwitchBypassInProgress ||
		stopJournal.StopRequest == nil || stopJournal.StopRequest.InterruptedRoleUpdate == nil ||
		!interruptedRoleUpdateMatches(*stopJournal.StopRequest.InterruptedRoleUpdate, update) {
		t.Fatalf("startup must preserve the linked StopRequest and advance its phase for all-off route recovery: %+v exists=%v err=%v", stopJournal, exists, err)
	}
}

func TestOfflineInterruptedRoleUpdateDisconnectAllCompletesWithDirectOwnerWithoutDrainReceipt(t *testing.T) {
	manager, update, oldConfig, _ := prepareOfflineRoleUpdateRecovery(t)
	store := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}
	previous := PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default",
		Roles: map[string]bool{"lab": true},
	}
	if err := store.Save(context.Background(), previous); err != nil {
		t.Fatal(err)
	}
	if _, err := QueueInterruptedRoleUpdateDisconnectAll(
		manager.stateDir, manager.configDir, manager.secretsDir, manager.bypassPath(),
	); err != nil {
		t.Fatalf("queue offline DisconnectAll: %v", err)
	}
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("restore the exact original role config: %v", err)
	}
	manager.SetDesiredStateStore(store)
	if err := manager.LoadPendingStopRequest(); err != nil {
		t.Fatalf("restore the queued DisconnectAll request: %v", err)
	}
	if err := config.WriteBypassMode(manager.bypassPath(), config.BypassDirect); err != nil {
		t.Fatalf("persist direct bypass policy: %v", err)
	}
	manager.mu.Lock()
	manager.bypassMode = config.BypassDirect
	manager.bypassModeLoaded = true
	manager.configuredBypassOwner = config.BypassDirect
	manager.mu.Unlock()

	if got := readRecoveryTestFile(t, update.ConfigPath); hashImage(got) != update.ConfigOldHash ||
		string(got) != string(oldConfig) {
		t.Fatal("startup did not restore the exact original role config")
	}
	if err := manager.DisconnectAll(); err != nil {
		t.Fatalf("complete the direct-default DisconnectAll without a route handover receipt: %v", err)
	}
	if _, exists, err := ReadProfileSwitchJournal(manager.stateDir); err != nil || exists {
		t.Fatalf("completed all-off operation still has its profile journal: exists=%v err=%v", exists, err)
	}
	if _, exists, err := readRoleConfigUpdateJournal(manager.stateDir); err != nil || exists {
		t.Fatalf("proven interrupted role update was not cleaned: exists=%v err=%v", exists, err)
	}
	durable, err := store.Load(context.Background())
	if err != nil || !desiredStateAllOff(durable) {
		t.Fatalf("direct-default recovery did not keep the all-off target durable: %+v err=%v", durable, err)
	}
	if got := readRecoveryTestFile(t, update.ConfigPath); hashImage(got) != update.ConfigOldHash ||
		string(got) != string(oldConfig) {
		t.Fatal("direct-default recovery changed the exact original role config")
	}
}

func TestFreshPreparedNonDirectDisconnectAllStopCanBeReplaced(t *testing.T) {
	manager, update, _, _ := prepareOfflineRoleUpdateRecovery(t)
	store := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}
	previous := PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default",
		Roles: map[string]bool{"lab": true},
	}
	target := clonePersistedDesiredState(previous)
	target.Roles["lab"] = false
	if err := store.Save(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteProfileDefaults(manager.configDir, config.ProfileDefaults{
		Profiles: map[string]string{"default": "lab"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteBypassMode(manager.bypassPath(), "lab"); err != nil {
		t.Fatal(err)
	}
	manager.SetDesiredStateStore(store)
	manager.mu.Lock()
	manager.activeProfile = "default"
	manager.profileDefaults = map[string]string{"default": "lab"}
	manager.bypassMode = "lab"
	manager.bypassModeLoaded = true
	manager.configuredBypassOwner = "lab"
	manager.managedActivationID = update.ActivationID
	manager.modeGeneration = update.ModeGeneration
	manager.mu.Unlock()

	journalID, err := NewProfileSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	requestID, err := NewProfileSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	journal := ProfileSwitchJournal{
		Operation: ProfileSwitchOperation, Intent: ProfileSwitchIntentDisconnectAll,
		Schema: ProfileSwitchJournalSchema, Phase: ProfileSwitchPrepared, ID: journalID,
		FromProfile: "default", ToProfile: "default", FromDefault: "lab", ToDefault: config.BypassDirect,
		ConfiguredDefault: "lab", PreviousDesired: previous, TargetDesired: target,
		StopRequest: &ProfileSwitchStopRequest{
			ID: requestID, SwitchID: journalID, ActivationID: update.ActivationID,
			ModeGeneration: update.ModeGeneration, Intent: "all_off",
			InterruptedRoleUpdate: &InterruptedRoleUpdate{
				ID: update.ID, Role: update.Role, Token: update.Token,
				ActivationID: update.ActivationID, ModeGeneration: update.ModeGeneration,
			},
		},
	}
	if err := WriteProfileSwitchJournal(manager.stateDir, journal); err != nil {
		t.Fatalf("write the pre-cancellation DisconnectAll reservation: %v", err)
	}
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("restore the exact original config under the prepared stop: %v", err)
	}
	if err := manager.LoadPendingStopRequest(); err != nil {
		t.Fatalf("restore the exact pending StopRequest: %v", err)
	}
	if err := manager.validateFreshPreparedStopRequestForReplacement(context.Background(), journal); err != nil {
		t.Fatalf("accept the untouched non-direct prepared reservation: %v", err)
	}

	for _, mutate := range []struct {
		name string
		edit func(*ProfileSwitchJournal)
	}{
		{name: "phase advanced", edit: func(candidate *ProfileSwitchJournal) {
			candidate.Phase = ProfileSwitchBypassInProgress
		}},
		{name: "roles already released", edit: func(candidate *ProfileSwitchJournal) {
			candidate.RolesReleased = true
		}},
		{name: "bypass proof already started", edit: func(candidate *ProfileSwitchJournal) {
			candidate.BypassHandover = &BypassHandoverJournal{}
		}},
		{name: "configured owner changed", edit: func(candidate *ProfileSwitchJournal) {
			candidate.ConfiguredDefault = config.BypassDirect
		}},
	} {
		t.Run(mutate.name, func(t *testing.T) {
			candidate := journal
			mutate.edit(&candidate)
			if err := manager.validateFreshPreparedStopRequestForReplacement(context.Background(), candidate); err == nil {
				t.Fatal("replacement accepted a reservation that was no longer fresh")
			}
		})
	}
}

func TestQueueInterruptedRoleUpdateDisconnectAllRefusesAmbiguousPolicyAndBadUndo(t *testing.T) {
	t.Run("non-direct saved default", func(t *testing.T) {
		manager, _, _, _ := prepareOfflineRoleUpdateRecovery(t)
		if err := config.WriteProfileDefaults(manager.configDir, config.ProfileDefaults{
			Profiles: map[string]string{"default": "lab"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := QueueInterruptedRoleUpdateDisconnectAll(
			manager.stateDir, manager.configDir, manager.secretsDir, manager.bypassPath(),
		); err == nil {
			t.Fatal("offline recovery accepted a non-direct saved route owner")
		}
		if _, exists, err := ReadProfileSwitchJournal(manager.stateDir); err != nil || exists {
			t.Fatalf("ambiguous policy must leave no stop journal: exists=%v err=%v", exists, err)
		}
	})

	t.Run("corrupt undo image", func(t *testing.T) {
		manager, update, _, _ := prepareOfflineRoleUpdateRecovery(t)
		configUndo, _ := roleConfigUndoPaths(manager.stateDir, update.ID)
		if err := os.WriteFile(configUndo, []byte("not the original image"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := QueueInterruptedRoleUpdateDisconnectAll(
			manager.stateDir, manager.configDir, manager.secretsDir, manager.bypassPath(),
		); err == nil {
			t.Fatal("offline recovery accepted a corrupt config undo image")
		}
		if _, exists, err := ReadProfileSwitchJournal(manager.stateDir); err != nil || exists {
			t.Fatalf("corrupt undo must leave no stop journal: exists=%v err=%v", exists, err)
		}
	})
}

func TestInterruptedRoleUpdateBecomesStoppedOnlyAfterAllOffProof(t *testing.T) {
	manager, update, oldConfig, _ := prepareOfflineRoleUpdateRecovery(t)
	attachRoleUpdateStopRequest(t, manager.stateDir, update)
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("restore the original config before all-off: %v", err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}
	manager.SetDesiredStateStore(store)
	desired := PersistedDesiredState{Schema: DesiredStateSchema, ActiveProfile: "default", Roles: map[string]bool{"lab": false}}
	if err := store.Save(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	journal, exists, err := ReadProfileSwitchJournal(manager.stateDir)
	if err != nil || !exists {
		t.Fatalf("read linked stop journal: exists=%v err=%v", exists, err)
	}
	journal.Phase = ProfileSwitchDesiredCommitted
	journal.RolesReleased = true
	journal.TargetDesired = desired
	if err := WriteProfileSwitchJournal(manager.stateDir, journal); err != nil {
		t.Fatal(err)
	}
	if err := manager.proveInterruptedRoleUpdateStopped(context.Background(), journal); err != nil {
		t.Fatalf("record the all-off proof: %v", err)
	}
	stopped, exists, err := readRoleConfigUpdateJournal(manager.stateDir)
	if err != nil || !exists || stopped.Phase != roleConfigUpdateRollbackStopped {
		t.Fatalf("all-off proof phase = %+v exists=%v err=%v", stopped, exists, err)
	}
	if string(readRecoveryTestFile(t, update.ConfigPath)) != string(oldConfig) {
		t.Fatal("all-off proof changed the original role config")
	}
	configUndo, _ := roleConfigUndoPaths(manager.stateDir, update.ID)
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("restart with the linked stopped marker: %v", err)
	}
	if _, exists, err := readRoleConfigUpdateJournal(manager.stateDir); err != nil || !exists {
		t.Fatalf("the linked proof must survive until the profile journal is consumed: exists=%v err=%v", exists, err)
	}
	if err := RemoveProfileSwitchJournal(manager.stateDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(configUndo); err != nil {
		t.Fatalf("simulate a crash after profile journal removal and undo cleanup: %v", err)
	}
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("restart after profile journal removal and undo cleanup: %v", err)
	}
	if _, exists, err := readRoleConfigUpdateJournal(manager.stateDir); err != nil || exists {
		t.Fatalf("the terminal stopped marker should now clean up: exists=%v err=%v", exists, err)
	}
}

func TestInterruptedRoleUpdateStoppedMarkerRejectsChangedConfig(t *testing.T) {
	manager, update, _, candidate := prepareOfflineRoleUpdateRecovery(t)
	attachRoleUpdateStopRequest(t, manager.stateDir, update)
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatal(err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}
	manager.SetDesiredStateStore(store)
	desired := PersistedDesiredState{Schema: DesiredStateSchema, ActiveProfile: "default", Roles: map[string]bool{"lab": false}}
	if err := store.Save(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	journal, exists, err := ReadProfileSwitchJournal(manager.stateDir)
	if err != nil || !exists {
		t.Fatalf("read linked stop journal: exists=%v err=%v", exists, err)
	}
	journal.Phase = ProfileSwitchDesiredCommitted
	journal.RolesReleased = true
	journal.TargetDesired = desired
	if err := WriteProfileSwitchJournal(manager.stateDir, journal); err != nil {
		t.Fatal(err)
	}
	if err := manager.proveInterruptedRoleUpdateStopped(context.Background(), journal); err != nil {
		t.Fatalf("record the valid all-off proof before changing the config: %v", err)
	}
	if err := os.WriteFile(update.ConfigPath, candidate, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverRoleConfigUpdateJournal(manager.stateDir, manager.configDir, manager.secretsDir); err == nil {
		t.Fatal("a stopped proof accepted a changed config image")
	}
	if _, exists, err := readRoleConfigUpdateJournal(manager.stateDir); err != nil || !exists {
		t.Fatalf("the invalid terminal witness must remain for diagnosis: exists=%v err=%v", exists, err)
	}
}
