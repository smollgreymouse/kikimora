package control

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
	"github.com/smollgreymouse/kikimora/toad/internal/lockfile"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

// startupModeRecovery holds the current durable side and the uncommitted target
// of a mode journal while startup replays lifecycle and desired state. The
// target is never installed as startupCommitted until its config digest and
// marker/generation transaction have both been verified.
type startupModeRecovery struct {
	transition     ManagedLeshyTransition
	decision       transitionRecoveryDecision
	current        committedManagedState
	observedMarker *managedModeMarker
	markerObserved bool
	desired        PersistedDesiredState
	rendered       []byte
	prepared       bool
}

// The K17 schema2 activation transaction (Production Plan D3-D7).
//
// Enable and disable are the only two ways the installation changes managed
// mode. Both run under the shared Leshy writer lock, record every durable step
// in the core-owned journal first, and leave a recovery-able record if they
// stop halfway. The runtime never infers a mode from whichever of
// config/marker happens to exist.

// RequiredManagedLeshyCapabilities is the exact capability set a v2 activation
// needs from the installed Leshy (08D1 §31.26). A v1-only Leshy is rejected:
// without the privileged credential and the v2 fence the core cannot own the
// FIB safely.
var RequiredManagedLeshyCapabilities = []string{
	"af_unix_control",
	"managed_selected_routes_v2",
	"privileged_control_auth_v1",
}

// ValidateManagedLeshyCapabilities reports the first missing capability.
func ValidateManagedLeshyCapabilities(capabilities []string) error {
	present := make(map[string]bool, len(capabilities))
	for _, capability := range capabilities {
		present[capability] = true
	}
	for _, required := range RequiredManagedLeshyCapabilities {
		if !present[required] {
			return fmt.Errorf("installed Leshy does not advertise %q; managed mode requires %v", required, RequiredManagedLeshyCapabilities)
		}
	}
	return nil
}

// ManagedLeshyModeStatus is the read-only view of the committed mode.
type ManagedLeshyModeStatus struct {
	Mode                    string `json:"mode"`
	Socket                  string `json:"socket,omitempty"`
	Generation              uint64 `json:"generation"`
	ActivationIDFingerprint string `json:"activation_id_fingerprint,omitempty"`
	Transition              string `json:"transition,omitempty"`
	// TransitionIDFingerprint is the short hash of the in-flight transition
	// id (D9 §9.2). Never the full id, never a token.
	TransitionIDFingerprint string `json:"mode_transition_id_fingerprint,omitempty"`
}

// ManagedLeshyMode returns the committed mode without touching the kernel.
// It reports the applied in-memory state only: before StartupManagedAuthority
// completes there is no applied state, and a deferred install must not
// resurrect a pre-recovery marker snapshot (packet §5.1).
func (m *Manager) ManagedLeshyMode() ManagedLeshyModeStatus {
	m.mu.Lock()
	socket := m.managedSocket
	generation := m.modeGeneration
	activationID := m.managedActivationID
	transitionInFlight := m.modeTransitionInFlight
	transitionPhase := m.modeTransitionPhase
	transitionFingerprint := m.modeTransitionIDFingerprint
	m.mu.Unlock()
	status := ManagedLeshyModeStatus{Mode: string(ManagedLeshyLocal), Generation: generation}
	if socket != "" {
		status.Mode = string(ManagedLeshyManaged)
		status.Socket = socket
		status.ActivationIDFingerprint = activationIDFingerprint(activationID)
	}
	if transitionInFlight {
		// D9 §9.2: the live gate is the phase authority; the fingerprint
		// survives until the journal is durably removed.
		if transitionPhase == "" {
			transitionPhase = string(ManagedTransitionPrepared)
		}
		status.Transition = transitionPhase
		status.TransitionIDFingerprint = transitionFingerprint
	} else if m.stateDir != "" {
		if transition, found, err := ReadTransitionJournal(m.stateDir); err == nil && found {
			status.Transition = string(transition.Phase)
		} else {
			// PC8C (2026-11-17 post-X1 audit): the roadmap contract renders
			// "none" when no journal is active — the status field must agree
			// with the snapshot's mode_transition instead of an empty string.
			status.Transition = "none"
		}
	}
	return status
}

func (m *Manager) leshyConfigFile() string {
	if m.leshyConfigPath != "" {
		return m.leshyConfigPath
	}
	return config.DefaultLeshyConfigPath()
}

func (m *Manager) writerLockFile() string {
	if m.writerLockPath != "" {
		return m.writerLockPath
	}
	return config.LeshyWriterLockPath()
}

// managedZoneNamesStrict returns the canonical zone set a mode transaction
// records, or an error when the role configuration cannot own one (P0-D2):
// every non-empty managed zone must map to exactly one role. An ambiguous
// role mapping is a precondition failure, never something to deduplicate
// away — a silently deduplicated journal could let a failed Enable recover
// into a committed but unusable managed activation.
func (m *Manager) managedZoneNamesStrict() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	owners := make(map[string]string, len(m.roles))
	zones := make([]string, 0, len(m.roles))
	for name, role := range m.roles {
		if role.cfg == nil {
			continue
		}
		zone := role.cfg.EffectiveEndpointPolicy().Zone
		if zone == "" {
			continue
		}
		if owner, exists := owners[zone]; exists {
			return nil, fmt.Errorf(
				"managed zone %q is claimed by roles %q and %q; a managed zone must map to exactly one role",
				zone, owner, name)
		}
		owners[zone] = name
		zones = append(zones, zone)
	}
	sort.Strings(zones)
	return zones, nil
}

