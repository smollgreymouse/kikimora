package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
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

const ProfileSwitchJournalSameProfileSchema = 3
const ProfileSwitchJournalSchema = 4
const ProfileSwitchJournalCheckpointCleanupSchema = 5
const ProfileSwitchJournalRestoreRebindSchema = 6
const ProfileSwitchJournalDefaultPolicySchema = 7

const (
	ProfileSwitchOperation               = "profile_switch"
	BypassModeOperation                  = "bypass_mode"
	ProfileSwitchIntentConnectAll        = "connect_all"
	ProfileSwitchIntentDisconnectAll     = "disconnect_all"
	ProfileSwitchIntentConnectRole       = "connect_role"
	ProfileSwitchIntentSetProfileDefault = "set_profile_default"
)

// ProfileSwitchPhase is the durable phase marker. Every phase transition is a
// durable rewrite; the order is the contract that makes recovery deterministic.
type ProfileSwitchPhase string

const (
	// ProfileSwitchPrepared means the switch has staged its target intent but
	// performed no effective handover. Recovery restores PreviousDesired.
	ProfileSwitchPrepared ProfileSwitchPhase = "prepared"
	// ProfileSwitchBypassInProgress means the protected handover may be in
	// flight. Legacy journals resolve it from strict bypass.conf; schema-4
	// same-profile intents resolve it from durable desired state while keeping
	// the configured owner in bypass.conf.
	ProfileSwitchBypassInProgress ProfileSwitchPhase = "bypass_in_progress"
	// ProfileSwitchBypassCommitted means the effective owner is the target.
	// Recovery always rolls forward.
	ProfileSwitchBypassCommitted ProfileSwitchPhase = "bypass_committed"
	// ProfileSwitchRollbackPending means a failed set-profile-default forward
	// reload durably selected the old direct policy. Startup may only replay the
	// separately scoped rollback reload while this phase remains recorded.
	ProfileSwitchRollbackPending ProfileSwitchPhase = "rollback_pending"
	// ProfileSwitchDesiredCommitted means the durable intent is the target.
	// Recovery always rolls forward and only cleans up.
	ProfileSwitchDesiredCommitted ProfileSwitchPhase = "desired_committed"
	// ProfileSwitchCheckpointCleanupPending means the receipt-bound all-off
	// operation has proved its final policy state and durably recorded the exact
	// checkpoint bytes that must replace each immutable receipt witness.
	ProfileSwitchCheckpointCleanupPending ProfileSwitchPhase = "checkpoint_cleanup_pending"
)

// ProfileSwitchJournal is the complete recovery record for one switch.
type ProfileSwitchJournal struct {
	Operation          string                            `json:"operation,omitempty"`
	Intent             string                            `json:"intent,omitempty"`
	RolesReleased      bool                              `json:"roles_released,omitempty"`
	StopRequest        *ProfileSwitchStopRequest         `json:"stop_request,omitempty"`
	Schema             int                               `json:"schema"`
	Phase              ProfileSwitchPhase                `json:"phase"`
	ID                 string                            `json:"id"`
	FromProfile        string                            `json:"from_profile"`
	ToProfile          string                            `json:"to_profile"`
	FromDefault        string                            `json:"from_default"`
	ToDefault          string                            `json:"to_default"`
	FromDefaultPresent bool                              `json:"from_default_present,omitempty"`
	ConfiguredDefault  string                            `json:"configured_default,omitempty"`
	ActivationID       string                            `json:"activation_id,omitempty"`
	ModeGeneration     uint64                            `json:"mode_generation,omitempty"`
	PreviousDesired    PersistedDesiredState             `json:"previous_desired"`
	TargetDesired      PersistedDesiredState             `json:"target_desired"`
	BypassHandover     *BypassHandoverJournal            `json:"bypass_handover,omitempty"`
	DrainReceipt       *BypassDrainReceipt               `json:"drain_receipt,omitempty"`
	CheckpointCleanup  *BypassDrainCheckpointCleanupPlan `json:"checkpoint_cleanup,omitempty"`
}

// ProfileSwitchStopRequest durably reserves DisconnectAll while another
// composition transaction is still resolving. It remains attached to the
// original journal until that operation's exact route ownership has been
// drained and a normal disconnect_all journal atomically replaces it.
type ProfileSwitchStopRequest struct {
	ID                    string                 `json:"id"`
	SwitchID              string                 `json:"switch_id"`
	ActivationID          string                 `json:"activation_id,omitempty"`
	ModeGeneration        uint64                 `json:"mode_generation,omitempty"`
	Intent                string                 `json:"intent"`
	InterruptedRoleUpdate *InterruptedRoleUpdate `json:"interrupted_role_update,omitempty"`
}

// BypassDrainReceipt preserves the completed route proof while DisconnectAll
// atomically replaces the operation journal. Its hold contains exact native
// keys and deny-only identity; it carries no route-write permit.
type BypassDrainReceipt struct {
	Version             int                               `json:"version"`
	Hold                routing.SelectedRouteHandoverHold `json:"hold"`
	CheckpointWitnesses []BypassDrainCheckpointWitness    `json:"checkpoint_witnesses"`
}

type BypassDrainCheckpointWitness struct {
	Role   string `json:"role"`
	SHA256 string `json:"sha256"`
}

// BypassDrainCheckpointCleanupPlan makes receipt-protected checkpoint cleanup
// replayable across a crash. Each entry binds the exact path and activation to
// both the immutable source bytes and the complete replacement bytes.
type BypassDrainCheckpointCleanupPlan struct {
	Version int                                     `json:"version"`
	Entries []BypassDrainCheckpointCleanupPlanEntry `json:"entries"`
}

type BypassDrainCheckpointCleanupPlanEntry struct {
	Role                  string `json:"role"`
	Path                  string `json:"path"`
	ActivationID          string `json:"activation_id"`
	ModeGeneration        uint64 `json:"mode_generation"`
	SourceRouteGeneration uint64 `json:"source_route_generation"`
	TargetRouteGeneration uint64 `json:"target_route_generation"`
	SourceSHA256          string `json:"source_sha256"`
	TargetSHA256          string `json:"target_sha256"`
	TargetBytes           []byte `json:"target_bytes"`
}

// validateDisconnectAllDrainReceiptBinding proves that a receipt-only
// DisconnectAll successor owns the exact acknowledged stop and deny-only hold.
// The receipt authorizes a Leshy reload after an all-off proof; it never grants
// route-write authority.
func validateDisconnectAllDrainReceiptBinding(
	journal ProfileSwitchJournal,
	owner string,
	activationID string,
	modeGeneration uint64,
) error {
	if journal.DrainReceipt == nil {
		return fmt.Errorf("the durable all-off operation has no bypass drain receipt")
	}
	request := journal.StopRequest
	if journal.ID == "" || journal.Operation != ProfileSwitchOperation ||
		journal.Intent != ProfileSwitchIntentDisconnectAll || request == nil || request.ID == "" ||
		request.SwitchID != journal.ID || request.Intent != "all_off" ||
		request.ActivationID != activationID || request.ModeGeneration != modeGeneration {
		return fmt.Errorf("the all-off drain receipt has no matching durable stop request")
	}
	receipt := journal.DrainReceipt
	hold := receipt.Hold
	if receipt.Version != 1 || hold.OperationID != journal.ID || hold.OriginOperationID == "" ||
		hold.StopRequestID != request.ID || hold.SourceRole != owner ||
		hold.TargetKind != routing.HandoverTargetDirect || hold.TargetRole != "" ||
		hold.ActivationID != activationID || hold.ModeGeneration != modeGeneration || hold.Revision == 0 {
		return fmt.Errorf("the all-off drain receipt is not bound to the successor stop, activation and route hold")
	}
	if journal.BypassHandover != nil {
		if journal.BypassHandover.Outcome != BypassHandoverOutcomeDrainedAllOff {
			return fmt.Errorf("the receipt's source handover has no durable all-off completion")
		}
		receiptHandover := bypassDrainReceiptHandover(*receipt)
		if !sameBypassHandoverIntent(&receiptHandover, journal.BypassHandover) {
			return fmt.Errorf("the all-off drain receipt differs from its source handover")
		}
	}
	return nil
}

