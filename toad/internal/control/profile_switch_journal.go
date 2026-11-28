package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

// 09G-W4.4: the profile-switch journal makes one A->B profile change — the
// per-profile default preference, the target desired state and the protected
// effective default-owner handover — crash-atomic. It lives in the control
// package, not config, because it embeds PersistedDesiredState and the config
// package must never import control.
//
// The journal exists only while a switch is in flight. Recovery consumes it
// before NewManager loads any role/profile state, so a crash never leaves a
// half-switched composition that startup would accept as operator intent.

const ProfileSwitchJournalSchema = 1

// ProfileSwitchPhase is the durable phase marker. Every phase transition is a
// durable rewrite; the order is the contract that makes recovery deterministic.
type ProfileSwitchPhase string

const (
	// ProfileSwitchPrepared means the switch has staged its target intent but
	// performed no effective handover. Recovery restores PreviousDesired.
	ProfileSwitchPrepared ProfileSwitchPhase = "prepared"
	// ProfileSwitchBypassInProgress means the protected handover may be in
	// flight. Strict bypass.conf decides: the old owner rolls back, the new
	// owner rolls forward.
	ProfileSwitchBypassInProgress ProfileSwitchPhase = "bypass_in_progress"
	// ProfileSwitchBypassCommitted means the effective owner is the target.
	// Recovery always rolls forward.
	ProfileSwitchBypassCommitted ProfileSwitchPhase = "bypass_committed"
	// ProfileSwitchDesiredCommitted means the durable intent is the target.
	// Recovery always rolls forward and only cleans up.
	ProfileSwitchDesiredCommitted ProfileSwitchPhase = "desired_committed"
)

// ProfileSwitchJournal is the complete recovery record for one switch.
type ProfileSwitchJournal struct {
	Schema          int                   `json:"schema"`
	Phase           ProfileSwitchPhase    `json:"phase"`
	ID              string                `json:"id"`
	FromProfile     string                `json:"from_profile"`
	ToProfile       string                `json:"to_profile"`
	FromDefault     string                `json:"from_default"`
	ToDefault       string                `json:"to_default"`
	PreviousDesired PersistedDesiredState `json:"previous_desired"`
	TargetDesired   PersistedDesiredState `json:"target_desired"`
}

// ProfileSwitchJournalPath is the journal location under the hardened core
// state root. The payload carries no secret, but it does carry the operator's
// desired composition, so it is written 0600 like every other state file.
func ProfileSwitchJournalPath(stateDir string) string {
	return filepath.Join(stateDir, "profile-switch.json")
}

// NewProfileSwitchID returns a crypto-random 128-bit transition id as
// lowercase hex. The id never reaches the UI snapshot.
func NewProfileSwitchID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate the profile-switch id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// WriteProfileSwitchJournal durably writes the journal (mode 0600). It is
// called before any policy mutation of the switch.
func WriteProfileSwitchJournal(stateDir string, j ProfileSwitchJournal) error {
	if stateDir == "" {
		return errors.New("the profile-switch journal requires the core state directory")
	}
	j.Schema = ProfileSwitchJournalSchema
	if err := validateProfileSwitchJournal(j); err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("create the core state directory: %w", err)
	}
	return fsutil.WriteAtomicJSON(ProfileSwitchJournalPath(stateDir), j, 0o600)
}

// ReadProfileSwitchJournal loads the journal. A missing journal is
// (zero, false, nil).
func ReadProfileSwitchJournal(stateDir string) (ProfileSwitchJournal, bool, error) {
	data, err := os.ReadFile(ProfileSwitchJournalPath(stateDir))
	if errors.Is(err, fs.ErrNotExist) {
		return ProfileSwitchJournal{}, false, nil
	}
	if err != nil {
		return ProfileSwitchJournal{}, false, fmt.Errorf("read the profile-switch journal: %w", err)
	}
	var journal ProfileSwitchJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		return ProfileSwitchJournal{}, false, fmt.Errorf("parse the profile-switch journal: %w", err)
	}
	if err := validateProfileSwitchJournal(journal); err != nil {
		return ProfileSwitchJournal{}, false, err
	}
	return journal, true, nil
}