// EnableManagedLeshy performs the schema2 Local -> Managed transaction. It
// enters policyMu before its writer-lock transaction (AUD2B, 2026-11-16
// post-e7ec9c2 audit §3.5): the generated-config rewrite shares one policy
// transaction with the bypass/list/IPv6 writers, and the lock order is fixed
// policyMu -> mode writer lock -> m.mu.
func (m *Manager) EnableManagedLeshy(socket, authFile string, capabilities []string) (ManagedLeshyModeStatus, error) {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectPolicyMutationLocked("enable managed Leshy mode", ""); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	if socket == "" {
		return ManagedLeshyModeStatus{}, fmt.Errorf("managed mode requires the kikimora_socket path")
	}
	if m.stateDir == "" {
		return ManagedLeshyModeStatus{}, fmt.Errorf("managed activation requires the core state directory")
	}
	if err := ValidateManagedLeshyCapabilities(capabilities); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	wantAuth := PrivilegedAuthKeyPath(m.stateDir)
	if authFile != "" && authFile != wantAuth {
		return ManagedLeshyModeStatus{}, fmt.Errorf("kikimora_auth_file %q does not match the core credential %q", authFile, wantAuth)
	}

	lock, err := lockfile.Acquire(m.writerLockFile())
	if err != nil {
		return ManagedLeshyModeStatus{}, fmt.Errorf("the Leshy writer lock is busy (stop Leshy before changing the mode): %w", err)
	}
	defer lock.Close()

	// D7R §7.1/§7.2: the gate is armed right after the lock, and the strict
	// Enable preconditions run before anything durable is mutated. An Enable
	// while already Managed refuses with zero config/marker/generation
	// mutation (P0-11).
	m.activateModeTransitionGate()
	defer m.settleModeTransitionGate()

	if _, found, err := ReadTransitionJournal(m.stateDir); err != nil {
		return ManagedLeshyModeStatus{}, err
	} else if found {
		return ManagedLeshyModeStatus{}, fmt.Errorf("a mode transition journal already exists; recover it before a new transition")
	}
	if _, found, err := m.readManagedMarkerFile(); err != nil {
		return ManagedLeshyModeStatus{}, err
	} else if found {
		return ManagedLeshyModeStatus{}, fmt.Errorf("managed mode is already committed; disable it before a new enable")
	}
	from, err := ReadCommittedModeGeneration(m.stateDir)
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	if from == ^uint64(0) {
		return ManagedLeshyModeStatus{}, fmt.Errorf("mode generation overflow: committed generation is MaxUint64")
	}
	to := from + 1
	activationID, err := NewActivationID()
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	path := m.leshyConfigFile()
	zoneNames, err := m.managedZoneNamesStrict()
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	if err := m.requireNoSelectedCheckpoints(zoneNames); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	// The explicit policy renderer (AUD2 §3.6): the Enable target is passed
	// in, never staged through live Manager fields.
	rendered, err := m.renderLeshyConfigForTarget(&leshyModeTarget{
		Mode:           ManagedLeshyManaged,
		Socket:         socket,
		ActivationID:   activationID,
		ModeGeneration: to,
	})
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	digest, err := configDigestV2(rendered)
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	transition, err := NewManagedLeshyTransition(ManagedLeshyLocal, ManagedLeshyManaged, socket, "", activationID, from, zoneNames, digest)
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	m.setModeTransitionProgress(transition)
	managedModeFailpoint("enable", "before_journal")
	if err := WriteTransitionJournal(m.stateDir, *transition); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("enable", "after_prepared")

	if err := fsutil.WriteAtomicFile(path, rendered, 0o644); err != nil {
		return ManagedLeshyModeStatus{}, fmt.Errorf("write managed Leshy config: %w", err)
	}
	managedModeFailpoint("enable", "after_config_write")
	if err := verifyConfigDigest(path, digest); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	transition.Phase = ManagedTransitionConfigWritten
	m.setModeTransitionProgress(transition)
	if err := WriteTransitionJournal(m.stateDir, *transition); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("enable", "after_config_written")

	if err := m.writeManagedMarker(socket, zoneNames, activationID, to); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("enable", "after_marker_operation")
	transition.Phase = ManagedTransitionMarkerWritten
	m.setModeTransitionProgress(transition)
	if err := WriteTransitionJournal(m.stateDir, *transition); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("enable", "after_marker_written")

	m.mu.Lock()
	m.managedSocket = socket
	m.managedActivationID = activationID
	m.modeGeneration = to
	m.activationIDFingerprint = activationIDFingerprint(activationID)
	for name, role := range m.roles {
		if role.cfg == nil {
			continue
		}
		if zone := role.cfg.EffectiveEndpointPolicy().Zone; zone != "" {
			m.managedSelectedRoles[name] = true
		}
	}
	m.mu.Unlock()
	managedModeFailpoint("enable", "after_apply")

	if err := WriteCommittedModeGeneration(m.stateDir, to); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("enable", "after_generation_commit")
	managedModeFailpoint("enable", "before_journal_delete")

	if err := RemoveTransitionJournal(m.stateDir); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	// Publish the descriptor for the transaction we just durably committed.
	// Role creation consults startupCommitted to decide whether it must stage
	// an addition for the next Core start or update the live Leshy policy.
	// Leaving the startup snapshot at Local here would route the first live
	// managed-mode import through the synchronous service-reload path.
	m.mu.Lock()
	m.startupCommitted = committedManagedState{
		Generation: to,
		Managed:    true,
		Marker: &managedModeMarker{
			Schema:         managedModeMarkerSchema,
			Socket:         socket,
			CoreVersion:    BuildVersion,
			ManagedZones:   append([]string{}, zoneNames...),
			ActivationID:   activationID,
			ModeGeneration: to,
		},
	}
	m.mu.Unlock()
	return m.ManagedLeshyMode(), nil
}