// InterruptedRoleUpdate binds a DisconnectAll request to the connected-role
// update whose exact undo image must remain available until teardown proves
// all-off resource ownership.
type InterruptedRoleUpdate struct {
	ID             string `json:"id"`
	Role           string `json:"role"`
	Token          uint64 `json:"token"`
	ActivationID   string `json:"activation_id,omitempty"`
	ModeGeneration uint64 `json:"mode_generation,omitempty"`
}

// BypassHandoverJournal is the route-level proof carried by the existing
// policy transition journal. Each entry binds one prefix to the exact source
// route, expected/confirmed park and target route identities.
type BypassHandoverJournal struct {
	SourceRole      string                       `json:"source_role"`
	TargetKind      routing.HandoverTargetKind   `json:"target_kind,omitempty"`
	TargetRole      string                       `json:"target_role"`
	ActivationID    string                       `json:"activation_id"`
	ModeGeneration  uint64                       `json:"mode_generation"`
	Zone            string                       `json:"zone"`
	SourceZone      string                       `json:"source_zone"`
	PermitRevision  uint64                       `json:"permit_revision"`
	RecoveryAction  string                       `json:"recovery_action,omitempty"`
	RecoveryPhase   string                       `json:"recovery_phase,omitempty"`
	RecoveryOutcome string                       `json:"recovery_outcome,omitempty"`
	Outcome         string                       `json:"outcome,omitempty"`
	Entries         []BypassHandoverJournalEntry `json:"entries"`
}

type BypassHandoverDirectDrainProof struct {
	ParkConfirmed        bool `json:"park_confirmed"`
	SourceRouteAbsent    bool `json:"source_route_absent"`
	TargetRouteConfirmed bool `json:"target_route_confirmed"`
	ParkRemoved          bool `json:"park_removed"`
}

const BypassHandoverOutcomeDrainedAllOff = "drained_all_off"
const BypassHandoverOutcomeDirectDrained = "direct_drained"
const BypassHandoverRecoveryPhaseSourceRestorePending = "source_restore_pending"
const BypassHandoverRecoveryPhaseSourceRestoreComplete = "source_restore_complete"
const BypassHandoverRecoveryOutcomeCommittedOwnerRestored = "committed_owner_restored"

type BypassHandoverJournalEntry struct {
	Prefix                         netip.Prefix                    `json:"prefix"`
	Source                         routing.SelectedRouteSource     `json:"source"`
	SourceIdentity                 routing.SelectedRouteIdentity   `json:"source_identity"`
	ExpectedPark                   routing.SelectedParkIdentity    `json:"expected_park"`
	TargetIdentity                 routing.SelectedRouteIdentity   `json:"target_identity"`
	RestoreIdentity                routing.SelectedRouteIdentity   `json:"restore_identity,omitempty"`
	RestoreToadGeneration          uint64                          `json:"restore_toad_generation,omitempty"`
	ParkConfirmed                  bool                            `json:"park_confirmed"`
	SourceRouteAbsent              bool                            `json:"source_route_absent"`
	TargetRouteConfirmed           bool                            `json:"target_route_confirmed"`
	ParkRemovalPending             bool                            `json:"park_removal_pending,omitempty"`
	ParkRestorePending             bool                            `json:"park_restore_pending,omitempty"`
	SourceRouteConfirmed           bool                            `json:"source_route_confirmed,omitempty"`
	ParkRemovedAfterRestore        bool                            `json:"park_removed_after_restore,omitempty"`
	ParkRemovalAfterRestorePending bool                            `json:"park_removal_after_restore_pending,omitempty"`
	RollbackPending                bool                            `json:"rollback_pending,omitempty"`
	TargetRouteAbsent              bool                            `json:"target_route_absent,omitempty"`
	RolledBack                     bool                            `json:"rolled_back,omitempty"`
	ParkRemoved                    bool                            `json:"park_removed"`
	DirectDrainProof               *BypassHandoverDirectDrainProof `json:"direct_drain_proof,omitempty"`
}

func (j BypassHandoverJournal) TargetComplete() bool {
	if j.RecoveryAction != "" {
		return false
	}
	if j.TargetKind == routing.HandoverTargetDirect {
		if j.Outcome != BypassHandoverOutcomeDirectDrained {
			return false
		}
		for _, entry := range j.Entries {
			if !entry.ParkRemoved || !entry.SourceRouteAbsent || entry.TargetRouteConfirmed {
				return false
			}
		}
		return true
	}
	if j.Outcome == BypassHandoverOutcomeDrainedAllOff || len(j.Entries) == 0 {
		return false
	}
	for _, entry := range j.Entries {
		if !entry.ParkRemoved || !entry.TargetRouteConfirmed {
			return false
		}
	}
	return true
}

func (j BypassHandoverJournal) SourceRestored() bool {
	if j.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner {
		if j.RecoveryOutcome != BypassHandoverRecoveryOutcomeCommittedOwnerRestored {
			return false
		}
		for _, entry := range j.Entries {
			if !entry.SourceRouteConfirmed || !entry.ParkRemovedAfterRestore || entry.TargetRouteConfirmed {
				return false
			}
		}
		return true
	}
	if j.Outcome == BypassHandoverOutcomeDrainedAllOff || len(j.Entries) == 0 {
		return false
	}
	for _, entry := range j.Entries {
		if !entry.RolledBack || !entry.SourceRouteConfirmed || !entry.ParkRemoved {
			return false
		}
	}
	return true
}