// MarkProfileSwitchPhase durably advances the phase of the journal identified
// by id. A stale id (a newer switch already replaced the journal) is a
// no-op, never an overwrite of another transition's record.
func MarkProfileSwitchPhase(stateDir, id string, phase ProfileSwitchPhase) error {
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("no profile-switch journal to advance to %q", phase)
	}
	if journal.ID != id {
		return nil
	}
	journal.Phase = phase
	return WriteProfileSwitchJournal(stateDir, journal)
}

// RemoveProfileSwitchJournal durably removes the journal after a proven
// commit or a proven rollback.
func RemoveProfileSwitchJournal(stateDir string) error {
	return fsutil.RemoveDurable(ProfileSwitchJournalPath(stateDir))
}

// validateProfileSwitchJournal enforces every invariant recovery relies on.
// A journal that does not satisfy them fails startup closed instead of being
// interpreted.
func validateProfileSwitchJournal(j ProfileSwitchJournal) error {
	if j.Schema != ProfileSwitchJournalSchema {
		return fmt.Errorf("profile-switch journal schema %d is not supported", j.Schema)
	}
	switch j.Phase {
	case ProfileSwitchPrepared, ProfileSwitchBypassInProgress,
		ProfileSwitchBypassCommitted, ProfileSwitchDesiredCommitted:
	default:
		return fmt.Errorf("profile-switch journal has the unknown phase %q", j.Phase)
	}
	if !isProfileSwitchID(j.ID) {
		return fmt.Errorf("profile-switch journal id %q is not 32 lowercase hex characters", j.ID)
	}
	if !config.ValidateInstanceName(j.FromProfile) {
		return fmt.Errorf("profile-switch journal has the invalid from-profile %q", j.FromProfile)
	}
	if !config.ValidateInstanceName(j.ToProfile) {
		return fmt.Errorf("profile-switch journal has the invalid to-profile %q", j.ToProfile)
	}
	if j.FromProfile == j.ToProfile {
		return fmt.Errorf("profile-switch journal names the same profile %q on both sides", j.FromProfile)
	}
	if err := config.ValidateProfileDefaultMode(j.FromDefault); err != nil {
		return fmt.Errorf("profile-switch journal from-default: %w", err)
	}
	if err := config.ValidateProfileDefaultMode(j.ToDefault); err != nil {
		return fmt.Errorf("profile-switch journal to-default: %w", err)
	}
	for label, desired := range map[string]PersistedDesiredState{
		"previous": j.PreviousDesired,
		"target":   j.TargetDesired,
	} {
		if desired.Schema != DesiredStateSchema {
			return fmt.Errorf("profile-switch journal %s desired state has schema %d", label, desired.Schema)
		}
		if len(desired.Roles) == 0 {
			return fmt.Errorf("profile-switch journal %s desired state has no roles", label)
		}
	}
	return nil
}

// isProfileSwitchID reports whether id is exactly 32 lowercase hex characters.
func isProfileSwitchID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// RecoverProfileSwitchJournal finishes or rolls back an interrupted profile
// switch from its durable journal. It runs after the core state lock is
// acquired and after profile-composition undo recovery, but BEFORE NewManager
// loads role/profile state, so the manager reads one coherent composition.
//
// The journal proves WHICH durable outcome must hold; the existing
// selected-route checkpoint startup recovery remains responsible for
// finishing the interrupted protected handover toward the strict bypass
// owner. This function never repairs routes.
func RecoverProfileSwitchJournal(
	ctx context.Context,
	stateDir string,
	configDir string,
	bypassPath string,
	desired DesiredStateStore,
) error {
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if configDir == "" {
		return errors.New("profile-switch recovery needs a configuration directory")
	}
	if err := validateProfileSwitchIdentity(journal, configDir); err != nil {
		return err
	}

	strictMode, strictErr := config.ReadBypassModeStrict(bypassPath)
	if strictErr != nil {
		return fmt.Errorf("read the strict bypass owner for profile-switch recovery: %w", strictErr)
	}
	if strictMode == "" {
		strictMode = config.BypassDirect
	}

	restorePrevious := func() error {
		if err := desired.Save(ctx, journal.PreviousDesired); err != nil {
			return fmt.Errorf("restore the previous desired state: %w", err)
		}
		return RemoveProfileSwitchJournal(stateDir)
	}
	commitTarget := func() error {
		if err := desired.Save(ctx, journal.TargetDesired); err != nil {
			return fmt.Errorf("write the target desired state: %w", err)
		}
		return RemoveProfileSwitchJournal(stateDir)
	}

	switch journal.Phase {
	case ProfileSwitchPrepared:
		// No effective handover was committed by contract. TargetDesired may
		// already be durable because the switch persists the target intent
		// before marking bypass_in_progress.
		return restorePrevious()
	case ProfileSwitchBypassInProgress:
		switch strictMode {
		case journal.FromDefault:
			return restorePrevious()
		case journal.ToDefault:
			return commitTarget()
		default:
			return fmt.Errorf(
				"profile-switch recovery: the strict default owner %q is neither the previous %q nor the target %q",
				strictMode, journal.FromDefault, journal.ToDefault)
		}
	case ProfileSwitchBypassCommitted, ProfileSwitchDesiredCommitted:
		if strictMode != journal.ToDefault {
			return fmt.Errorf(
				"profile-switch recovery: phase %q requires the strict default owner %q, found %q",
				journal.Phase, journal.ToDefault, strictMode)
		}
		return commitTarget()
	default:
		return fmt.Errorf("profile-switch recovery: unknown phase %q", journal.Phase)
	}
}

