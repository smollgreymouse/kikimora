package control

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

func prepareInterruptedRoleUpdateFixture(t *testing.T, phase string) (*Manager, string, []byte, []byte, RoleConfigUpdateJournal) {
	t.Helper()
	manager, oldConfig := editableManager(t, "awg")
	stateDir := filepath.Join(t.TempDir(), "state")
	manager.stateDir = stateDir
	configPath := filepath.Join(manager.configDir, "lab.toml")
	oldImage, err := snapshotPolicyFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	candidate, fieldErrors, err := applyRolePatch(oldConfig, RolePatch{Role: "lab", MTU: patchInt(1400)})
	if err != nil {
		t.Fatalf("apply fixture patch (fields=%+v): %v", fieldErrors, err)
	}
	updateID, err := manager.prepareRoleConfigUpdateJournal("lab", 17, oldImage, candidate, nil)
	if err != nil {
		t.Fatalf("prepare durable role update: %v", err)
	}
	if err := config.ReplaceTunnelConfig(configPath, candidate); err != nil {
		t.Fatal(err)
	}
	if err := markRoleConfigUpdatePhase(stateDir, updateID, phase); err != nil {
		t.Fatal(err)
	}
	update, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil || !exists {
		t.Fatalf("read prepared update journal: exists=%v err=%v", exists, err)
	}
	current, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	return manager, stateDir, oldImage.Data, current, update
}

func attachRoleUpdateStopRequest(t *testing.T, stateDir string, update RoleConfigUpdateJournal) {
	t.Helper()
	journal := newProfileSwitchTestJournal(t, ProfileSwitchPrepared)
	journal.Intent = ProfileSwitchIntentDisconnectAll
	journal.FromProfile, journal.ToProfile = "default", "default"
	journal.FromDefault, journal.ToDefault = config.BypassDirect, config.BypassDirect
	journal.ConfiguredDefault = config.BypassDirect
	journal.PreviousDesired = profileSwitchTestDesired("default", map[string]bool{"lab": true})
	journal.TargetDesired = profileSwitchTestDesired("default", map[string]bool{"lab": false})
	requestID, err := NewProfileSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	journal.StopRequest = &ProfileSwitchStopRequest{
		ID: requestID, SwitchID: journal.ID, ActivationID: update.ActivationID,
		ModeGeneration: update.ModeGeneration, Intent: "all_off",
		InterruptedRoleUpdate: &InterruptedRoleUpdate{
			ID: update.ID, Role: update.Role, Token: update.Token,
			ActivationID: update.ActivationID, ModeGeneration: update.ModeGeneration,
		},
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write linked DisconnectAll stop request: %v", err)
	}
}

