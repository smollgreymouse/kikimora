package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

const roleConfigUpdateJournalSchema = 1

const (
	roleConfigUpdatePrepared         = "prepared"
	roleConfigUpdateCandidateWritten = "candidate_written"
	roleConfigUpdateCommitted        = "committed"
	roleConfigUpdateRollbackProven   = "rollback_proven"
	roleConfigUpdateRollbackUnknown  = "rollback_unproven"
	roleConfigUpdateRollbackStopped  = "rollback_stopped"
)

// RoleConfigUpdateJournal records the exact connected-role configuration
// transaction. Configuration and secret bytes stay in separate 0600 undo
// images under a 0700 directory; this record contains only paths, hashes and
// transaction identity.
type RoleConfigUpdateJournal struct {
	Schema          int    `json:"schema"`
	ID              string `json:"id"`
	Role            string `json:"role"`
	Token           uint64 `json:"token"`
	ActivationID    string `json:"activation_id,omitempty"`
	ModeGeneration  uint64 `json:"mode_generation,omitempty"`
	Phase           string `json:"phase"`
	ConfigPath      string `json:"config_path"`
	ConfigOldHash   string `json:"config_old_hash"`
	ConfigNewHash   string `json:"config_new_hash"`
	ConfigOldMode   uint32 `json:"config_old_mode"`
	SecretPath      string `json:"secret_path,omitempty"`
	SecretOldExists bool   `json:"secret_old_exists,omitempty"`
	SecretOldHash   string `json:"secret_old_hash,omitempty"`
	SecretNewHash   string `json:"secret_new_hash,omitempty"`
	SecretOldMode   uint32 `json:"secret_old_mode,omitempty"`
}

func roleConfigUpdateJournalPath(stateDir string) string {
	return filepath.Join(stateDir, "role-config-update.json")
}

func roleConfigUpdateUndoDir(stateDir string) string {
	return filepath.Join(stateDir, "role-config-update-undo")
}

func roleConfigUndoPaths(stateDir, id string) (string, string) {
	dir := roleConfigUpdateUndoDir(stateDir)
	return filepath.Join(dir, id+".config"), filepath.Join(dir, id+".secret")
}

func readRoleConfigUpdateJournal(stateDir string) (RoleConfigUpdateJournal, bool, error) {
	path := roleConfigUpdateJournalPath(stateDir)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return RoleConfigUpdateJournal{}, false, nil
	}
	if err != nil {
		return RoleConfigUpdateJournal{}, false, fmt.Errorf("read role configuration update journal: %w", err)
	}
	var journal RoleConfigUpdateJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		return RoleConfigUpdateJournal{}, false, fmt.Errorf("parse role configuration update journal: %w", err)
	}
	if err := validateRoleConfigUpdateJournal(journal); err != nil {
		return RoleConfigUpdateJournal{}, false, err
	}
	return journal, true, nil
}

func writeRoleConfigUpdateJournal(stateDir string, journal RoleConfigUpdateJournal) error {
	if stateDir == "" {
		return nil
	}
	journal.Schema = roleConfigUpdateJournalSchema
	if err := validateRoleConfigUpdateJournal(journal); err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("create core state directory for role update: %w", err)
	}
	if err := os.Chmod(stateDir, 0o700); err != nil {
		return fmt.Errorf("tighten core state directory for role update: %w", err)
	}
	return fsutil.WriteAtomicJSON(roleConfigUpdateJournalPath(stateDir), journal, 0o600)
}