// validateProfileSwitchIdentity verifies the journal against the state that is
// actually on disk: both profiles must exist in the composition, and every
// non-direct default must name a loaded role that belongs to its profile.
// Manager does not exist yet, so the truth is read from the files.
func validateProfileSwitchIdentity(journal ProfileSwitchJournal, configDir string) error {
	declared, err := config.ReadDeclaredProfiles(configDir)
	if err != nil {
		return fmt.Errorf("profile-switch recovery: read the declared profiles: %w", err)
	}
	roles, err := loadRolesForProfileSwitchRecovery(configDir)
	if err != nil {
		return err
	}
	// Reconstruct the same implicit "default" + explicit membership map the
	// manager builds: an explicitly declared profile exists even with no
	// members, and every role's profile list contributes its profiles.
	profiles := map[string]map[string]bool{"default": {}}
	for _, name := range declared {
		if profiles[name] == nil {
			profiles[name] = map[string]bool{}
		}
	}
	for name, cfg := range roles {
		for _, profile := range cfg.Profiles {
			if profiles[profile] == nil {
				profiles[profile] = map[string]bool{}
			}
			profiles[profile][name] = true
		}
	}
	for _, profile := range []string{journal.FromProfile, journal.ToProfile} {
		if profiles[profile] == nil {
			return fmt.Errorf("profile-switch recovery: profile %q does not exist on disk", profile)
		}
	}
	for _, check := range []struct {
		profile string
		mode    string
	}{
		{journal.FromProfile, journal.FromDefault},
		{journal.ToProfile, journal.ToDefault},
	} {
		if check.mode == config.BypassDirect {
			continue
		}
		if _, known := roles[check.mode]; !known {
			return fmt.Errorf("profile-switch recovery: default owner %q is not a configured role", check.mode)
		}
		if !profiles[check.profile][check.mode] {
			return fmt.Errorf("profile-switch recovery: default owner %q does not belong to profile %q", check.mode, check.profile)
		}
	}
	return nil
}

// loadRolesForProfileSwitchRecovery loads every role TOML in the configuration
// directory. It deliberately mirrors the manager's own load rule: files are
// discovered by extension and loaded by name.
func loadRolesForProfileSwitchRecovery(configDir string) (map[string]*config.Config, error) {
	entries, err := os.ReadDir(configDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return map[string]*config.Config{}, nil
		}
		return nil, fmt.Errorf("profile-switch recovery: read the configuration directory: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".toml") {
			continue
		}
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	roles := make(map[string]*config.Config, len(names))
	for _, name := range names {
		cfg, loadErr := config.Load(filepath.Join(configDir, name))
		if loadErr != nil {
			return nil, fmt.Errorf("profile-switch recovery: load %s: %w", name, loadErr)
		}
		roles[cfg.Name] = cfg
	}
	return roles, nil
}