// DisableManagedLeshy performs the schema2 Managed -> Local transaction. It
// enters policyMu before its writer-lock transaction (AUD2B §3.5).
func (m *Manager) DisableManagedLeshy(authFile string) (ManagedLeshyModeStatus, error) {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectPolicyMutationLocked("disable managed Leshy mode", ""); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	if m.stateDir == "" {
		return ManagedLeshyModeStatus{}, fmt.Errorf("managed mode requires the core state directory")
	}
	wantAuth := PrivilegedAuthKeyPath(m.stateDir)
	if authFile != "" && authFile != wantAuth {
		return ManagedLeshyModeStatus{}, fmt.Errorf("kikimora_auth_file %q does not match the core credential %q", authFile, wantAuth)
	}

	lock, err := lockfile.Acquire(m.writerLockFile())
	if err != nil {
		return ManagedLeshyModeStatus{}, fmt.Errorf("the Leshy writer lock is busy (stop Leshy before changing the mode): %w", err)
	}
	defer lock.Close()

	// D7R §7.1/§7.3: the gate is armed after the lock; the final precondition
	// check runs while it is active. Only then may the Disable journal be
	// created.
	m.activateModeTransitionGate()
	defer m.settleModeTransitionGate()

	if _, found, err := ReadTransitionJournal(m.stateDir); err != nil {
		return ManagedLeshyModeStatus{}, err
	} else if found {
		return ManagedLeshyModeStatus{}, fmt.Errorf("a mode transition journal already exists; recover it before a new transition")
	}
	if err := m.disablePreconditions(); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	// The committed descriptor must be Managed, and the durable marker must
	// equal it: a Disable without a marker is an explicit refusal (P0-11).
	marker, found, err := m.readManagedMarkerFile()
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	if !found {
		return ManagedLeshyModeStatus{}, fmt.Errorf("managed mode is not committed; there is nothing to disable")
	}
	from, err := ReadCommittedModeGeneration(m.stateDir)
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	if from == ^uint64(0) {
		return ManagedLeshyModeStatus{}, fmt.Errorf("mode generation overflow: committed generation is MaxUint64")
	}
	if marker.ModeGeneration != from {
		return ManagedLeshyModeStatus{}, fmt.Errorf(
			"the managed marker generation %d does not equal the committed generation %d", marker.ModeGeneration, from)
	}
	m.mu.Lock()
	if m.managedActivationID != marker.ActivationID || m.managedSocket != marker.Socket {
		m.mu.Unlock()
		return ManagedLeshyModeStatus{}, fmt.Errorf("the applied managed state does not match the committed marker")
	}
	fromActivation := marker.ActivationID
	socket := marker.Socket
	m.mu.Unlock()
	to := from + 1
	path := m.leshyConfigFile()
	// The From-zone set is the COMMITTED marker's zone list (P0-D2): the
	// transaction must not re-derive a different set from mutable role
	// config while the marker is the authority being retired.
	zoneNames := append([]string(nil), marker.ManagedZones...)
	// The explicit policy renderer (AUD2 §3.6): the local target strips every
	// managed field without touching live Manager mode fields.
	rendered, err := m.renderLeshyConfigForTarget(&leshyModeTarget{Mode: ManagedLeshyLocal})
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	digest, err := configDigestV2(rendered)
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	transition, err := NewManagedLeshyTransition(ManagedLeshyManaged, ManagedLeshyLocal, socket, fromActivation, "", from, zoneNames, digest)
	if err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	m.setModeTransitionProgress(transition)
	managedModeFailpoint("disable", "before_journal")
	if err := WriteTransitionJournal(m.stateDir, *transition); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("disable", "after_prepared")

	if err := fsutil.WriteAtomicFile(path, rendered, 0o644); err != nil {
		return ManagedLeshyModeStatus{}, fmt.Errorf("write local Leshy config: %w", err)
	}
	managedModeFailpoint("disable", "after_config_write")
	if err := verifyConfigDigest(path, digest); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	transition.Phase = ManagedTransitionConfigWritten
	m.setModeTransitionProgress(transition)
	if err := WriteTransitionJournal(m.stateDir, *transition); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("disable", "after_config_written")

	if err := m.clearManagedMarker(); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	// D7R §6.4: the local target removes the now-empty current-activation
	// checkpoints after the marker operation is durable and before the target
	// generation is committed. A non-empty checkpoint fails the transaction
	// closed with the journal still in place.
	if err := m.drainEmptySelectedCheckpoints(transition); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("disable", "after_marker_operation")
	transition.Phase = ManagedTransitionMarkerWritten
	m.setModeTransitionProgress(transition)
	if err := WriteTransitionJournal(m.stateDir, *transition); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("disable", "after_marker_written")

	m.mu.Lock()
	m.managedSocket = ""
	m.managedActivationID = ""
	m.modeGeneration = to
	m.activationIDFingerprint = ""
	for name := range m.managedSelectedRoles {
		m.managedSelectedRoles[name] = false
	}
	m.mu.Unlock()
	managedModeFailpoint("disable", "after_apply")

	if err := WriteCommittedModeGeneration(m.stateDir, to); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	managedModeFailpoint("disable", "after_generation_commit")
	managedModeFailpoint("disable", "before_journal_delete")

	if err := RemoveTransitionJournal(m.stateDir); err != nil {
		return ManagedLeshyModeStatus{}, err
	}
	// Keep runtime decisions aligned with the committed marker/generation
	// pair. In particular, role creation after a live disable must use the
	// local live-update path rather than staging an addition for a mode that
	// no longer exists.
	m.mu.Lock()
	m.startupCommitted = committedManagedState{Generation: to}
	m.mu.Unlock()
	return m.ManagedLeshyMode(), nil
}

// disablePreconditions refuses a rollback while the managed writer is still in
// use: every role must be stopped, no parked prefix may exist, no recovery may
// be in flight, and the selected registry must be fully drained — no record,
// no park transaction, no in-flight mutation (D7R §7.3).
func (m *Manager) disablePreconditions() error {
	snapshot := m.Snapshot()
	for _, role := range snapshot.Roles {
		switch role.State {
		case "Stopped", "Disconnected", "Failed":
		default:
			return fmt.Errorf("role %q is still %s; stop every role before disabling managed mode", role.ID, role.State)
		}
		if role.Parking.Active || role.Parking.Count > 0 {
			return fmt.Errorf("role %q still has parked prefixes", role.ID)
		}
		if role.Recovery.Step != "" {
			return fmt.Errorf("role %q has a recovery transaction in flight", role.ID)
		}
	}
	// The parent contract: the selected registry is empty, Park is nil for
	// every record and selected inFlight is 0 for every managed role before
	// Managed -> Local.
	if m.selectedRoutes != nil {
		m.mu.Lock()
		managed := make([]string, 0, len(m.managedSelectedRoles))
		for name, on := range m.managedSelectedRoles {
			if on {
				managed = append(managed, name)
			}
		}
		m.mu.Unlock()
		for _, role := range managed {
			if err := m.selectedRoutes.selectedDrainViolation(role); err != nil {
				return err
			}
		}
	}
	return nil
}

// drainEmptySelectedCheckpoints enforces the D7R §6.4/§6.5 local-target
// cleanup: every selected-routes.json left behind by the From activation must
// be an EMPTY checkpoint fenced to exactly the journal's from-activation;
// such a file is durably removed. Missing files are fine. Non-empty ownership
// evidence, a foreign fence or a malformed file fails closed — ownership
// evidence is never discarded to satisfy a rollback.
func (m *Manager) drainEmptySelectedCheckpoints(transition *ManagedLeshyTransition) error {
	if transition.To != ManagedLeshyLocal || m.selectedRoutes == nil {
		return nil
	}
	m.mu.Lock()
	roles := make([]string, 0, len(m.roles))
	for name, r := range m.roles {
		if r.cfg == nil {
			continue
		}
		zone := r.cfg.EffectiveEndpointPolicy().Zone
		for _, managed := range transition.Zones {
			if zone != "" && zone == managed {
				roles = append(roles, name)
				break
			}
		}
	}
	m.mu.Unlock()
	for _, role := range roles {
		dir, ok := m.selectedRoutes.stateDir(role)
		if !ok || dir == "" {
			continue
		}
		path := filepath.Join(dir, "selected-routes.json")
		checkpoint, err := routing.ReadSelectedRoutesCheckpoint(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("drain the local target: managed checkpoint %s for role %q: %w", path, role, err)
		}
		if checkpoint.ActivationID != transition.FromActivationID || checkpoint.ModeGeneration != transition.FromGeneration {
			return fmt.Errorf(
				"drain the local target: checkpoint %s is fenced to activation %s generation %d, not the journal's from-activation %s generation %d",
				path, checkpoint.ActivationID, checkpoint.ModeGeneration,
				transition.FromActivationID, transition.FromGeneration)
		}
		if len(checkpoint.Entries) != 0 {
			return fmt.Errorf(
				"drain the local target: checkpoint %s still owns %d selected entries; refusing the rollback",
				path, len(checkpoint.Entries))
		}
		if err := fsutil.RemoveDurable(path); err != nil {
			return fmt.Errorf("drain the local target: remove %s: %w", path, err)
		}
	}
	return nil
}