func validateRoleConfigUpdateJournal(j RoleConfigUpdateJournal) error {
	if j.Schema != roleConfigUpdateJournalSchema {
		return fmt.Errorf("role configuration update journal schema %d is unsupported", j.Schema)
	}
	if !isProfileSwitchID(j.ID) || !config.ValidateInstanceName(j.Role) || j.Token == 0 {
		return fmt.Errorf("role configuration update journal has an invalid identity")
	}
	if (j.ActivationID == "") != (j.ModeGeneration == 0) {
		return fmt.Errorf("role configuration update journal has incomplete activation identity")
	}
	switch j.Phase {
	case roleConfigUpdatePrepared, roleConfigUpdateCandidateWritten, roleConfigUpdateCommitted,
		roleConfigUpdateRollbackProven, roleConfigUpdateRollbackUnknown, roleConfigUpdateRollbackStopped:
	default:
		return fmt.Errorf("role configuration update journal has unknown phase %q", j.Phase)
	}
	if !filepath.IsAbs(j.ConfigPath) || !validSHA256(j.ConfigOldHash) || !validSHA256(j.ConfigNewHash) {
		return fmt.Errorf("role configuration update journal has invalid config image metadata")
	}
	if j.ConfigOldMode == 0 || j.ConfigOldMode&^uint32(0o777) != 0 {
		return fmt.Errorf("role configuration update journal has invalid config mode")
	}
	if j.SecretPath != "" {
		if !filepath.IsAbs(j.SecretPath) || !validSHA256(j.SecretNewHash) {
			return fmt.Errorf("role configuration update journal has invalid secret image metadata")
		}
		if j.SecretOldExists {
			if !validSHA256(j.SecretOldHash) || j.SecretOldMode == 0 || j.SecretOldMode&^uint32(0o777) != 0 {
				return fmt.Errorf("role configuration update journal has invalid prior secret image metadata")
			}
		} else if j.SecretOldHash != "" || j.SecretOldMode != 0 {
			return fmt.Errorf("role configuration update journal has metadata for an absent prior secret")
		}
	} else if j.SecretOldExists || j.SecretOldHash != "" || j.SecretNewHash != "" || j.SecretOldMode != 0 {
		return fmt.Errorf("role configuration update journal has secret metadata without a secret path")
	}
	return nil
}

