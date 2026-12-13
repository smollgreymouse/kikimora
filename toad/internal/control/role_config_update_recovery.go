package control

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// QueueInterruptedRoleUpdateDisconnectAll records an explicit offline
// all-off request for an unproved connected-role rollback. The caller must
// hold the core lifetime lock so a running manager cannot race this journal.
// The request does not delete or rewrite the role update journal; startup
// recovery restores the exact undo image, suppresses role starts, and runs the
// normal DisconnectAll proof before the update can reach rollback_stopped.
func QueueInterruptedRoleUpdateDisconnectAll(stateDir, configDir, secretsDir, bypassPath string) (string, error) {
	if stateDir == "" || configDir == "" {
		return "", fmt.Errorf("offline role-update recovery requires state and config directories")
	}
	if bypassPath == "" {
		bypassPath = config.DefaultBypassPath()
	}
	update, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil {
		return "", err
	}
	if !exists || update.Phase != roleConfigUpdateRollbackUnknown {
		return "", fmt.Errorf("there is no unproved connected-role rollback to recover")
	}
	if err := validateInterruptedRoleUpdateImages(stateDir, configDir, secretsDir, update); err != nil {
		return "", err
	}

	profileJournal, profileJournalExists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return "", err
	}
	if profileJournalExists {
		request := profileJournal.StopRequest
		ref := (*InterruptedRoleUpdate)(nil)
		if request != nil {
			ref = request.InterruptedRoleUpdate
		}
		if profileJournal.Operation == ProfileSwitchOperation &&
			profileJournal.Intent == ProfileSwitchIntentDisconnectAll && request != nil &&
			request.Intent == "all_off" && ref != nil && interruptedRoleUpdateMatches(*ref, update) {
			return request.ID, nil
		}
		return "", fmt.Errorf("profile-switch journal %s must be resolved before offline role-update recovery", profileJournal.ID)
	}

	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	previous, err := store.Load(context.Background())
	if err != nil {
		return "", fmt.Errorf("load desired state before offline DisconnectAll: %w", err)
	}
	if !config.ValidateInstanceName(previous.ActiveProfile) || len(previous.Roles) == 0 {
		return "", fmt.Errorf("desired state has no valid active profile or role inventory")
	}
	if _, exists := previous.Roles[update.Role]; !exists {
		return "", fmt.Errorf("interrupted role %q is absent from durable desired state", update.Role)
	}

	defaults, err := config.ReadProfileDefaults(configDir)
	if err != nil {
		return "", err
	}
	configuredDefault := defaults.Profiles[previous.ActiveProfile]
	if configuredDefault == "" {
		configuredDefault = config.BypassDirect
	}
	if configuredDefault != config.BypassDirect {
		return "", fmt.Errorf("offline recovery requires the active profile's saved default to be direct; found %q", configuredDefault)
	}
	currentDefault, err := config.ReadBypassModeStrict(bypassPath)
	if err != nil {
		return "", fmt.Errorf("read configured default before offline DisconnectAll: %w", err)
	}
	if currentDefault == "" {
		currentDefault = config.BypassDirect
	}
	if currentDefault != config.BypassDirect {
		return "", fmt.Errorf("offline recovery requires the configured default to be direct; found %q", currentDefault)
	}
	if update.ActivationID == "" || update.ModeGeneration == 0 {
		return "", fmt.Errorf("interrupted role update has no managed activation identity")
	}

	journalID, err := NewProfileSwitchID()
	if err != nil {
		return "", err
	}
	requestID, err := NewProfileSwitchID()
	if err != nil {
		return "", err
	}
	target := clonePersistedDesiredState(previous)
	for role := range target.Roles {
		target.Roles[role] = false
	}
	journal := ProfileSwitchJournal{
		Operation: ProfileSwitchOperation, Intent: ProfileSwitchIntentDisconnectAll,
		Schema: ProfileSwitchJournalSchema, Phase: ProfileSwitchPrepared, ID: journalID,
		FromProfile: previous.ActiveProfile, ToProfile: previous.ActiveProfile,
		FromDefault: config.BypassDirect, ToDefault: config.BypassDirect,
		ConfiguredDefault: config.BypassDirect,
		PreviousDesired:   clonePersistedDesiredState(previous), TargetDesired: target,
		StopRequest: &ProfileSwitchStopRequest{
			ID: requestID, SwitchID: journalID, ActivationID: update.ActivationID,
			ModeGeneration: update.ModeGeneration, Intent: "all_off",
			InterruptedRoleUpdate: &InterruptedRoleUpdate{
				ID: update.ID, Role: update.Role, Token: update.Token,
				ActivationID: update.ActivationID, ModeGeneration: update.ModeGeneration,
			},
		},
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		return "", fmt.Errorf("persist the explicit offline DisconnectAll request: %w", err)
	}
	return requestID, nil
}