func TestRecoverRoleConfigUpdateJournalRestoresCandidateBeforePendingStop(t *testing.T) {
	manager, stateDir, oldConfig, candidateConfig, update := prepareInterruptedRoleUpdateFixture(t, roleConfigUpdateCandidateWritten)
	attachRoleUpdateStopRequest(t, stateDir, update)

	if bytes.Equal(oldConfig, candidateConfig) {
		t.Fatal("fixture did not produce a replacement config")
	}
	if err := RecoverRoleConfigUpdateJournal(stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("recover interrupted role update: %v", err)
	}
	got, err := os.ReadFile(update.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, oldConfig) {
		t.Fatal("startup did not restore the exact original config before loading roles")
	}
	recovered, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil || !exists {
		t.Fatalf("recovery removed the stop-linked undo witness: exists=%v err=%v", exists, err)
	}
	if recovered.ID != update.ID || recovered.Phase != roleConfigUpdateRollbackUnknown {
		t.Fatalf("recovered update journal = %+v, want linked unproved rollback", recovered)
	}
	if err := manager.prepareRoleUpdateForStop(recovered); err != nil {
		t.Fatalf("load the exact config selected for teardown: %v", err)
	}
	manager.SetDesiredStateStore(FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")})
	desired := profileSwitchTestDesired("default", map[string]bool{"lab": true})
	if err := manager.desiredStore.Save(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	if err := manager.LoadPendingStopRequest(); err != nil {
		t.Fatalf("restore the acknowledged stop before startup: %v", err)
	}
	startup := manager.DesiredForStartup(desired)
	if startup.Roles["lab"] {
		t.Fatal("startup allowed the interrupted role to launch before DisconnectAll recovery")
	}
}

func TestRecoverRoleConfigUpdateJournalKeepsCommittedLinkedUpdate(t *testing.T) {
	manager, stateDir, _, candidateConfig, update := prepareInterruptedRoleUpdateFixture(t, roleConfigUpdateCommitted)
	attachRoleUpdateStopRequest(t, stateDir, update)

	if err := RecoverRoleConfigUpdateJournal(stateDir, manager.configDir, manager.secretsDir); err != nil {
		t.Fatalf("recover committed role update: %v", err)
	}
	got, err := os.ReadFile(update.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, candidateConfig) {
		t.Fatal("startup rolled back a durably committed role update")
	}
	recovered, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil || !exists || recovered.ID != update.ID || recovered.Phase != roleConfigUpdateCommitted {
		t.Fatalf("committed stop-linked update journal = %+v, exists=%v err=%v", recovered, exists, err)
	}
}

func TestReserveDisconnectAllLinksActiveRoleUpdateBeforeRevokingIt(t *testing.T) {
	manager, _ := editableManager(t, "awg")
	manager.stateDir = filepath.Join(t.TempDir(), "state")
	manager.managedActivationID = "activation-test"
	manager.modeGeneration = 9
	configPath := filepath.Join(manager.configDir, "lab.toml")
	oldImage, err := snapshotPolicyFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	candidate, _, err := applyRolePatch(loaded, RolePatch{Role: "lab", MTU: patchInt(1400)})
	if err != nil {
		t.Fatal(err)
	}
	updateID, err := manager.prepareRoleConfigUpdateJournal("lab", 17, oldImage, candidate, nil)
	if err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	manager.roleConfigUpdateSeq = 17
	manager.roleConfigUpdate = roleConfigUpdateState{
		Active: true, Role: "lab", Token: 17, JournalID: updateID,
		Cancel: func() {},
	}
	manager.mu.Unlock()

	manager.policyMu.Lock()
	reservation, err := manager.reserveDisconnectAllStop()
	manager.policyMu.Unlock()
	if err != nil {
		t.Fatalf("reserve DisconnectAll: %v", err)
	}
	if reservation.request == nil || reservation.request.InterruptedRoleUpdate == nil {
		t.Fatalf("stop request does not preserve the interrupted update identity: %+v", reservation.request)
	}
	ref := reservation.request.InterruptedRoleUpdate
	if ref.ID != updateID || ref.Role != "lab" || ref.Token != 17 ||
		ref.ActivationID != "activation-test" || ref.ModeGeneration != 9 {
		t.Fatalf("interrupted update reference = %+v", ref)
	}
	if reservation.request.ID == updateID || reservation.request.ID == reservation.request.SwitchID || reservation.request.SwitchID == updateID {
		t.Fatalf("update, stop-request and switch identities are not distinct: %+v", reservation.request)
	}
	manager.mu.Lock()
	revoked := manager.roleConfigUpdate.Revoked
	manager.mu.Unlock()
	if !revoked {
		t.Fatal("the role update was not revoked after the stop request became durable")
	}
	journal, exists, err := ReadProfileSwitchJournal(manager.stateDir)
	if err != nil || !exists || journal.StopRequest == nil || journal.StopRequest.InterruptedRoleUpdate == nil {
		t.Fatalf("durable stop request is missing its update link: exists=%v journal=%+v err=%v", exists, journal, err)
	}
}

func TestReserveDisconnectAllAttachesToExistingProfileJournal(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	journal := newProfileSwitchTestJournal(t, ProfileSwitchPrepared)
	if err := WriteProfileSwitchJournal(manager.stateDir, journal); err != nil {
		t.Fatal(err)
	}

	manager.policyMu.Lock()
	reservation, err := manager.reserveDisconnectAllStop()
	manager.policyMu.Unlock()
	if err != nil {
		t.Fatalf("reserve DisconnectAll against the existing transaction: %v", err)
	}
	if reservation.request == nil || reservation.request.SwitchID != journal.ID {
		t.Fatalf("stop request did not retain the existing switch identity: %+v", reservation.request)
	}
	current, exists, err := ReadProfileSwitchJournal(manager.stateDir)
	if err != nil || !exists {
		t.Fatalf("read retained profile transaction: exists=%v err=%v", exists, err)
	}
	if current.ID != journal.ID || current.StopRequest == nil || current.StopRequest.ID != reservation.request.ID {
		t.Fatalf("DisconnectAll replaced or failed to fence the existing journal: %+v", current)
	}
}