func (j BypassHandoverJournal) Complete() bool {
	return j.Outcome == BypassHandoverOutcomeDrainedAllOff || j.TargetComplete() || j.SourceRestored()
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
	if j.Schema == 0 {
		j.Schema = ProfileSwitchJournalSchema
	}
	if j.Operation == "" {
		j.Operation = ProfileSwitchOperation
	}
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
	if j.Schema != 1 && j.Schema != 2 && j.Schema != ProfileSwitchJournalSameProfileSchema && j.Schema != ProfileSwitchJournalSchema && j.Schema != ProfileSwitchJournalCheckpointCleanupSchema && j.Schema != ProfileSwitchJournalRestoreRebindSchema && j.Schema != ProfileSwitchJournalDefaultPolicySchema {
		return fmt.Errorf("profile-switch journal schema %d is not supported", j.Schema)
	}
	var restoreRebindEntries int
	if j.BypassHandover != nil {
		for _, entry := range j.BypassHandover.Entries {
			hasIdentity := entry.RestoreIdentity != (routing.SelectedRouteIdentity{})
			hasGeneration := entry.RestoreToadGeneration != 0
			if hasIdentity != hasGeneration {
				return fmt.Errorf("committed-owner restore rebind for %s has incomplete identity/generation", entry.Prefix)
			}
			if hasIdentity {
				restoreRebindEntries++
			}
		}
	}
	if restoreRebindEntries > 0 {
		if j.Schema != ProfileSwitchJournalRestoreRebindSchema || j.BypassHandover == nil ||
			j.BypassHandover.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner ||
			!j.BypassHandover.TargetKind.IsSourceOnly() {
			return fmt.Errorf("selected-route restore rebind requires schema %d and committed-owner recovery", ProfileSwitchJournalRestoreRebindSchema)
		}
		if restoreRebindEntries != len(j.BypassHandover.Entries) {
			return fmt.Errorf("selected-route restore rebind must bind every journal entry")
		}
	} else if j.Schema == ProfileSwitchJournalRestoreRebindSchema {
		return fmt.Errorf("profile-switch journal schema %d has no selected-route restore rebind", ProfileSwitchJournalRestoreRebindSchema)
	}
	switch j.Phase {
	case ProfileSwitchPrepared, ProfileSwitchBypassInProgress,
		ProfileSwitchBypassCommitted, ProfileSwitchRollbackPending, ProfileSwitchDesiredCommitted,
		ProfileSwitchCheckpointCleanupPending:
	default:
		return fmt.Errorf("profile-switch journal has the unknown phase %q", j.Phase)
	}
	if j.Phase == ProfileSwitchCheckpointCleanupPending && j.Schema != ProfileSwitchJournalCheckpointCleanupSchema {
		return fmt.Errorf("checkpoint cleanup phase requires journal schema %d", ProfileSwitchJournalCheckpointCleanupSchema)
	}
	if j.Phase == ProfileSwitchRollbackPending &&
		(j.Schema != ProfileSwitchJournalDefaultPolicySchema || j.Intent != ProfileSwitchIntentSetProfileDefault) {
		return fmt.Errorf("rollback-pending phase requires a schema-%d set-profile-default journal", ProfileSwitchJournalDefaultPolicySchema)
	}
	if j.CheckpointCleanup != nil && (j.Schema != ProfileSwitchJournalCheckpointCleanupSchema || j.Phase != ProfileSwitchCheckpointCleanupPending) {
		return fmt.Errorf("checkpoint cleanup plan is valid only in schema %d phase %q", ProfileSwitchJournalCheckpointCleanupSchema, ProfileSwitchCheckpointCleanupPending)
	}
	if !isProfileSwitchID(j.ID) {
		return fmt.Errorf("profile-switch journal id %q is not 32 lowercase hex characters", j.ID)
	}
	if request := j.StopRequest; request != nil {
		if !isProfileSwitchID(request.ID) || !isProfileSwitchID(request.SwitchID) || request.ID == request.SwitchID {
			return fmt.Errorf("profile-switch journal has an invalid DisconnectAll stop-request identity")
		}
		if request.Intent != "all_off" {
			return fmt.Errorf("profile-switch journal has unknown stop-request intent %q", request.Intent)
		}
		if (request.ActivationID == "") != (request.ModeGeneration == 0) {
			return fmt.Errorf("profile-switch journal stop request has incomplete activation identity")
		}
		if update := request.InterruptedRoleUpdate; update != nil {
			if !isProfileSwitchID(update.ID) || update.ID == request.ID || update.ID == request.SwitchID ||
				!config.ValidateInstanceName(update.Role) || update.Token == 0 ||
				(update.ActivationID == "") != (update.ModeGeneration == 0) ||
				update.ActivationID != request.ActivationID || update.ModeGeneration != request.ModeGeneration {
				return fmt.Errorf("profile-switch journal has an invalid interrupted role-update identity")
			}
		}
	}
	operation := j.Operation
	if operation == "" && j.Schema == 1 {
		operation = ProfileSwitchOperation
	}
	switch operation {
	case ProfileSwitchOperation:
		if j.Schema == 1 && j.BypassHandover != nil {
			return fmt.Errorf("legacy profile-switch journal cannot carry route handover proof")
		}
		j.Operation = operation
		if j.Intent != "" && j.Intent != ProfileSwitchIntentConnectAll &&
			j.Intent != ProfileSwitchIntentDisconnectAll && j.Intent != ProfileSwitchIntentConnectRole &&
			j.Intent != ProfileSwitchIntentSetProfileDefault {
			return fmt.Errorf("profile-switch journal has unknown intent %q", j.Intent)
		}
		if j.Intent == ProfileSwitchIntentSetProfileDefault {
			if j.Schema != ProfileSwitchJournalDefaultPolicySchema || j.BypassHandover != nil ||
				j.StopRequest != nil || j.DrainReceipt != nil || j.RolesReleased ||
				!isProfileSwitchID(j.ActivationID) || j.ModeGeneration == 0 {
				return fmt.Errorf("set-profile-default journal has incomplete schema, activation, or route-generation identity")
			}
		} else if j.ActivationID != "" || j.ModeGeneration != 0 || j.FromDefaultPresent {
			return fmt.Errorf("profile-switch journal has default-policy identity outside set-profile-default")
		}
		if err := validateProfileSwitchFields(j); err != nil {
			return err
		}
		if j.Intent != "" {
			if err := validateSameProfileDesiredTransition(j); err != nil {
				return err
			}
		}
		if j.BypassHandover != nil {
			if j.BypassHandover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
				return fmt.Errorf("checkpoint-derived committed-owner restoration must use a bypass-mode journal")
			}
			if err := validateBypassHandoverJournal(*j.BypassHandover); err != nil {
				return err
			}
			target := j.BypassHandover.TargetRole
			if j.BypassHandover.TargetKind == routing.HandoverTargetDirect {
				target = config.BypassDirect
			} else if j.BypassHandover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
				target = j.BypassHandover.SourceRole
			}
			if j.BypassHandover.SourceRole != j.FromDefault || target != j.ToDefault {
				return fmt.Errorf("profile-switch journal bypass roles do not match its defaults")
			}
		}
	case BypassModeOperation:
		if j.StopRequest != nil {
			return fmt.Errorf("bypass-mode journal cannot carry a DisconnectAll stop request")
		}
		if j.Schema < ProfileSwitchJournalSameProfileSchema {
			return fmt.Errorf("legacy journal cannot represent a direct bypass operation")
		}
		if j.FromProfile != "" || j.ToProfile != "" || j.PreviousDesired.Schema != 0 || j.TargetDesired.Schema != 0 {
			return fmt.Errorf("bypass-mode journal contains profile-switch state")
		}
		if err := config.ValidateProfileDefaultMode(j.FromDefault); err != nil {
			return fmt.Errorf("bypass-mode journal from-default: %w", err)
		}
		if err := config.ValidateProfileDefaultMode(j.ToDefault); err != nil {
			return fmt.Errorf("bypass-mode journal to-default: %w", err)
		}
		if j.BypassHandover == nil {
			return fmt.Errorf("bypass-mode journal has no route handover proof")
		}
		if err := validateBypassHandoverJournal(*j.BypassHandover); err != nil {
			return err
		}
		target := j.BypassHandover.TargetRole
		if j.BypassHandover.TargetKind == routing.HandoverTargetDirect {
			target = config.BypassDirect
		} else if j.BypassHandover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
			target = j.BypassHandover.SourceRole
		}
		if j.BypassHandover.SourceRole != j.FromDefault || target != j.ToDefault {
			return fmt.Errorf("bypass-mode journal roles do not match its defaults")
		}
	default:
		return fmt.Errorf("profile-switch journal has unknown operation %q", operation)
	}
	if j.DrainReceipt != nil {
		if operation != ProfileSwitchOperation || j.Intent != ProfileSwitchIntentDisconnectAll {
			return fmt.Errorf("bypass drain receipt is valid only on a disconnect-all profile journal")
		}
		if err := validateBypassDrainReceipt(j, *j.DrainReceipt); err != nil {
			return err
		}
	}
	if j.Phase == ProfileSwitchCheckpointCleanupPending {
		if j.Operation != ProfileSwitchOperation || j.Intent != ProfileSwitchIntentDisconnectAll ||
			j.StopRequest == nil || j.DrainReceipt == nil || !j.RolesReleased || j.CheckpointCleanup == nil {
			return fmt.Errorf("checkpoint cleanup phase requires a completed receipt-backed DisconnectAll journal")
		}
		if err := validateBypassDrainCheckpointCleanupPlan(j, *j.CheckpointCleanup); err != nil {
			return err
		}
	}
	return nil
}