func validateInterruptedRoleUpdateImages(stateDir, configDir, secretsDir string, update RoleConfigUpdateJournal) error {
	if !pathWithin(configDir, update.ConfigPath) {
		return fmt.Errorf("interrupted role config is outside the configured role directory")
	}
	configUndo, secretUndo := roleConfigUndoPaths(stateDir, update.ID)
	oldConfig, err := os.ReadFile(configUndo)
	if err != nil || hashImage(oldConfig) != update.ConfigOldHash {
		return fmt.Errorf("interrupted role config undo image is missing or does not match its journal")
	}
	currentConfig, exists, err := readOptionalImage(update.ConfigPath)
	if err != nil {
		return err
	}
	if !exists || (hashImage(currentConfig) != update.ConfigOldHash && hashImage(currentConfig) != update.ConfigNewHash) {
		return fmt.Errorf("interrupted role config matches neither its old nor replacement image")
	}
	configInfo, err := os.Stat(update.ConfigPath)
	if err != nil || uint32(configInfo.Mode().Perm()) != update.ConfigOldMode {
		return fmt.Errorf("interrupted role config mode differs from its journaled original mode")
	}
	parsed, err := config.Load(update.ConfigPath)
	if err != nil {
		return fmt.Errorf("load the exact interrupted role config: %w", err)
	}
	if parsed.Name != update.Role {
		return fmt.Errorf("interrupted role config identity %q does not match %q", parsed.Name, update.Role)
	}
	if update.SecretPath == "" {
		return nil
	}
	if secretsDir == "" {
		secretsDir = DefaultSecretsDirPath()
	}
	base := filepath.Base(update.SecretPath)
	if !pathWithin(secretsDir, update.SecretPath) || (base != update.Role+".password" && base != update.Role+".token") {
		return fmt.Errorf("interrupted role secret path is outside its core-owned secret directory")
	}
	if update.SecretOldExists {
		oldSecret, readErr := os.ReadFile(secretUndo)
		if readErr != nil || hashImage(oldSecret) != update.SecretOldHash {
			return fmt.Errorf("interrupted role secret undo image is missing or does not match its journal")
		}
	}
	currentSecret, secretExists, err := readOptionalImage(update.SecretPath)
	if err != nil {
		return err
	}
	secretHash := ""
	if secretExists {
		secretHash = hashImage(currentSecret)
	}
	oldMatches := secretExists == update.SecretOldExists && (!secretExists || secretHash == update.SecretOldHash)
	newMatches := secretExists && secretHash == update.SecretNewHash
	if !oldMatches && !newMatches {
		return fmt.Errorf("interrupted role secret matches neither its old nor replacement image")
	}
	return nil
}

func interruptedRoleUpdateMatches(ref InterruptedRoleUpdate, update RoleConfigUpdateJournal) bool {
	return ref.ID == update.ID && ref.Role == update.Role && ref.Token == update.Token &&
		ref.ActivationID == update.ActivationID && ref.ModeGeneration == update.ModeGeneration
}