// The live mode-transition gate (D7R §7.1). The gate is armed after the
// shared writer lock is acquired and before the first durable transition
// mutation; every route mutation API denies while it is active. It clears
// only when the attempt finished with no journal on disk — failed before
// journal creation, or the committed transaction removed the journal. An
// error after journal creation leaves the gate armed: the core stays
// fail-closed and requires recovery (P0-9).

// activateModeTransitionGate arms the gate in the prepared phase.
func (m *Manager) activateModeTransitionGate() {
	m.mu.Lock()
	m.modeTransitionInFlight = true
	m.modeTransitionPhase = string(ManagedTransitionPrepared)
	m.modeTransitionIDFingerprint = ""
	m.mu.Unlock()
}

// setModeTransitionProgress records the journal phase and the transition id
// fingerprint while the transaction advances.
func (m *Manager) setModeTransitionProgress(transition *ManagedLeshyTransition) {
	m.mu.Lock()
	m.modeTransitionPhase = string(transition.Phase)
	m.modeTransitionIDFingerprint = transitionIDFingerprint(transition.ID)
	m.mu.Unlock()
}

// settleModeTransitionGate clears the gate exactly when no journal exists on
// disk. A journal read error or a surviving journal keeps it armed.
func (m *Manager) settleModeTransitionGate() {
	if m.stateDir == "" {
		return
	}
	_, found, err := ReadTransitionJournal(m.stateDir)
	if err != nil || found {
		return
	}
	m.mu.Lock()
	m.modeTransitionInFlight = false
	m.modeTransitionPhase = ""
	m.modeTransitionIDFingerprint = ""
	m.mu.Unlock()
}

// modeTransitionGateActive reports the live gate for the route mutation
// APIs (§7.1).
func (m *Manager) modeTransitionGateActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.modeTransitionInFlight
}

// transitionIDFingerprint renders the diagnostics-safe transition identity
// (D9 §9.2): the first 12 hex characters of SHA-256(transition.ID).
func transitionIDFingerprint(id string) string {
	if id == "" {
		return ""
	}
	return sha256Hex([]byte(id))[:12]
}

// requireNoSelectedCheckpoints denies an Enable while a selected checkpoint
// file from an earlier activation survives (§7.2): ownership evidence from a
// previous managed era must be resolved before a new activation is journaled.
func (m *Manager) requireNoSelectedCheckpoints(zones []string) error {
	if m.selectedRoutes == nil {
		return nil
	}
	m.mu.Lock()
	roles := make([]string, 0, len(m.roles))
	for name, r := range m.roles {
		if r.cfg == nil {
			continue
		}
		zone := r.cfg.EffectiveEndpointPolicy().Zone
		for _, managed := range zones {
			if zone != "" && zone == managed {
				roles = append(roles, name)
				break
			}
		}
	}
	m.mu.Unlock()
	for _, role := range roles {
		dir, ok := m.selectedRoutes.stateDir(role)
		if !ok || dir == "" {
			continue
		}
		path := filepath.Join(dir, "selected-routes.json")
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf(
				"role %q still has a selected-routes checkpoint %s from an earlier activation; recover or drain it before enabling managed mode",
				role, path)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("stat %s: %w", path, err)
		}
	}
	return nil
}

// verifyConfigDigest proves the durable file carries exactly the bytes the
// journal recorded.
func verifyConfigDigest(path, digest string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read back the generated Leshy config: %w", err)
	}
	got, err := configDigestV2(data)
	if err != nil {
		return fmt.Errorf("digest the generated Leshy config: %w", err)
	}
	if got != digest {
		return fmt.Errorf("generated Leshy config digest %s does not match the journaled %s", got, digest)
	}
	return nil
}