func validateBypassDrainCheckpointCleanupPlan(j ProfileSwitchJournal, plan BypassDrainCheckpointCleanupPlan) error {
	if plan.Version != 1 || len(plan.Entries) == 0 || j.DrainReceipt == nil {
		return fmt.Errorf("checkpoint cleanup plan is incomplete")
	}
	if len(plan.Entries) != len(j.DrainReceipt.CheckpointWitnesses) {
		return fmt.Errorf("checkpoint cleanup plan does not cover every drain receipt witness")
	}
	for i, entry := range plan.Entries {
		if !config.ValidateInstanceName(entry.Role) || (i > 0 && plan.Entries[i-1].Role >= entry.Role) {
			return fmt.Errorf("checkpoint cleanup plan has an invalid or unordered role %q", entry.Role)
		}
		if !filepath.IsAbs(entry.Path) || filepath.Clean(entry.Path) != entry.Path || filepath.Base(entry.Path) != "selected-routes.json" {
			return fmt.Errorf("checkpoint cleanup plan for %q has an invalid checkpoint path", entry.Role)
		}
		if entry.ActivationID != j.DrainReceipt.Hold.ActivationID || entry.ModeGeneration != j.DrainReceipt.Hold.ModeGeneration ||
			entry.ModeGeneration == 0 || entry.SourceRouteGeneration == 0 || entry.TargetRouteGeneration <= entry.SourceRouteGeneration {
			return fmt.Errorf("checkpoint cleanup plan for %q has an invalid activation or generation", entry.Role)
		}
		if j.DrainReceipt.CheckpointWitnesses[i].Role != entry.Role || j.DrainReceipt.CheckpointWitnesses[i].SHA256 != entry.SourceSHA256 {
			return fmt.Errorf("checkpoint cleanup plan for %q is not bound to its drain receipt witness", entry.Role)
		}
		if !validSHA256Hex(entry.SourceSHA256) || !validSHA256Hex(entry.TargetSHA256) || len(entry.TargetBytes) == 0 {
			return fmt.Errorf("checkpoint cleanup plan for %q has an invalid byte witness", entry.Role)
		}
		if entry.SourceSHA256 == entry.TargetSHA256 {
			return fmt.Errorf("checkpoint cleanup source and target for %q are identical", entry.Role)
		}
		digest := sha256.Sum256(entry.TargetBytes)
		if hex.EncodeToString(digest[:]) != entry.TargetSHA256 {
			return fmt.Errorf("checkpoint cleanup target bytes for %q do not match their SHA-256", entry.Role)
		}
		var target routing.SelectedRoutesCheckpoint
		if err := json.Unmarshal(entry.TargetBytes, &target); err != nil {
			return fmt.Errorf("decode checkpoint cleanup target for %q: %w", entry.Role, err)
		}
		if err := routing.ValidateSelectedRoutesCheckpoint(target, entry.Role, "", config.BypassList); err != nil {
			return fmt.Errorf("validate checkpoint cleanup target for %q: %w", entry.Role, err)
		}
		if target.RouteGeneration != entry.TargetRouteGeneration || target.RouteGeneration <= entry.SourceRouteGeneration ||
			target.ActivationID != entry.ActivationID || target.ModeGeneration != entry.ModeGeneration ||
			target.Platform != routing.RuntimeCheckpointPlatform() || len(target.Entries) != 0 {
			return fmt.Errorf("checkpoint cleanup target for %q is not the expected empty checkpoint", entry.Role)
		}
	}
	return nil
}

func validSHA256Hex(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && strings.ToLower(value) == value
}

func validateBypassDrainReceipt(j ProfileSwitchJournal, receipt BypassDrainReceipt) error {
	if receipt.Version != 1 {
		return fmt.Errorf("bypass drain receipt has unsupported version %d", receipt.Version)
	}
	if j.StopRequest == nil || j.StopRequest.Intent != "all_off" || j.StopRequest.SwitchID != j.ID {
		return fmt.Errorf("bypass drain receipt has no matching durable DisconnectAll stop request")
	}
	hold := receipt.Hold
	if err := hold.Validate(); err != nil {
		return fmt.Errorf("bypass drain receipt hold: %w", err)
	}
	if hold.OperationID != j.ID || !isProfileSwitchID(hold.OriginOperationID) ||
		hold.StopRequestID != j.StopRequest.ID || hold.ActivationID != j.StopRequest.ActivationID ||
		hold.ModeGeneration != j.StopRequest.ModeGeneration || hold.TargetKind != routing.HandoverTargetDirect ||
		hold.TargetRole != "" || hold.Zone != config.BypassList || hold.SourceRole != j.FromDefault ||
		hold.ActivationID == "" || hold.ModeGeneration == 0 {
		return fmt.Errorf("bypass drain receipt does not match the stop, activation or direct-owner identity")
	}
	if j.ID == hold.OriginOperationID {
		if j.BypassHandover == nil || j.BypassHandover.Outcome != BypassHandoverOutcomeDrainedAllOff {
			return fmt.Errorf("origin bypass drain receipt has no completed source handover proof")
		}
	} else if j.BypassHandover != nil {
		return fmt.Errorf("successor bypass drain receipt still carries the source handover journal")
	}
	if len(receipt.CheckpointWitnesses) == 0 {
		return fmt.Errorf("bypass drain receipt has no full checkpoint inventory witness")
	}
	previousRole := ""
	containsSource := false
	for i, witness := range receipt.CheckpointWitnesses {
		if !config.ValidateInstanceName(witness.Role) || (i > 0 && witness.Role <= previousRole) {
			return fmt.Errorf("bypass drain receipt checkpoint witnesses are not canonical, unique and sorted")
		}
		previousRole = witness.Role
		if witness.Role == hold.SourceRole {
			containsSource = true
		}
		digest, err := hex.DecodeString(witness.SHA256)
		if err != nil || len(digest) != 32 || strings.ToLower(witness.SHA256) != witness.SHA256 {
			return fmt.Errorf("bypass drain receipt checkpoint witness for %q has an invalid SHA-256", witness.Role)
		}
	}
	if !containsSource {
		return fmt.Errorf("bypass drain receipt inventory does not include its source role")
	}
	if j.BypassHandover != nil {
		handover := j.BypassHandover
		if hold.OriginOperationID != j.ID || hold.Revision == 0 || hold.Revision-1 != handover.PermitRevision ||
			hold.ActivationID != handover.ActivationID || hold.ModeGeneration != handover.ModeGeneration ||
			hold.SourceRole != handover.SourceRole || hold.SourceZone != handover.SourceZone ||
			hold.TargetKind != handover.TargetKind || hold.TargetRole != handover.TargetRole ||
			len(hold.Entries) != len(handover.Entries) {
			return fmt.Errorf("origin bypass drain receipt does not match its completed handover")
		}
		for i, entry := range handover.Entries {
			protected := hold.Entries[i]
			if protected.Prefix != entry.Prefix || protected.Source != entry.Source ||
				protected.SourceIdentity != entry.SourceIdentity || protected.ParkIdentity != entry.ExpectedPark ||
				protected.TargetIdentity != entry.TargetIdentity {
				return fmt.Errorf("origin bypass drain receipt changes the exact native key set")
			}
		}
	}
	return nil
}