func validSHA256(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func hashImage(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (m *Manager) prepareRoleConfigUpdateJournal(role string, token uint64, oldImage policyFileSnapshot, candidate *config.Config, secretEdit *roleSecretEdit) (string, error) {
	m.mu.Lock()
	stateDir := m.stateDir
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	secretsDir := m.secretsDir
	configPath := ""
	if r, ok := m.roles[role]; ok {
		configPath = r.configPath
	}
	m.mu.Unlock()
	if stateDir == "" {
		return "", nil
	}
	if !oldImage.Existed || configPath == "" || candidate == nil {
		return "", fmt.Errorf("connected role update cannot prepare an exact config undo image")
	}
	if filepath.Clean(oldImage.Path) != filepath.Clean(configPath) {
		return "", fmt.Errorf("connected role update config snapshot does not match the role config path")
	}
	if secretEdit != nil {
		if secretsDir == "" {
			secretsDir = DefaultSecretsDirPath()
		}
		if !pathWithin(secretsDir, secretEdit.path) || (filepath.Base(secretEdit.path) != role+".password" &&
			filepath.Base(secretEdit.path) != role+".token") {
			return "", fmt.Errorf("connected role update secret path is outside its core-owned secret directory")
		}
		bindRoleSecretPath(candidate, secretEdit)
	}
	var candidateBytes bytes.Buffer
	if err := config.Encode(&candidateBytes, candidate); err != nil {
		return "", fmt.Errorf("encode replacement role config for its update journal: %w", err)
	}
	id, err := NewProfileSwitchID()
	if err != nil {
		return "", err
	}
	undoDir := roleConfigUpdateUndoDir(stateDir)
	if err := os.MkdirAll(undoDir, 0o700); err != nil {
		return "", fmt.Errorf("create private role update undo directory: %w", err)
	}
	if err := os.Chmod(undoDir, 0o700); err != nil {
		return "", fmt.Errorf("tighten private role update undo directory: %w", err)
	}
	configUndo, secretUndo := roleConfigUndoPaths(stateDir, id)
	if err := fsutil.WriteAtomicFile(configUndo, oldImage.Data, 0o600); err != nil {
		return "", fmt.Errorf("write private role config undo image: %w", err)
	}
	journal := RoleConfigUpdateJournal{
		Schema: roleConfigUpdateJournalSchema, ID: id, Role: role, Token: token,
		ActivationID: activationID, ModeGeneration: modeGeneration,
		Phase: roleConfigUpdatePrepared, ConfigPath: configPath,
		ConfigOldHash: hashImage(oldImage.Data), ConfigNewHash: hashImage(candidateBytes.Bytes()),
		ConfigOldMode: uint32(oldImage.Mode.Perm()),
	}
	if secretEdit != nil {
		journal.SecretPath = secretEdit.path
		journal.SecretNewHash = hashImage([]byte(secretEdit.value))
		journal.SecretOldExists = secretEdit.existed
		if secretEdit.existed {
			if err := fsutil.WriteAtomicFile(secretUndo, secretEdit.old, 0o600); err != nil {
				_ = fsutil.RemoveDurable(configUndo)
				return "", fmt.Errorf("write private role secret undo image: %w", err)
			}
			journal.SecretOldHash = hashImage(secretEdit.old)
			journal.SecretOldMode = secretEdit.mode
		}
	}
	if err := writeRoleConfigUpdateJournal(stateDir, journal); err != nil {
		_ = fsutil.RemoveDurable(configUndo)
		_ = fsutil.RemoveDurable(secretUndo)
		return "", err
	}
	return id, nil
}

func markRoleConfigUpdatePhase(stateDir, id, phase string) error {
	if stateDir == "" || id == "" {
		return nil
	}
	journal, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists || journal.ID != id {
		return fmt.Errorf("role configuration update journal %s is missing or has been replaced", id)
	}
	journal.Phase = phase
	return writeRoleConfigUpdateJournal(stateDir, journal)
}

func roleConfigUpdateStopReference(stateDir, updateID string) (*InterruptedRoleUpdate, bool, error) {
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || journal.StopRequest == nil || journal.StopRequest.InterruptedRoleUpdate == nil {
		return nil, false, err
	}
	ref := *journal.StopRequest.InterruptedRoleUpdate
	if ref.ID != updateID {
		return nil, false, nil
	}
	return &ref, true, nil
}

func removeRoleConfigUpdateJournal(stateDir, id string) error {
	journal, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if journal.ID != id {
		return fmt.Errorf("role configuration update journal %s was replaced before cleanup", id)
	}
	configUndo, secretUndo := roleConfigUndoPaths(stateDir, id)
	if err := fsutil.RemoveDurable(configUndo); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove role config undo image: %w", err)
	}
	if err := fsutil.RemoveDurable(secretUndo); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove role secret undo image: %w", err)
	}
	if err := fsutil.RemoveDurable(roleConfigUpdateJournalPath(stateDir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove role configuration update journal: %w", err)
	}
	return nil
}

func (m *Manager) cleanupRoleConfigUpdateJournalIfUnreferenced(id string) error {
	m.roleConfigUpdateJournalMu.Lock()
	defer m.roleConfigUpdateJournalMu.Unlock()
	stateDir := m.stateDir
	if stateDir == "" || id == "" {
		return nil
	}
	journal, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil || !exists {
		return err
	}
	if journal.ID != id {
		return fmt.Errorf("role configuration update journal %s was replaced before cleanup", id)
	}
	if journal.Phase != roleConfigUpdateCommitted && journal.Phase != roleConfigUpdateRollbackProven &&
		journal.Phase != roleConfigUpdateRollbackStopped {
		return fmt.Errorf("role configuration update journal %s has no proven terminal phase", id)
	}
	_, referenced, err := roleConfigUpdateStopReference(stateDir, id)
	if err != nil || referenced {
		return err
	}
	return removeRoleConfigUpdateJournal(stateDir, id)
}

func (m *Manager) cleanupRoleConfigUpdateJournalIfProven(id string) error {
	m.roleConfigUpdateJournalMu.Lock()
	defer m.roleConfigUpdateJournalMu.Unlock()
	stateDir := m.stateDir
	if stateDir == "" || id == "" {
		return nil
	}
	journal, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil || !exists {
		return err
	}
	if journal.ID != id {
		return fmt.Errorf("interrupted role update %s was replaced before stop cleanup", id)
	}
	if journal.Phase == roleConfigUpdateRollbackUnknown {
		return nil
	}
	if journal.Phase != roleConfigUpdateCommitted && journal.Phase != roleConfigUpdateRollbackProven &&
		journal.Phase != roleConfigUpdateRollbackStopped {
		return fmt.Errorf("interrupted role update %s has no proven terminal phase", id)
	}
	return removeRoleConfigUpdateJournal(stateDir, id)
}

// RecoverRoleConfigUpdateJournal resolves the file side of a connected-role
// update before role configs are loaded. An interrupted update referenced by a
// DisconnectAll stop stays durable until the all-off cleanup completes.
func RecoverRoleConfigUpdateJournal(stateDir, configDir, secretsDir string) error {
	if stateDir == "" {
		return nil
	}
	update, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil || !exists {
		return err
	}
	stopRef, referenced, err := roleConfigUpdateStopReference(stateDir, update.ID)
	if err != nil {
		return err
	}
	profileJournal, profileJournalExists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return err
	}
	if profileJournalExists && profileJournal.StopRequest != nil && profileJournal.StopRequest.InterruptedRoleUpdate != nil {
		if profileJournal.StopRequest.InterruptedRoleUpdate.ID != update.ID {
			return fmt.Errorf("DisconnectAll stop request references role update %s but the durable update is %s", profileJournal.StopRequest.InterruptedRoleUpdate.ID, update.ID)
		}
		if stopRef == nil || !interruptedRoleUpdateMatches(*stopRef, update) {
			return fmt.Errorf("DisconnectAll stop request identity does not match role update %s", update.ID)
		}
	}
	if !pathWithin(configDir, update.ConfigPath) {
		return fmt.Errorf("role update %s config path is outside the configured role directory", update.ID)
	}
	if update.SecretPath != "" {
		if secretsDir == "" {
			secretsDir = DefaultSecretsDirPath()
		}
		if !pathWithin(secretsDir, update.SecretPath) || filepath.Base(update.SecretPath) != update.Role+".password" &&
			filepath.Base(update.SecretPath) != update.Role+".token" {
			return fmt.Errorf("role update %s secret path is outside its core-owned secret directory", update.ID)
		}
	}
	if update.Phase == roleConfigUpdateRollbackStopped {
		if profileJournalExists && (!referenced || profileJournal.Operation != ProfileSwitchOperation ||
			profileJournal.Intent != ProfileSwitchIntentDisconnectAll || profileJournal.StopRequest == nil ||
			profileJournal.StopRequest.Intent != "all_off" || !profileJournal.RolesReleased ||
			!desiredStateAllOff(profileJournal.TargetDesired)) {
			return fmt.Errorf("stopped role update %s has no matching completed all-off journal", update.ID)
		}
		currentConfig, exists, readErr := readOptionalImage(update.ConfigPath)
		if readErr != nil {
			return readErr
		}
		if !exists || hashImage(currentConfig) != update.ConfigOldHash {
			return fmt.Errorf("stopped role update %s does not match its original config", update.ID)
		}
		configInfo, statErr := os.Stat(update.ConfigPath)
		if statErr != nil || uint32(configInfo.Mode().Perm()) != update.ConfigOldMode {
			return fmt.Errorf("stopped role update %s config mode differs from its original image", update.ID)
		}
		parsed, parseErr := config.Load(update.ConfigPath)
		if parseErr != nil || parsed.Name != update.Role {
			return fmt.Errorf("stopped role update %s has an invalid original config identity", update.ID)
		}
		if update.SecretPath != "" {
			currentSecret, secretExists, secretErr := readOptionalImage(update.SecretPath)
			if secretErr != nil {
				return secretErr
			}
			secretHash := ""
			if secretExists {
				secretHash = hashImage(currentSecret)
			}
			if secretExists != update.SecretOldExists || (secretExists && secretHash != update.SecretOldHash) {
				return fmt.Errorf("stopped role update %s does not match its original secret", update.ID)
			}
			if secretExists {
				secretInfo, statErr := os.Stat(update.SecretPath)
				if statErr != nil || uint32(secretInfo.Mode().Perm()) != update.SecretOldMode {
					return fmt.Errorf("stopped role update %s secret mode differs from its original image", update.ID)
				}
			}
		}
		durable, readErr := (FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}).Load(context.Background())
		if readErr != nil || !desiredStateAllOff(durable) {
			return fmt.Errorf("stopped role update %s has no durable all-off desired state", update.ID)
		}
		if referenced && !persistedDesiredStatesEqual(durable, profileJournal.TargetDesired) {
			return fmt.Errorf("stopped role update %s desired state differs from its all-off journal", update.ID)
		}
		if !referenced && profileJournalExists {
			return fmt.Errorf("stopped role update %s is not linked to the surviving profile journal", update.ID)
		}
		if referenced {
			return nil
		}
		return removeRoleConfigUpdateJournal(stateDir, update.ID)
	}
	configUndo, secretUndo := roleConfigUndoPaths(stateDir, update.ID)
	oldConfig, err := os.ReadFile(configUndo)
	if err != nil {
		return fmt.Errorf("read role update %s config undo image: %w", update.ID, err)
	}
	if hashImage(oldConfig) != update.ConfigOldHash {
		return fmt.Errorf("role update %s config undo image hash does not match its journal", update.ID)
	}
	currentConfig, configExists, err := readOptionalImage(update.ConfigPath)
	if err != nil {
		return err
	}
	currentConfigHash := ""
	if configExists {
		currentConfigHash = hashImage(currentConfig)
	}
	if !configExists || (currentConfigHash != update.ConfigOldHash && currentConfigHash != update.ConfigNewHash) {
		return fmt.Errorf("role update %s config matches neither its old nor replacement image", update.ID)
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
		oldMatches := secretExists == update.SecretOldExists && (!secretExists || secretHash == update.SecretOldHash)
		newMatches := secretExists && secretHash == update.SecretNewHash
		if !oldMatches && !newMatches {
			return fmt.Errorf("role update %s secret matches neither its old nor replacement image", update.ID)
		}
		if update.SecretOldExists {
			oldSecret, readErr := os.ReadFile(secretUndo)
			if readErr != nil {
				return fmt.Errorf("read role update %s secret undo image: %w", update.ID, readErr)
			}
			if hashImage(oldSecret) != update.SecretOldHash {
				return fmt.Errorf("role update %s secret undo image hash does not match its journal", update.ID)
			}
		}
	}

	if update.Phase == roleConfigUpdateRollbackUnknown {
		if !referenced {
			return fmt.Errorf("role configuration update %s has an unproved rollback", update.ID)
		}
	}
	if update.Phase == roleConfigUpdateCommitted {
		if currentConfigHash != update.ConfigNewHash {
			return fmt.Errorf("committed role update %s does not match its replacement config", update.ID)
		}
		if update.SecretPath != "" {
			currentSecret, secretExists, readErr := readOptionalImage(update.SecretPath)
			if readErr != nil || !secretExists || hashImage(currentSecret) != update.SecretNewHash {
				return fmt.Errorf("committed role update %s does not match its replacement secret", update.ID)
			}
		}
		if referenced {
			return nil
		}
		return removeRoleConfigUpdateJournal(stateDir, update.ID)
	}
	if update.Phase == roleConfigUpdateRollbackProven {
		if currentConfigHash != update.ConfigOldHash {
			return fmt.Errorf("proven role update rollback %s does not match its original config", update.ID)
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
				return fmt.Errorf("proven role update rollback %s does not match its original secret", update.ID)
			}
		}
		if referenced {
			return nil
		}
		return removeRoleConfigUpdateJournal(stateDir, update.ID)
	}

	if err := restorePolicyFile(policyFileSnapshot{
		Path: update.ConfigPath, Existed: true, Data: oldConfig, Mode: os.FileMode(update.ConfigOldMode),
	}); err != nil {
		return fmt.Errorf("restore interrupted role update %s config: %w", update.ID, err)
	}
	if update.SecretPath != "" {
		if update.SecretOldExists {
			oldSecret, readErr := os.ReadFile(secretUndo)
			if readErr != nil {
				return fmt.Errorf("read role update %s secret undo image: %w", update.ID, readErr)
			}
			if err := fsutil.WriteAtomicFile(update.SecretPath, oldSecret, os.FileMode(update.SecretOldMode)); err != nil {
				return fmt.Errorf("restore interrupted role update %s secret: %w", update.ID, err)
			}
		} else if err := fsutil.RemoveDurable(update.SecretPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove replacement secret for interrupted role update %s: %w", update.ID, err)
		}
	}
	if referenced {
		update.Phase = roleConfigUpdateRollbackUnknown
		return writeRoleConfigUpdateJournal(stateDir, update)
	}
	return removeRoleConfigUpdateJournal(stateDir, update.ID)
}