// RecoverManagedModeTransition rolls a journaled mode transition forward
// (Production Plan D7). Startup calls it before the manager restores the
// committed mode; there is no inference from timestamps and no guess at a
// rollback: the journal names the target, the committed counter decides
// whether the target still has to be applied or only verified. It enters
// policyMu before its writer-lock transaction (AUD2B §3.5).
func (m *Manager) RecoverManagedModeTransition() (bool, error) {
	if m.stateDir == "" {
		return false, nil
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	transition, found, err := ReadTransitionJournal(m.stateDir)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	lock, err := lockfile.Acquire(m.writerLockFile())
	if err != nil {
		return true, fmt.Errorf("recover the leshy-mode transition: the writer lock is busy: %w", err)
	}
	defer lock.Close()

	path := m.leshyConfigFile()
	if transition.Schema == 1 {
		// An installed pre-R1 core left a byte-digest journal. Prove its
		// relation to the durable config, then durably rewrite it under the
		// current schema before recovery decides roll-forward/verify.
		transition, err = m.upgradeLegacyTransitionJournal(path, transition)
		if err != nil {
			return true, err
		}
	}

	committed, err := ReadCommittedModeGeneration(m.stateDir)
	if err != nil {
		return true, err
	}
	decision, err := planTransitionRecovery(committed, transition)
	if err != nil {
		return true, err
	}
	switch decision {
	case transitionRecoveryRollForward:
		if err := m.rollForwardTransition(path, transition); err != nil {
			return true, err
		}
	case transitionRecoveryVerifyAndClean:
		if err := m.verifyTransitionTarget(path, transition); err != nil {
			return true, err
		}
	}
	if err := RemoveTransitionJournal(m.stateDir); err != nil {
		return true, err
	}
	// D7R §7.1: the recovery durably removed the journal — the live gate may
	// clear. On the production startup path the fresh manager carries no
	// gate; this settles a live-core recovery.
	m.settleModeTransitionGate()
	return true, nil
}

// beginStartupModeTransitionRecovery retains a found journal until startup has
// restored lifecycle and selected the exact durable desired snapshot. It reads
// only the currently committed generation/marker side; the journal target is
// a candidate, not published authority.
func (m *Manager) beginStartupModeTransitionRecovery() (committedManagedState, bool, error) {
	if m.stateDir == "" {
		return committedManagedState{}, false, nil
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	transition, found, err := ReadTransitionJournal(m.stateDir)
	if err != nil {
		return committedManagedState{}, false, err
	}
	if !found {
		return committedManagedState{}, false, nil
	}
	committed, err := ReadCommittedModeGeneration(m.stateDir)
	if err != nil {
		return committedManagedState{}, false, err
	}
	decision, err := planTransitionRecovery(committed, transition)
	if err != nil {
		return committedManagedState{}, false, err
	}
	var current committedManagedState
	var observedMarker *managedModeMarker
	markerObserved := transition.Schema == managedLeshyTransitionSchema
	if markerObserved {
		current, observedMarker, err = m.loadStartupTransitionState(transition, decision, committed)
	} else {
		current, err = m.loadCommittedManagedStateDescriptor()
	}
	if err != nil {
		return committedManagedState{}, false, err
	}
	if err := validateStartupTransitionSide(transition, decision, current); err != nil {
		return committedManagedState{}, false, err
	}
	copy := *transition
	copy.Zones = append([]string(nil), transition.Zones...)
	pending := &startupModeRecovery{
		transition: copy, decision: decision, current: current,
		observedMarker: cloneManagedModeMarker(observedMarker), markerObserved: markerObserved,
	}
	m.mu.Lock()
	m.startupModeRecovery = pending
	m.modeTransitionInFlight = true
	m.modeTransitionPhase = string(transition.Phase)
	m.modeTransitionIDFingerprint = transitionIDFingerprint(transition.ID)
	m.mu.Unlock()
	return current, true, nil
}

// loadStartupTransitionState is deliberately narrower than
// loadCommittedManagedStateDescriptor. It permits a schema2 journal to explain
// the marker side of an interrupted transition while keeping the committed
// generation authoritative. Ordinary committed-state loads remain strict.
func (m *Manager) loadStartupTransitionState(
	transition *ManagedLeshyTransition,
	decision transitionRecoveryDecision,
	committed uint64,
) (committedManagedState, *managedModeMarker, error) {
	if transition == nil || transition.Schema != managedLeshyTransitionSchema {
		return committedManagedState{}, nil, fmt.Errorf("startup mode recovery requires a schema2 transition")
	}
	marker, found, err := m.readManagedMarkerFile()
	if err != nil {
		return committedManagedState{}, nil, err
	}
	sourceMatch := transitionMarkerMatchesSide(
		transition, transition.From, transition.FromActivationID, transition.FromGeneration, marker, found)
	targetMatch := transitionMarkerMatchesSide(
		transition, transition.To, transition.ToActivationID, transition.ToGeneration, marker, found)

	switch decision {
	case transitionRecoveryRollForward:
		if committed != transition.FromGeneration {
			return committedManagedState{}, nil, fmt.Errorf("startup mode recovery source generation %d does not match committed counter %d", transition.FromGeneration, committed)
		}
		allowed := false
		switch transition.Phase {
		case ManagedTransitionPrepared:
			allowed = sourceMatch
		case ManagedTransitionConfigWritten:
			allowed = sourceMatch || targetMatch
		case ManagedTransitionMarkerWritten:
			allowed = targetMatch
		}
		if !allowed {
			return committedManagedState{}, nil, fmt.Errorf("startup mode recovery marker does not match a permitted journal side for phase %q", transition.Phase)
		}
		// The counter still names From even when the marker operation already
		// reached To. Preserve the source descriptor for checkpoint restoration;
		// a removed managed marker is reconstructed from the journal identity.
		state := transitionSideDescriptor(
			transition.From, transition.FromGeneration, transition.FromActivationID,
			transition, marker, sourceMatch)
		return state, cloneManagedModeMarker(marker), nil
	case transitionRecoveryVerifyAndClean:
		if committed != transition.ToGeneration {
			return committedManagedState{}, nil, fmt.Errorf("startup mode recovery target generation %d does not match committed counter %d", transition.ToGeneration, committed)
		}
		if transition.Phase != ManagedTransitionMarkerWritten || !targetMatch {
			return committedManagedState{}, nil, fmt.Errorf("startup mode recovery committed target does not match the journal marker side")
		}
		state := transitionSideDescriptor(
			transition.To, transition.ToGeneration, transition.ToActivationID,
			transition, marker, true)
		return state, cloneManagedModeMarker(marker), nil
	default:
		return committedManagedState{}, nil, fmt.Errorf("startup mode recovery has an unknown journal decision")
	}
}

func transitionMarkerMatchesSide(
	transition *ManagedLeshyTransition,
	mode ManagedLeshyMode,
	activationID string,
	generation uint64,
	marker *managedModeMarker,
	found bool,
) bool {
	if mode == ManagedLeshyLocal {
		return !found && marker == nil
	}
	return found && marker != nil && marker.Schema == managedModeMarkerSchema &&
		marker.Socket == transition.Socket && equalZoneSets(marker.ManagedZones, transition.Zones) &&
		marker.ActivationID == activationID && marker.ModeGeneration == generation
}

func transitionSideDescriptor(
	mode ManagedLeshyMode,
	generation uint64,
	activationID string,
	transition *ManagedLeshyTransition,
	marker *managedModeMarker,
	markerMatches bool,
) committedManagedState {
	if mode == ManagedLeshyLocal {
		return committedManagedState{Generation: generation}
	}
	if !markerMatches || marker == nil {
		marker = &managedModeMarker{
			Schema: managedModeMarkerSchema, Socket: transition.Socket,
			ManagedZones: append([]string(nil), transition.Zones...),
			ActivationID: activationID, ModeGeneration: generation,
		}
	} else {
		marker = cloneManagedModeMarker(marker)
	}
	return committedManagedState{Generation: generation, Managed: true, Marker: marker}
}

func cloneManagedModeMarker(marker *managedModeMarker) *managedModeMarker {
	if marker == nil {
		return nil
	}
	copy := *marker
	copy.ManagedZones = append([]string(nil), marker.ManagedZones...)
	return &copy
}

func sameObservedManagedMarker(left, right *managedModeMarker) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Schema == right.Schema && left.Socket == right.Socket && left.CoreVersion == right.CoreVersion &&
		left.ActivationID == right.ActivationID && left.ModeGeneration == right.ModeGeneration &&
		equalZoneSets(left.ManagedZones, right.ManagedZones)
}

func validateStartupTransitionSide(transition *ManagedLeshyTransition, decision transitionRecoveryDecision, current committedManagedState) error {
	if transition == nil {
		return fmt.Errorf("startup mode recovery has no transition journal")
	}
	switch decision {
	case transitionRecoveryRollForward:
		if current.Generation != transition.FromGeneration {
			return fmt.Errorf("startup mode recovery source generation %d does not match journal generation %d", current.Generation, transition.FromGeneration)
		}
		if transition.From == ManagedLeshyManaged {
			if !current.Managed || current.Marker == nil || current.Marker.ActivationID != transition.FromActivationID {
				return fmt.Errorf("startup mode recovery cannot prove the exact committed managed source identity")
			}
		} else if current.Managed || current.Marker != nil {
			return fmt.Errorf("startup mode recovery expects a local source, but a managed marker is committed")
		}
	case transitionRecoveryVerifyAndClean:
		if current.Generation != transition.ToGeneration {
			return fmt.Errorf("startup mode recovery target generation %d does not match the journal generation %d", current.Generation, transition.ToGeneration)
		}
		if err := verifyTransitionMarker(transition, current); err != nil {
			return fmt.Errorf("startup mode recovery: %w", err)
		}
	default:
		return fmt.Errorf("startup mode recovery has an unknown journal decision")
	}
	return nil
}

func verifyTransitionMarker(transition *ManagedLeshyTransition, current committedManagedState) error {
	if transition.To == ManagedLeshyLocal {
		if current.Managed || current.Marker != nil {
			return fmt.Errorf("the committed local target still has a managed marker")
		}
		return nil
	}
	marker := current.Marker
	if !current.Managed || marker == nil {
		return fmt.Errorf("the committed managed target has no schema2 marker")
	}
	switch {
	case marker.Socket != transition.Socket:
		return fmt.Errorf("marker socket %q does not match the journal %q", marker.Socket, transition.Socket)
	case !equalZoneSets(marker.ManagedZones, transition.Zones):
		return fmt.Errorf("marker zones %v do not match the journal zones %v", marker.ManagedZones, transition.Zones)
	case marker.ActivationID != transition.ToActivationID:
		return fmt.Errorf("marker activation does not match the journal")
	case marker.ModeGeneration != transition.ToGeneration:
		return fmt.Errorf("marker generation %d does not match the journal generation %d", marker.ModeGeneration, transition.ToGeneration)
	}
	return nil
}

// PrepareStartupModeTransition proves the target config in memory against the
// durable desired snapshot selected by runServe. It does not write the config,
// marker, or generation. For all-off startup, CompleteStartupBypassDrain calls
// the finalizer only after its route/checkpoint proofs.
func (m *Manager) PrepareStartupModeTransition(desired PersistedDesiredState) error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()

	m.mu.Lock()
	pending := m.startupModeRecovery
	store := m.desiredStore
	desiredSnapshot := m.desiredRenderSnapshot
	m.mu.Unlock()
	if pending == nil {
		return nil
	}
	if desiredSnapshot == nil || !persistedDesiredStatesEqual(*desiredSnapshot, desired) {
		return fmt.Errorf("startup mode recovery desired snapshot differs from the prepared routing intent")
	}
	if store == nil {
		return fmt.Errorf("startup mode recovery has no durable desired-state store")
	}
	stored, err := store.Load(context.Background())
	if err != nil {
		if !IsDesiredStateMissing(err) || !desiredStateAllOff(desired) {
			return fmt.Errorf("read durable desired state for startup mode recovery: %w", err)
		}
	} else {
		stored = m.DesiredForStartup(stored)
		if !persistedDesiredStatesEqual(stored, desired) {
			return fmt.Errorf("startup mode recovery desired snapshot no longer matches durable desired state")
		}
	}

	transition := pending.transition
	if transition.Schema == 1 {
		upgraded, upgradeErr := m.upgradeLegacyTransitionJournal(m.leshyConfigFile(), &transition)
		if upgradeErr != nil {
			return upgradeErr
		}
		transition = *upgraded
	}
	target := &leshyModeTarget{
		Mode: transition.To, Socket: transition.Socket,
		ActivationID: transition.ToActivationID, ModeGeneration: transition.ToGeneration,
	}
	rendered, err := m.renderLeshyConfigForTarget(target)
	if err != nil {
		return fmt.Errorf("render the startup mode transition target in memory: %w", err)
	}
	digest, err := transitionConfigDigest(&transition, rendered)
	if err != nil {
		return fmt.Errorf("digest the startup mode transition target: %w", err)
	}
	if digest != transition.ConfigSHA256 {
		return fmt.Errorf("startup mode transition target digest %s does not match the journaled %s", digest, transition.ConfigSHA256)
	}

	m.mu.Lock()
	if m.startupModeRecovery == nil || m.startupModeRecovery.transition.ID != transition.ID {
		m.mu.Unlock()
		return fmt.Errorf("startup mode transition changed while its target config was rendered")
	}
	m.startupModeRecovery.transition = transition
	m.startupModeRecovery.desired = clonePersistedDesiredState(desired)
	m.startupModeRecovery.rendered = append([]byte(nil), rendered...)
	m.startupModeRecovery.prepared = true
	m.mu.Unlock()
	return nil
}