func validateProfileSwitchFields(j ProfileSwitchJournal) error {
	if !config.ValidateInstanceName(j.FromProfile) {
		return fmt.Errorf("profile-switch journal has the invalid from-profile %q", j.FromProfile)
	}
	if !config.ValidateInstanceName(j.ToProfile) {
		return fmt.Errorf("profile-switch journal has the invalid to-profile %q", j.ToProfile)
	}
	if j.FromProfile == j.ToProfile && j.Intent == "" {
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

func desiredStateAllOff(state PersistedDesiredState) bool {
	for _, enabled := range state.Roles {
		if enabled {
			return false
		}
	}
	return true
}

func validateSameProfileDesiredTransition(j ProfileSwitchJournal) error {
	if j.Schema < ProfileSwitchJournalSameProfileSchema || j.FromProfile != j.ToProfile ||
		j.PreviousDesired.ActiveProfile != j.FromProfile || j.TargetDesired.ActiveProfile != j.ToProfile {
		return fmt.Errorf("profile-switch intent %q must keep one active profile on both sides", j.Intent)
	}
	if j.Schema >= ProfileSwitchJournalSchema {
		if err := config.ValidateProfileDefaultMode(j.ConfiguredDefault); err != nil {
			return fmt.Errorf("profile-switch intent %q configured default: %w", j.Intent, err)
		}
	}
	previousAllOff := desiredStateAllOff(j.PreviousDesired)
	targetAllOff := desiredStateAllOff(j.TargetDesired)
	switch j.Intent {
	case ProfileSwitchIntentConnectAll:
		if j.RolesReleased || !previousAllOff || targetAllOff || j.FromDefault != config.BypassDirect {
			return fmt.Errorf("connect-all intent must transition from all-off direct to a desired profile state")
		}
	case ProfileSwitchIntentDisconnectAll:
		if (previousAllOff && j.StopRequest == nil) || !targetAllOff || j.ToDefault != config.BypassDirect {
			return fmt.Errorf("disconnect-all intent must transition a desired profile state to all-off direct")
		}
	case ProfileSwitchIntentConnectRole:
		enabledRole := ""
		for role, enabled := range j.TargetDesired.Roles {
			if !enabled {
				continue
			}
			if enabledRole != "" {
				return fmt.Errorf("connect-role intent enables more than one role")
			}
			enabledRole = role
		}
		if j.RolesReleased || !previousAllOff || targetAllOff || j.FromDefault != config.BypassDirect ||
			enabledRole == "" || enabledRole != j.ToDefault || j.ToDefault == config.BypassDirect {
			return fmt.Errorf("connect-role intent must transition all-off direct to its one saved default owner")
		}
	case ProfileSwitchIntentSetProfileDefault:
		if j.Schema != ProfileSwitchJournalDefaultPolicySchema || j.RolesReleased ||
			j.FromDefault != config.BypassDirect || j.ToDefault == config.BypassDirect ||
			j.FromDefault == j.ToDefault ||
			!persistedDesiredStatesEqual(j.PreviousDesired, j.TargetDesired) ||
			!j.TargetDesired.Roles[j.ToDefault] {
			return fmt.Errorf("set-profile-default intent must keep desired state unchanged while selecting an enabled owner from direct")
		}
	}
	if j.BypassHandover != nil {
		if err := validateBypassHandoverJournal(*j.BypassHandover); err != nil {
			return err
		}
		target := j.BypassHandover.TargetRole
		if j.BypassHandover.TargetKind == routing.HandoverTargetDirect {
			target = config.BypassDirect
		} else if j.BypassHandover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
			target = j.BypassHandover.SourceRole
		}
		if j.BypassHandover.SourceRole != j.FromDefault || target != j.ToDefault {
			return fmt.Errorf("profile-switch intent %q bypass roles do not match its effective owners", j.Intent)
		}
	}
	return nil
}

func validateBypassHandoverJournal(j BypassHandoverJournal) error {
	directTarget := j.TargetKind == routing.HandoverTargetDirect
	sourceOnlyTarget := j.TargetKind.IsSourceOnly()
	restoreCommittedOwnerTarget := j.TargetKind == routing.HandoverTargetRestoreCommittedOwner
	if j.SourceRole == "" || (sourceOnlyTarget && j.TargetRole != "") ||
		(!sourceOnlyTarget && (j.TargetRole == "" || j.SourceRole == j.TargetRole)) {
		return fmt.Errorf("bypass handover journal has invalid source/target roles")
	}
	if j.TargetKind != "" && j.TargetKind != routing.HandoverTargetRole && !sourceOnlyTarget {
		return fmt.Errorf("bypass handover journal has unknown target kind %q", j.TargetKind)
	}
	if j.ActivationID == "" || j.ModeGeneration == 0 || j.Zone != config.BypassList ||
		j.SourceZone == "" || j.PermitRevision == 0 {
		return fmt.Errorf("bypass handover journal has incomplete mode/activation/source-zone identity")
	}
	if j.RecoveryAction != "" && j.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner {
		return fmt.Errorf("bypass handover journal has unknown recovery action %q", j.RecoveryAction)
	}
	if j.RecoveryAction == "" && (j.RecoveryPhase != "" || j.RecoveryOutcome != "") {
		return fmt.Errorf("bypass handover journal has recovery state without a recovery action")
	}
	if j.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner {
		if !sourceOnlyTarget || j.TargetRole != "" || j.Outcome == BypassHandoverOutcomeDrainedAllOff {
			return fmt.Errorf("restore-committed-owner recovery must retain a source-only intent")
		}
		if restoreCommittedOwnerTarget && (j.Outcome != "" || j.RecoveryPhase == "") {
			return fmt.Errorf("checkpoint-derived committed-owner recovery has an invalid initial phase")
		}
		if j.RecoveryPhase != BypassHandoverRecoveryPhaseSourceRestorePending &&
			j.RecoveryPhase != BypassHandoverRecoveryPhaseSourceRestoreComplete {
			return fmt.Errorf("restore-committed-owner recovery has unknown phase %q", j.RecoveryPhase)
		}
		if j.RecoveryOutcome != "" && j.RecoveryOutcome != BypassHandoverRecoveryOutcomeCommittedOwnerRestored {
			return fmt.Errorf("restore-committed-owner recovery has unknown outcome %q", j.RecoveryOutcome)
		}
		if j.RecoveryPhase == BypassHandoverRecoveryPhaseSourceRestoreComplete &&
			j.RecoveryOutcome != BypassHandoverRecoveryOutcomeCommittedOwnerRestored {
			return fmt.Errorf("completed source restoration has no committed-owner proof")
		}
	} else if j.RecoveryOutcome != "" {
		return fmt.Errorf("bypass handover journal has a recovery outcome without a recovery action")
	}
	if restoreCommittedOwnerTarget && j.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner {
		return fmt.Errorf("restore-committed-owner target requires its restricted recovery action")
	}
	if j.Outcome != "" && j.Outcome != BypassHandoverOutcomeDrainedAllOff &&
		j.Outcome != BypassHandoverOutcomeDirectDrained {
		return fmt.Errorf("bypass handover journal has unknown outcome %q", j.Outcome)
	}
	if j.Outcome == BypassHandoverOutcomeDirectDrained && !directTarget {
		return fmt.Errorf("direct-drained bypass handover has a non-direct target")
	}
	if len(j.Entries) == 0 {
		return fmt.Errorf("bypass handover journal has no route entries")
	}
	previous := netip.Prefix{}
	for i, entry := range j.Entries {
		if !entry.Prefix.IsValid() || entry.Prefix != entry.Prefix.Masked() {
			return fmt.Errorf("bypass handover journal entry %d has a noncanonical prefix", i)
		}
		if i > 0 && entry.Prefix.Compare(previous) <= 0 {
			return fmt.Errorf("bypass handover journal prefixes are not unique and sorted")
		}
		previous = entry.Prefix
		if entry.Source != routing.SelectedDNS && entry.Source != routing.SelectedStatic {
			return fmt.Errorf("bypass handover source for %s is unknown", entry.Prefix)
		}
		if err := entry.SourceIdentity.Validate(entry.Prefix); err != nil {
			return fmt.Errorf("bypass handover source identity for %s: %w", entry.Prefix, err)
		}
		if err := entry.ExpectedPark.Validate(entry.Prefix); err != nil {
			return fmt.Errorf("bypass handover park identity for %s: %w", entry.Prefix, err)
		}
		if sourceOnlyTarget {
			if entry.TargetIdentity != (routing.SelectedRouteIdentity{}) {
				return fmt.Errorf("source-only bypass handover %s contains a target route identity", entry.Prefix)
			}
		} else if err := entry.TargetIdentity.Validate(entry.Prefix); err != nil {
			return fmt.Errorf("bypass handover target identity for %s: %w", entry.Prefix, err)
		}
		if entry.RestoreIdentity != (routing.SelectedRouteIdentity{}) {
			if j.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner || !sourceOnlyTarget {
				return fmt.Errorf("restore identity for %s is valid only in source-only committed-owner recovery", entry.Prefix)
			}
			if err := entry.RestoreIdentity.Validate(entry.Prefix); err != nil {
				return fmt.Errorf("bypass handover restore identity for %s: %w", entry.Prefix, err)
			}
			if entry.RestoreToadGeneration == 0 {
				return fmt.Errorf("bypass handover restore identity for %s has no Toad generation", entry.Prefix)
			}
		} else if entry.RestoreToadGeneration != 0 {
			return fmt.Errorf("bypass handover restore generation for %s has no restore identity", entry.Prefix)
		}
		if entry.SourceRouteAbsent && !entry.ParkConfirmed {
			return fmt.Errorf("bypass handover source route %s is absent without a confirmed park", entry.Prefix)
		}
		if entry.TargetRouteConfirmed && (!entry.ParkConfirmed || !entry.SourceRouteAbsent) {
			return fmt.Errorf("bypass handover target route %s lacks park/source-absence proof", entry.Prefix)
		}
		if entry.TargetRouteAbsent && (!entry.RollbackPending || entry.TargetRouteConfirmed) {
			return fmt.Errorf("bypass handover target absence for %s lacks a completed rollback removal", entry.Prefix)
		}
		if entry.ParkRemovalPending && (!entry.TargetRouteConfirmed || entry.ParkRemoved) {
			return fmt.Errorf("bypass handover park removal for %s lacks target proof or is already complete", entry.Prefix)
		}
		if entry.ParkRestorePending && (entry.ParkRemoved || entry.ParkRemovalPending) {
			return fmt.Errorf("bypass handover park restore for %s conflicts with another park phase", entry.Prefix)
		}
		if entry.RolledBack && !entry.SourceRouteConfirmed {
			return fmt.Errorf("bypass handover rollback for %s lacks source-route confirmation", entry.Prefix)
		}
		if entry.ParkRemoved && !entry.TargetRouteConfirmed && !(entry.RolledBack && entry.SourceRouteConfirmed) &&
			!(directTarget && entry.SourceRouteAbsent) {
			return fmt.Errorf("bypass handover park %s was removed before target or source confirmation", entry.Prefix)
		}
		if j.Outcome == BypassHandoverOutcomeDrainedAllOff &&
			(entry.ParkRemovalPending || entry.ParkRestorePending || entry.ParkRemoved ||
				entry.TargetRouteConfirmed || entry.SourceRouteConfirmed || entry.RolledBack ||
				entry.ParkConfirmed || entry.SourceRouteAbsent) {
			return fmt.Errorf("drained-all-off bypass handover %s retains an in-flight route phase", entry.Prefix)
		}
		if j.Outcome == BypassHandoverOutcomeDirectDrained && j.RecoveryAction == "" &&
			(entry.ParkRemovalPending || entry.ParkRestorePending || !entry.ParkRemoved ||
				!entry.SourceRouteAbsent || entry.TargetRouteConfirmed || entry.RollbackPending) {
			return fmt.Errorf("direct-drained bypass handover %s retains an in-flight route phase", entry.Prefix)
		}
		if j.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner {
			proof := entry.DirectDrainProof
			if directTarget && proof == nil {
				return fmt.Errorf("restore-committed-owner recovery for %s lost its historical direct-drain proof", entry.Prefix)
			}
			if restoreCommittedOwnerTarget && proof != nil {
				return fmt.Errorf("checkpoint-derived committed-owner recovery for %s cannot claim direct-drain history", entry.Prefix)
			}
			if directTarget && j.Outcome == BypassHandoverOutcomeDirectDrained &&
				(!proof.ParkConfirmed || !proof.SourceRouteAbsent || proof.TargetRouteConfirmed || !proof.ParkRemoved) {
				return fmt.Errorf("restore-committed-owner recovery for %s has invalid completed drain history", entry.Prefix)
			}
		} else if entry.DirectDrainProof != nil {
			return fmt.Errorf("bypass handover %s has direct-drain history without restore recovery", entry.Prefix)
		}
		if entry.ParkRemovalAfterRestorePending && (!entry.SourceRouteConfirmed || entry.ParkRemovedAfterRestore) {
			return fmt.Errorf("restored source park removal for %s lacks durable source proof or is already complete", entry.Prefix)
		}
		if entry.ParkRemovedAfterRestore && (!entry.SourceRouteConfirmed || entry.TargetRouteConfirmed || entry.ParkRemovalAfterRestorePending) {
			return fmt.Errorf("restored source route for %s lacks post-restore park-removal proof", entry.Prefix)
		}
		if j.RecoveryOutcome == BypassHandoverRecoveryOutcomeCommittedOwnerRestored &&
			(!entry.SourceRouteConfirmed || !entry.ParkRemovedAfterRestore || entry.TargetRouteConfirmed) {
			return fmt.Errorf("committed-owner restoration for %s is missing fresh route/park proof", entry.Prefix)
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
// finishing the interrupted protected handover toward the owner selected by
// the journal's recovery contract. This function never repairs routes.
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
	if journal.Operation != BypassModeOperation {
		if configDir == "" {
			return errors.New("profile-switch recovery needs a configuration directory")
		}
		if err := validateProfileSwitchIdentity(journal, configDir); err != nil {
			return err
		}
	}

	strictMode, strictErr := config.ReadBypassModeStrict(bypassPath)
	if strictErr != nil {
		return fmt.Errorf("read the strict bypass owner for profile-switch recovery: %w", strictErr)
	}
	if strictMode == "" {
		strictMode = config.BypassDirect
	}
	if journal.Operation == BypassModeOperation {
		if strictMode != journal.FromDefault && strictMode != journal.ToDefault {
			return fmt.Errorf("bypass-mode recovery: strict owner %q is neither source %q nor target %q", strictMode, journal.FromDefault, journal.ToDefault)
		}
		// These route proofs describe the prior process. Keep even a
		// "complete" journal until startup has loaded the checkpoints and a
		// route writer has freshly verified the kernel rows. Route recovery
		// removes it only after that live proof.
		return nil
	}
	if journal.Operation == ProfileSwitchOperation && journal.Intent == ProfileSwitchIntentSetProfileDefault {
		return recoverProfileDefaultJournal(ctx, stateDir, configDir, bypassPath, journal, strictMode, desired)
	}
	if journal.Phase == ProfileSwitchCheckpointCleanupPending {
		expectedConfigured := journal.ConfiguredDefault
		if expectedConfigured == "" {
			expectedConfigured = journal.ToDefault
		}
		if strictMode != expectedConfigured {
			return fmt.Errorf("checkpoint cleanup recovery requires configured owner %q, found %q", expectedConfigured, strictMode)
		}
		if desired == nil {
			return fmt.Errorf("checkpoint cleanup recovery has no durable desired-state reader")
		}
		persisted, err := desired.Load(ctx)
		if err != nil {
			return fmt.Errorf("read target desired state for checkpoint cleanup recovery: %w", err)
		}
		if !persistedDesiredStatesEqual(persisted, journal.TargetDesired) {
			return fmt.Errorf("checkpoint cleanup recovery found a different durable desired state")
		}
		// The receipt, deny-only hold and exact checkpoint replay plan belong to
		// the live startup route writer. Recovery keeps this same operation id
		// and never creates a successor or rewrites its proof.
		return nil
	}
	if journal.Operation == ProfileSwitchOperation && journal.Intent != "" {
		return recoverAggregateDesiredTransition(ctx, stateDir, journal, strictMode, desired)
	}
	// Historical route completion is not a fresh kernel proof. Preserve every
	// route-bearing outer journal until the live route writer has re-observed it.
	preserveForRouteRecovery := journal.BypassHandover != nil || journal.StopRequest != nil

	restorePrevious := func() error {
		if err := desired.Save(ctx, journal.PreviousDesired); err != nil {
			return fmt.Errorf("restore the previous desired state: %w", err)
		}
		if preserveForRouteRecovery {
			return nil
		}
		return RemoveProfileSwitchJournal(stateDir)
	}
	commitTarget := func() error {
		if err := desired.Save(ctx, journal.TargetDesired); err != nil {
			return fmt.Errorf("write the target desired state: %w", err)
		}
		if preserveForRouteRecovery {
			return nil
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

func recoverProfileDefaultJournal(
	ctx context.Context,
	stateDir string,
	configDir string,
	bypassPath string,
	journal ProfileSwitchJournal,
	strictMode string,
	desired DesiredStateStore,
) error {
	if desired == nil {
		return fmt.Errorf("set-profile-default recovery has no durable desired-state reader")
	}
	persisted, err := desired.Load(ctx)
	if err != nil {
		return fmt.Errorf("read desired state for set-profile-default recovery: %w", err)
	}
	if !persistedDesiredStatesEqual(persisted, journal.PreviousDesired) ||
		!persistedDesiredStatesEqual(persisted, journal.TargetDesired) {
		return fmt.Errorf("set-profile-default recovery found a different desired state")
	}
	if strictMode != journal.FromDefault && strictMode != journal.ToDefault {
		return fmt.Errorf("set-profile-default recovery found owner %q outside source %q and target %q", strictMode, journal.FromDefault, journal.ToDefault)
	}
	writePreference := func(mode string, present bool) error {
		defaults, err := config.ReadProfileDefaults(configDir)
		if err != nil {
			return fmt.Errorf("read profile defaults during set-profile-default recovery: %w", err)
		}
		if present {
			defaults.Profiles[journal.ToProfile] = mode
		} else {
			delete(defaults.Profiles, journal.ToProfile)
		}
		if err := config.WriteProfileDefaults(configDir, defaults); err != nil {
			return fmt.Errorf("restore profile default during set-profile-default recovery: %w", err)
		}
		return nil
	}
	switch journal.Phase {
	case ProfileSwitchPrepared, ProfileSwitchBypassInProgress:
		// A crash before bypass_committed has no forward decision. Record the
		// rollback before touching either durable policy file so startup can
		// replay the same operation if it crashes again.
		if err := MarkProfileSwitchPhase(stateDir, journal.ID, ProfileSwitchRollbackPending); err != nil {
			return fmt.Errorf("record set-profile-default rollback before recovery: %w", err)
		}
		journal.Phase = ProfileSwitchRollbackPending
		fallthrough
	case ProfileSwitchRollbackPending:
		if err := writePreference(journal.FromDefault, journal.FromDefaultPresent); err != nil {
			return err
		}
		if err := config.WriteBypassMode(bypassPath, journal.FromDefault); err != nil {
			return fmt.Errorf("restore direct policy for set-profile-default rollback: %w", err)
		}
		return nil
	case ProfileSwitchBypassCommitted:
		if strictMode != journal.ToDefault {
			return fmt.Errorf("committed set-profile-default journal requires owner %q, found %q", journal.ToDefault, strictMode)
		}
		if err := writePreference(journal.ToDefault, true); err != nil {
			return err
		}
		return nil
	default:
		return fmt.Errorf("set-profile-default recovery cannot replay phase %q", journal.Phase)
	}
}

func recoverAggregateDesiredTransition(
	ctx context.Context,
	stateDir string,
	journal ProfileSwitchJournal,
	strictMode string,
	desired DesiredStateStore,
) error {
	// A direct-to-owner ConnectRole/ConnectAll has no source routes to encode as a
	// BypassHandover. Preserve its original journal identity until managed
	// startup proves the desired side, target readiness, Leshy invocation and
	// selected-route state under the admission fence.
	keepForRouteRecovery := journal.BypassHandover != nil || journal.StopRequest != nil ||
		isDirectOwnerConnectRoleJournal(journal)
	restorePrevious := func() error {
		if err := desired.Save(ctx, journal.PreviousDesired); err != nil {
			return fmt.Errorf("restore the previous aggregate desired state: %w", err)
		}
		if keepForRouteRecovery {
			return nil
		}
		return RemoveProfileSwitchJournal(stateDir)
	}
	commitTarget := func() error {
		if err := desired.Save(ctx, journal.TargetDesired); err != nil {
			return fmt.Errorf("commit the target aggregate desired state: %w", err)
		}
		if keepForRouteRecovery {
			return nil
		}
		return RemoveProfileSwitchJournal(stateDir)
	}
	if journal.Schema >= ProfileSwitchJournalSchema {
		if strictMode != journal.ConfiguredDefault {
			return fmt.Errorf("%s recovery: configured owner %q differs from journaled owner %q",
				journal.Operation, strictMode, journal.ConfiguredDefault)
		}
		if desired == nil {
			return fmt.Errorf("%s recovery needs durable desired state to resolve its effective-owner transition", journal.Operation)
		}
		persisted, err := desired.Load(ctx)
		if err != nil {
			if IsDesiredStateMissing(err) {
				return restorePrevious()
			}
			return fmt.Errorf("read durable desired state for configured-owner recovery: %w", err)
		}
		// An offline recovery linked to an interrupted role update is an
		// explicit operator all-off intent. If startup finds the transaction's
		// previous state still on disk, commit the target before manager restore;
		// restoring enabled flags would disagree with in-memory suppression and
		// fail the desired/default proof.
		if journal.Operation == ProfileSwitchOperation &&
			journal.Intent == ProfileSwitchIntentDisconnectAll && journal.StopRequest != nil &&
			journal.StopRequest.Intent == "all_off" &&
			journal.StopRequest.InterruptedRoleUpdate != nil {
			if !desiredStateAllOff(journal.TargetDesired) {
				return fmt.Errorf("DisconnectAll recovery target enables a role")
			}
			switch journal.Phase {
			case ProfileSwitchPrepared, ProfileSwitchBypassInProgress:
			case ProfileSwitchDesiredCommitted:
				if !journal.RolesReleased {
					return fmt.Errorf("completed DisconnectAll recovery has no durable role-release proof")
				}
			default:
				return fmt.Errorf("DisconnectAll recovery cannot resume linked role update from phase %q", journal.Phase)
			}
			if persistedDesiredStatesEqual(persisted, journal.PreviousDesired) ||
				persistedDesiredStatesEqual(persisted, journal.TargetDesired) {
				if err := commitTarget(); err != nil {
					return err
				}
				if journal.Phase == ProfileSwitchPrepared {
					// Write the route-recovery phase only after all-off intent is
					// durable. A crash between these writes replays this exact branch.
					return MarkProfileSwitchPhase(stateDir, journal.ID, ProfileSwitchBypassInProgress)
				}
				return nil
			}
			return fmt.Errorf("DisconnectAll recovery: durable desired state matches neither transaction side")
		}
		if persistedDesiredStatesEqual(persisted, journal.TargetDesired) {
			return commitTarget()
		}
		if persistedDesiredStatesEqual(persisted, journal.PreviousDesired) {
			return restorePrevious()
		}
		return fmt.Errorf("%s recovery: durable desired state matches neither transaction side", journal.Operation)
	}

	switch journal.Phase {
	case ProfileSwitchPrepared:
		if strictMode != journal.FromDefault {
			return fmt.Errorf("%s recovery: prepared phase requires source owner %q, found %q", journal.Operation, journal.FromDefault, strictMode)
		}
		return restorePrevious()
	case ProfileSwitchBypassInProgress:
		if journal.FromDefault == journal.ToDefault {
			if desired == nil {
				return fmt.Errorf("%s recovery needs durable desired state to resolve a direct-to-direct transition", journal.Operation)
			}
			persisted, err := desired.Load(ctx)
			if err != nil {
				return fmt.Errorf("read durable desired state for direct-to-direct recovery: %w", err)
			}
			if persistedDesiredStatesEqual(persisted, journal.TargetDesired) {
				return commitTarget()
			}
			if persistedDesiredStatesEqual(persisted, journal.PreviousDesired) {
				return restorePrevious()
			}
			return fmt.Errorf("%s recovery: durable desired state matches neither transaction side", journal.Operation)
		}
		if journal.Intent == ProfileSwitchIntentConnectAll || journal.Intent == ProfileSwitchIntentConnectRole {
			// The prepared desired snapshot is not an effective-owner commit.
			// Until bypass_committed is durable, a crash restores all-off even if
			// strict bypass already contains the target owner.
			return restorePrevious()
		}
		switch strictMode {
		case journal.FromDefault:
			if journal.Intent == ProfileSwitchIntentDisconnectAll && journal.BypassHandover != nil &&
				journal.BypassHandover.TargetKind == routing.HandoverTargetDirect &&
				journal.BypassHandover.Outcome == BypassHandoverOutcomeDirectDrained {
				// The route subphase removed its parks before the strict direct
				// policy committed. Keep the external journal so startup route
				// recovery can rebuild exact protection and restore the source.
				keepForRouteRecovery = true
			}
			return restorePrevious()
		case journal.ToDefault:
			return commitTarget()
		default:
			return fmt.Errorf("%s recovery: strict owner %q is neither source %q nor target %q",
				journal.Operation, strictMode, journal.FromDefault, journal.ToDefault)
		}
	case ProfileSwitchBypassCommitted, ProfileSwitchDesiredCommitted:
		if strictMode != journal.ToDefault {
			return fmt.Errorf("%s recovery: phase %q requires committed owner %q, found %q",
				journal.Operation, journal.Phase, journal.ToDefault, strictMode)
		}
		return commitTarget()
	default:
		return fmt.Errorf("%s recovery: unknown phase %q", journal.Operation, journal.Phase)
	}
}

func persistedDesiredStatesEqual(left, right PersistedDesiredState) bool {
	if left.ActiveProfile == "" {
		left.ActiveProfile = "default"
	}
	if right.ActiveProfile == "" {
		right.ActiveProfile = "default"
	}
	if left.ActiveProfile != right.ActiveProfile || len(left.Roles) != len(right.Roles) {
		return false
	}
	for role, enabled := range left.Roles {
		if right.Roles[role] != enabled {
			return false
		}
	}
	return true
}

// allOffDurableDesiredReconciled repairs a durable desired state that lacks
// roles a startup promotion added after it was written. The all-off drain
// still holds for them when every role the durable state names matches the
// in-memory one and every extra in-memory role is disabled; the repaired
// state is the in-memory one. A core that once promoted a staged add without
// this entry could not start again at all (R8A, W6.7 row 12, 2026-12-12).
func allOffDurableDesiredReconciled(durable, desired PersistedDesiredState) (PersistedDesiredState, bool) {
	repaired := clonePersistedDesiredState(desired)
	if repaired.ActiveProfile == "" {
		repaired.ActiveProfile = "default"
	}
	durableProfile := durable.ActiveProfile
	if durableProfile == "" {
		durableProfile = "default"
	}
	if durableProfile != repaired.ActiveProfile {
		return durable, false
	}
	for role, enabled := range durable.Roles {
		if desired.Roles[role] != enabled {
			return durable, false
		}
	}
	for role, enabled := range desired.Roles {
		if _, present := durable.Roles[role]; !present && enabled {
			return durable, false
		}
	}
	return repaired, true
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
	if journal.Schema >= ProfileSwitchJournalSchema && journal.Intent != "" && journal.ConfiguredDefault != config.BypassDirect {
		if _, known := roles[journal.ConfiguredDefault]; !known {
			return fmt.Errorf("profile-switch recovery: configured owner %q is not a configured role", journal.ConfiguredDefault)
		}
		if !profiles[journal.FromProfile][journal.ConfiguredDefault] {
			return fmt.Errorf("profile-switch recovery: configured owner %q does not belong to profile %q", journal.ConfiguredDefault, journal.FromProfile)
		}
	}
	if journal.Intent == ProfileSwitchIntentConnectRole {
		role := ""
		for name, enabled := range journal.TargetDesired.Roles {
			if !enabled {
				continue
			}
			if role != "" {
				return fmt.Errorf("profile-switch recovery: connect-role target enables multiple roles")
			}
			role = name
		}
		if role == "" || role != journal.ToDefault || !profiles[journal.FromProfile][role] {
			return fmt.Errorf("profile-switch recovery: connect-role target is not its profile's saved default owner")
		}
		defaults, err := config.ReadProfileDefaults(configDir)
		if err != nil {
			return fmt.Errorf("profile-switch recovery: read saved profile defaults: %w", err)
		}
		preference := defaults.Profiles[journal.FromProfile]
		if preference == "" {
			preference = config.BypassDirect
		}
		if preference != role {
			return fmt.Errorf("profile-switch recovery: connect-role target %q differs from saved default %q", role, preference)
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