// proveInterruptedRoleUpdateStopped advances rollback_unproven only after a
// durable all-off transaction has proved its target, exact old config/secret,
// stopped processes, and released route resources. The stop journal remains
// present until this terminal marker is durable, so every crash cut replays it.
func (m *Manager) proveInterruptedRoleUpdateStopped(ctx context.Context, journal ProfileSwitchJournal) error {
	request := journal.StopRequest
	if journal.Operation != ProfileSwitchOperation || journal.Intent != ProfileSwitchIntentDisconnectAll ||
		journal.Phase != ProfileSwitchDesiredCommitted && journal.Phase != ProfileSwitchCheckpointCleanupPending ||
		!journal.RolesReleased || request == nil || request.Intent != "all_off" || request.SwitchID != journal.ID ||
		request.InterruptedRoleUpdate == nil || !desiredStateAllOff(journal.TargetDesired) {
		return fmt.Errorf("interrupted role update has no completed durable all-off release proof")
	}
	ref := *request.InterruptedRoleUpdate
	m.mu.Lock()
	stateDir := m.stateDir
	store := m.desiredStore
	names := m.namesLocked()
	selectedRoutes := m.selectedRoutes
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	managedRoles := make([]string, 0, len(m.managedSelectedRoles))
	for role, managed := range m.managedSelectedRoles {
		if managed {
			managedRoles = append(managedRoles, role)
		}
	}
	m.mu.Unlock()
	if stateDir == "" || store == nil {
		return fmt.Errorf("interrupted role update proof has no durable state owners")
	}
	update, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists || !interruptedRoleUpdateMatches(ref, update) ||
		(update.Phase != roleConfigUpdateRollbackUnknown && update.Phase != roleConfigUpdateRollbackStopped) {
		return fmt.Errorf("all-off request does not own the current unproved role update")
	}
	if err := validateRoleUpdateOriginalImages(stateDir, update); err != nil {
		return err
	}
	durable, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("read desired state for interrupted role update proof: %w", err)
	}
	if !persistedDesiredStatesEqual(durable, journal.TargetDesired) || !desiredStateAllOff(durable) {
		return fmt.Errorf("interrupted role update all-off target is not the durable desired state")
	}
	if err := m.verifyRolesReleased(ctx, names); err != nil {
		return fmt.Errorf("fresh role-resource proof for interrupted role update: %w", err)
	}
	if len(managedRoles) > 0 {
		if selectedRoutes == nil {
			return fmt.Errorf("interrupted role update has no selected-route proof reader")
		}
		if err := selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, activationID, modeGeneration); err != nil {
			return fmt.Errorf("fresh all-off route proof for interrupted role update: %w", err)
		}
	}

	m.roleConfigUpdateJournalMu.Lock()
	defer m.roleConfigUpdateJournalMu.Unlock()
	current, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists || !interruptedRoleUpdateMatches(ref, current) {
		return fmt.Errorf("interrupted role update changed before its all-off proof was recorded")
	}
	if current.Phase == roleConfigUpdateRollbackStopped {
		return nil
	}
	if current.Phase != roleConfigUpdateRollbackUnknown {
		return fmt.Errorf("interrupted role update is no longer in rollback_unproven")
	}
	if err := validateRoleUpdateOriginalImages(stateDir, current); err != nil {
		return err
	}
	current.Phase = roleConfigUpdateRollbackStopped
	return writeRoleConfigUpdateJournal(stateDir, current)
}

func validateRoleUpdateOriginalImages(stateDir string, update RoleConfigUpdateJournal) error {
	configUndo, secretUndo := roleConfigUndoPaths(stateDir, update.ID)
	oldConfig, err := os.ReadFile(configUndo)
	if err != nil || hashImage(oldConfig) != update.ConfigOldHash {
		return fmt.Errorf("role update %s has no valid original config undo image", update.ID)
	}
	currentConfig, exists, err := readOptionalImage(update.ConfigPath)
	if err != nil {
		return err
	}
	if !exists || hashImage(currentConfig) != update.ConfigOldHash {
		return fmt.Errorf("role update %s config is not the exact original image", update.ID)
	}
	configInfo, err := os.Stat(update.ConfigPath)
	if err != nil || uint32(configInfo.Mode().Perm()) != update.ConfigOldMode {
		return fmt.Errorf("role update %s config mode is not the original mode", update.ID)
	}
	if update.SecretPath != "" {
		currentSecret, secretExists, readErr := readOptionalImage(update.SecretPath)
		if readErr != nil {
			return readErr
		}
		secretHash := ""
		if secretExists {
			secretHash = hashImage(currentSecret)
		}
		if secretExists != update.SecretOldExists || (secretExists && secretHash != update.SecretOldHash) {
			return fmt.Errorf("role update %s secret is not the exact original image", update.ID)
		}
		if secretExists {
			secretInfo, statErr := os.Stat(update.SecretPath)
			if statErr != nil || uint32(secretInfo.Mode().Perm()) != update.SecretOldMode {
				return fmt.Errorf("role update %s secret mode is not the original mode", update.ID)
			}
		}
		if update.SecretOldExists {
			oldSecret, readErr := os.ReadFile(secretUndo)
			if readErr != nil || hashImage(oldSecret) != update.SecretOldHash {
				return fmt.Errorf("role update %s has no valid original secret undo image", update.ID)
			}
		}
	}
	return nil
}