// CompleteStartupModeTransition either finalizes the retained mode journal or,
// when no journal exists, runs the ordinary strict startup config gate.
func (m *Manager) CompleteStartupModeTransition() error {
	m.mu.Lock()
	pending := m.startupModeRecovery != nil
	prepared := pending && m.startupModeRecovery.prepared
	m.mu.Unlock()
	if !pending {
		return m.VerifyStartupLeshyConfig()
	}
	if !prepared {
		return fmt.Errorf("startup mode transition config has not been proven against desired state")
	}
	return m.finalizeStartupModeTransition()
}

func (m *Manager) finalizeStartupModeTransition() error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	m.mu.Lock()
	pending := m.startupModeRecovery
	if pending == nil || !pending.prepared {
		m.mu.Unlock()
		return fmt.Errorf("startup mode transition is not prepared")
	}
	recovery := *pending
	recovery.observedMarker = cloneManagedModeMarker(pending.observedMarker)
	recovery.rendered = append([]byte(nil), pending.rendered...)
	recovery.desired = clonePersistedDesiredState(pending.desired)
	m.mu.Unlock()

	lock, err := lockfile.Acquire(m.writerLockFile())
	if err != nil {
		return fmt.Errorf("finalize the startup mode transition: the writer lock is busy: %w", err)
	}
	defer lock.Close()

	transition, found, err := ReadTransitionJournal(m.stateDir)
	if err != nil {
		return err
	}
	if !found || !sameTransitionRecoveryBinding(transition, &recovery.transition) {
		return fmt.Errorf("the startup mode transition journal changed before config publication")
	}
	committed, err := ReadCommittedModeGeneration(m.stateDir)
	if err != nil {
		return err
	}
	decision, err := planTransitionRecovery(committed, transition)
	if err != nil {
		return err
	}
	if decision != recovery.decision {
		return fmt.Errorf("the startup mode transition's committed side changed before config publication")
	}
	if err := m.verifyStartupDesiredSnapshotMatches(recovery.desired); err != nil {
		return err
	}
	var current committedManagedState
	if transition.Schema == managedLeshyTransitionSchema {
		var observedMarker *managedModeMarker
		current, observedMarker, err = m.loadStartupTransitionState(transition, decision, committed)
		if err != nil {
			return err
		}
		if recovery.markerObserved && !sameObservedManagedMarker(observedMarker, recovery.observedMarker) {
			return fmt.Errorf("the startup mode transition marker changed before config publication")
		}
	} else {
		current, err = m.loadCommittedManagedStateDescriptor()
		if err != nil {
			return err
		}
	}
	if err := validateStartupTransitionSide(transition, decision, current); err != nil {
		return err
	}
	if err := m.verifyStartupDesiredSnapshot(recovery.desired); err != nil {
		return err
	}
	target := &leshyModeTarget{
		Mode: transition.To, Socket: transition.Socket,
		ActivationID: transition.ToActivationID, ModeGeneration: transition.ToGeneration,
	}
	rendered, err := m.renderLeshyConfigForTarget(target)
	if err != nil {
		return fmt.Errorf("re-render the startup mode transition target before publication: %w", err)
	}
	digest, err := transitionConfigDigest(transition, rendered)
	if err != nil {
		return err
	}
	if digest != transition.ConfigSHA256 {
		return fmt.Errorf("startup mode transition target changed before publication: digest %s does not match the journaled %s", digest, transition.ConfigSHA256)
	}
	if err := fsutil.WriteAtomicFile(m.leshyConfigFile(), rendered, 0o644); err != nil {
		return fmt.Errorf("write the proven startup mode transition config: %w", err)
	}
	data, err := os.ReadFile(m.leshyConfigFile())
	if err != nil {
		return fmt.Errorf("read back the startup mode transition config: %w", err)
	}
	if got, err := transitionConfigDigest(transition, data); err != nil {
		return err
	} else if got != transition.ConfigSHA256 {
		return fmt.Errorf("read-back startup mode transition digest %s does not match the journaled %s", got, transition.ConfigSHA256)
	}

	if decision == transitionRecoveryRollForward {
		if err := m.commitStartupTransitionMetadata(transition); err != nil {
			return err
		}
	}
	if err := m.verifyTransitionTarget(m.leshyConfigFile(), transition); err != nil {
		return err
	}
	targetState := transitionTargetDescriptor(transition)
	if err := m.RestoreCommittedManagedState(targetState); err != nil {
		return fmt.Errorf("restore the verified startup mode target: %w", err)
	}
	if err := RemoveTransitionJournal(m.stateDir); err != nil {
		return err
	}
	m.settleModeTransitionGate()
	state, err := m.LoadCommittedManagedState()
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.startupCommitted = state
	m.startupModeRecovery = nil
	m.mu.Unlock()
	return nil
}