func (m *Manager) prepareRoleUpdateForStop(update RoleConfigUpdateJournal) error {
	currentConfig, exists, err := readOptionalImage(update.ConfigPath)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("role %q config file is missing", update.Role)
	}
	configHash := hashImage(currentConfig)
	if configHash != update.ConfigOldHash && configHash != update.ConfigNewHash {
		return fmt.Errorf("role %q config matches neither proven update image", update.Role)
	}
	if update.SecretPath != "" {
		secret, present, readErr := readOptionalImage(update.SecretPath)
		if readErr != nil {
			return readErr
		}
		secretHash := ""
		if present {
			secretHash = hashImage(secret)
		}
		oldMatches := present == update.SecretOldExists && (!present || secretHash == update.SecretOldHash)
		newMatches := present && secretHash == update.SecretNewHash
		if !oldMatches && !newMatches {
			return fmt.Errorf("role %q secret matches neither proven update image", update.Role)
		}
	}
	cfg, err := config.Load(update.ConfigPath)
	if err != nil {
		return fmt.Errorf("load exact role config selected for teardown: %w", err)
	}
	if cfg.Name != update.Role {
		return fmt.Errorf("role update config identity %q does not match %q", cfg.Name, update.Role)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.roles[update.Role]
	if !ok {
		return fmt.Errorf("interrupted role update names unknown role %q", update.Role)
	}
	r.cfg = cfg
	m.bumpLocked()
	return nil
}

func readOptionalImage(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	return data, true, nil
}

func pathWithin(root, path string) bool {
	if root == "" || !filepath.IsAbs(root) || !filepath.IsAbs(path) {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