func (m *Manager) verifyStartupDesiredSnapshot(expected PersistedDesiredState) error {
	m.mu.Lock()
	store := m.desiredStore
	m.mu.Unlock()
	if store == nil {
		return fmt.Errorf("startup mode recovery has no durable desired-state store")
	}
	stored, err := store.Load(context.Background())
	if err != nil {
		if IsDesiredStateMissing(err) && desiredStateAllOff(expected) {
			return nil
		}
		return fmt.Errorf("re-read durable desired state before mode config publication: %w", err)
	}
	stored = m.DesiredForStartup(stored)
	if !persistedDesiredStatesEqual(stored, expected) {
		return fmt.Errorf("durable desired state changed before mode config publication")
	}
	return nil
}

func sameTransitionRecoveryBinding(current, expected *ManagedLeshyTransition) bool {
	return current != nil && expected != nil && current.ID == expected.ID &&
		current.Schema == expected.Schema && current.From == expected.From && current.To == expected.To &&
		current.FromActivationID == expected.FromActivationID && current.ToActivationID == expected.ToActivationID &&
		current.Socket == expected.Socket && current.FromGeneration == expected.FromGeneration &&
		current.ToGeneration == expected.ToGeneration && current.ConfigSHA256 == expected.ConfigSHA256 &&
		equalZoneSets(current.Zones, expected.Zones)
}

func transitionTargetDescriptor(transition *ManagedLeshyTransition) committedManagedState {
	if transition.To == ManagedLeshyLocal {
		return committedManagedState{Generation: transition.ToGeneration}
	}
	return committedManagedState{
		Generation: transition.ToGeneration,
		Managed:    true,
		Marker: &managedModeMarker{
			Socket: transition.Socket, ManagedZones: append([]string(nil), transition.Zones...),
			ActivationID: transition.ToActivationID, ModeGeneration: transition.ToGeneration,
		},
	}
}

func (m *Manager) commitStartupTransitionMetadata(transition *ManagedLeshyTransition) error {
	mode := transition.To
	socket, activationID := "", ""
	if mode == ManagedLeshyManaged {
		socket, activationID = transition.Socket, transition.ToActivationID
		if err := m.writeManagedMarker(socket, transition.Zones, activationID, transition.ToGeneration); err != nil {
			return err
		}
	} else {
		if err := m.clearManagedMarker(); err != nil {
			return err
		}
		if err := m.drainEmptySelectedCheckpoints(transition); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.managedSocket = socket
	m.managedActivationID = activationID
	m.modeGeneration = transition.ToGeneration
	m.mu.Unlock()
	if err := WriteCommittedModeGeneration(m.stateDir, transition.ToGeneration); err != nil {
		return err
	}
	return nil
}

func (m *Manager) verifyStartupDesiredSnapshotMatches(expected PersistedDesiredState) error {
	m.mu.Lock()
	current := m.desiredRenderSnapshot
	m.mu.Unlock()
	if current == nil || !persistedDesiredStatesEqual(*current, expected) {
		return fmt.Errorf("startup desired snapshot changed during mode recovery")
	}
	return nil
}

// upgradeLegacyTransitionJournal converts a schema-1 journal left by an
// installed pre-R1 core into the schema-2 semantic digest. It proves the old
// journal/config relation with the legacy byte digest before writing the new
// journal; an unexplained mismatch is refused (PROD3).
func (m *Manager) upgradeLegacyTransitionJournal(configPath string, legacy *ManagedLeshyTransition) (*ManagedLeshyTransition, error) {
	// PC8C §3.2 (2026-11-17 post-X1 audit): the legacy raw-digest relation is
	// PHASE-AWARE. A `prepared` journal names the FUTURE target config — the
	// durable from-config on disk is expected to differ, so no raw comparison
	// happens there. A `config_written`/`marker_written` journal CLAIMS the
	// target bytes were written: the durable config must exist and match the
	// journaled legacy digest; missing bytes are never silently accepted.
	data, err := os.ReadFile(configPath)
	dataExists := !errors.Is(err, fs.ErrNotExist)
	if err != nil && dataExists {
		return nil, fmt.Errorf("upgrade the legacy mode transition journal: read the generated config: %w", err)
	}
	switch legacy.Phase {
	case ManagedTransitionPrepared:
		// Target bytes are NOT expected on disk. Do not compare the durable
		// from-config to the journaled target digest.
		data = nil
	case ManagedTransitionConfigWritten, ManagedTransitionMarkerWritten:
		if !dataExists {
			return nil, fmt.Errorf(
				"upgrade the legacy mode transition journal: phase %q claims the target config was written, but the durable config is missing",
				legacy.Phase)
		}
		if got := configDigest(data); got != legacy.ConfigSHA256 {
			return nil, fmt.Errorf("upgrade the legacy mode transition journal: the durable config digest %s does not match the journaled %s", got, legacy.ConfigSHA256)
		}
	default:
		// An unknown phase falls back to the strict written contract.
		if !dataExists {
			return nil, fmt.Errorf("upgrade the legacy mode transition journal: unknown phase %q with no durable config", legacy.Phase)
		}
		if got := configDigest(data); got != legacy.ConfigSHA256 {
			return nil, fmt.Errorf("upgrade the legacy mode transition journal: the durable config digest %s does not match the journaled %s", got, legacy.ConfigSHA256)
		}
	}

	mode := legacy.To
	socket, activationID := "", ""
	if mode == ManagedLeshyManaged {
		socket = legacy.Socket
		activationID = legacy.ToActivationID
	}
	rendered, err := m.renderLeshyConfigForTarget(&leshyModeTarget{
		Mode:           mode,
		Socket:         socket,
		ActivationID:   activationID,
		ModeGeneration: legacy.ToGeneration,
	})
	if err != nil {
		return nil, fmt.Errorf("upgrade the legacy mode transition journal: %w", err)
	}
	renderedDigest, err := configDigestV2(rendered)
	if err != nil {
		return nil, fmt.Errorf("upgrade the legacy mode transition journal: %w", err)
	}
	if data != nil {
		// For written phases the durable bytes exist: beyond the legacy raw
		// digest they must also match the v2 semantic target (auth
		// state-root moves aside).
		durableDigest, err := configDigestV2(data)
		if err != nil {
			return nil, fmt.Errorf("upgrade the legacy mode transition journal: digest the durable config: %w", err)
		}
		if durableDigest != renderedDigest {
			return nil, fmt.Errorf("upgrade the legacy mode transition journal: the durable config differs from the journal target beyond the state root")
		}
	}

	upgraded := *legacy
	upgraded.Schema = managedLeshyTransitionSchema
	upgraded.ConfigDigestVersion = managedLeshyConfigDigestVersion
	upgraded.ConfigSHA256 = renderedDigest
	if err := WriteTransitionJournal(m.stateDir, upgraded); err != nil {
		return nil, fmt.Errorf("upgrade the legacy mode transition journal: %w", err)
	}
	return &upgraded, nil
}

// transitionConfigDigest applies the digest contract of the journal's schema.
// Schema 1 is the legacy byte digest; every live journal is schema 2.
func transitionConfigDigest(transition *ManagedLeshyTransition, data []byte) (string, error) {
	if transition.Schema == 1 {
		return configDigest(data), nil
	}
	return configDigestV2(data)
}

// rollForwardTransition applies the journal target when the generation commit
// did not happen yet. Every step is idempotent so a repeated crash converges.
func (m *Manager) rollForwardTransition(path string, transition *ManagedLeshyTransition) error {
	mode := transition.To
	socket := ""
	activationID := ""
	if mode == ManagedLeshyManaged {
		socket = transition.Socket
		activationID = transition.ToActivationID
	}
	// The caller (RecoverManagedModeTransition) already holds policyMu; the
	// public wrapper would deadlock here (AUD2B lock order).
	if err := m.regenerateLeshyConfigForModePolicyLocked(mode, socket, activationID, transition.ToGeneration); err != nil {
		return fmt.Errorf("roll the mode transition forward: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("roll the mode transition forward: read back the config: %w", err)
	}
	if got, err := transitionConfigDigest(transition, data); err != nil {
		return fmt.Errorf("roll the mode transition forward: %w", err)
	} else if got != transition.ConfigSHA256 {
		return fmt.Errorf("roll the mode transition forward: rendered digest %s does not match the journaled %s", got, transition.ConfigSHA256)
	}
	if mode == ManagedLeshyManaged {
		if err := m.writeManagedMarker(transition.Socket, transition.Zones, transition.ToActivationID, transition.ToGeneration); err != nil {
			return err
		}
	} else {
		if err := m.clearManagedMarker(); err != nil {
			return err
		}
		// D7R §6.5: the local-target recovery performs the same empty
		// checkpoint drain before the target generation is committed.
		if err := m.drainEmptySelectedCheckpoints(transition); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.managedSocket = socket
	m.managedActivationID = activationID
	m.modeGeneration = transition.ToGeneration
	m.mu.Unlock()
	if err := WriteCommittedModeGeneration(m.stateDir, transition.ToGeneration); err != nil {
		return err
	}
	return nil
}

// verifyTransitionTarget proves the durable state already matches a committed
// journal before the journal is removed. For a Managed target the marker must
// equal the journal exactly — schema, socket, managed zones, activation id and
// generation (D7R §7.4, P0-13). For a Local target the marker must be absent,
// the empty-checkpoint drain complete and the generated config local.
func (m *Manager) verifyTransitionTarget(path string, transition *ManagedLeshyTransition) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("verify the mode transition target: %w", err)
	}
	if got, err := transitionConfigDigest(transition, data); err != nil {
		return fmt.Errorf("verify the mode transition target: %w", err)
	} else if got != transition.ConfigSHA256 {
		return fmt.Errorf("verify the mode transition target: config digest %s does not match the journaled %s", got, transition.ConfigSHA256)
	}
	marker, found, err := m.readManagedMarkerFile()
	if err != nil {
		return err
	}
	if transition.To == ManagedLeshyManaged {
		if !found {
			return fmt.Errorf("verify the mode transition target: the schema2 marker is missing")
		}
		switch {
		case marker.Socket != transition.Socket:
			return fmt.Errorf("verify the mode transition target: marker socket %q does not match the journal %q", marker.Socket, transition.Socket)
		case !equalZoneSets(marker.ManagedZones, transition.Zones):
			return fmt.Errorf("verify the mode transition target: marker zones %v do not match the journal zones %v", marker.ManagedZones, transition.Zones)
		case marker.ActivationID != transition.ToActivationID:
			return fmt.Errorf("verify the mode transition target: marker activation does not match the journal")
		case marker.ModeGeneration != transition.ToGeneration:
			return fmt.Errorf("verify the mode transition target: marker generation %d does not match the journal generation %d", marker.ModeGeneration, transition.ToGeneration)
		}
	} else {
		if found {
			return fmt.Errorf("verify the mode transition target: a managed marker survived a rollback")
		}
		// The generated config must be local (D7R §7.4): the digest pins the
		// bytes, this pins the semantics.
		server, err := config.ReadLeshyServerStrict(path)
		if err != nil {
			return fmt.Errorf("verify the mode transition target: %w", err)
		}
		if server.RoutingBackend != "" || server.KikimoraSocket != "" || server.KikimoraAuthFile != "" ||
			server.KikimoraActivationID != "" || server.KikimoraModeGeneration != 0 {
			return fmt.Errorf("verify the mode transition target: the local config still carries managed-only fields")
		}
		// D7R §6.5: the committed local target requires the empty-checkpoint
		// drain to be complete before the journal may be removed.
		if err := m.drainEmptySelectedCheckpoints(transition); err != nil {
			return fmt.Errorf("verify the mode transition target: %w", err)
		}
	}
	return nil
}

// equalZoneSets compares two canonical sorted zone sets.
func equalZoneSets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// managedModeMethods are the privileged schema2 activation methods (API v4).
var managedModeMethods = map[string]bool{
	"GetManagedLeshyMode": true,
	"EnableManagedLeshy":  true,
	"DisableManagedLeshy": true,
}
