package control

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// The committed managed-mode authority (08D1 post-D7 audit §5): the runtime
// never infers the mode from whichever of config/marker happens to exist and
// never trusts a marker snapshot taken before transition recovery. The
// committed state is read fresh from disk, after the journal recovery, and
// every consumer — the auth rule, the checkpoint restore, the config gate —
// works on that one descriptor.

// committedManagedState is the immutable post-recovery committed-mode
// descriptor (packet §5.2). Managed is true exactly when a schema2 marker
// exists whose generation equals the committed counter; Marker is nil for a
// local install.
type committedManagedState struct {
	Generation uint64
	Managed    bool
	Marker     *managedModeMarker
}

// LoadCommittedManagedState performs the fresh disk read of the committed
// mode (packet §5.2). It must run only after RecoverManagedModeTransition:
//
//	assert transition journal absent
//	read committed generation
//	strict-read current marker
//
//	marker absent  -> local descriptor (generation = committed counter)
//	marker present -> require marker.ModeGeneration == committed generation
//
// No pre-recovery marker snapshot participates: a Local->Managed roll-forward
// that created a marker and a Managed->Local roll-forward that removed one are
// always seen at their post-recovery values (P0-1/P0-2).
func (m *Manager) LoadCommittedManagedState() (committedManagedState, error) {
	if m.stateDir != "" {
		if _, found, err := ReadTransitionJournal(m.stateDir); err != nil {
			return committedManagedState{}, err
		} else if found {
			return committedManagedState{}, fmt.Errorf(
				"a mode transition journal still exists; the committed mode loads only after transition recovery")
		}
	}
	return m.loadCommittedManagedStateDescriptor()
}

// loadCommittedManagedStateDescriptor reads the generation/marker pair without
// deciding whether a transition journal permits publication. Startup recovery
// uses it only to identify the currently durable side of a retained journal;
// the public LoadCommittedManagedState keeps its strict journal refusal.
func (m *Manager) loadCommittedManagedStateDescriptor() (committedManagedState, error) {
	if m.stateDir != "" {
		generation, err := ReadCommittedModeGeneration(m.stateDir)
		if err != nil {
			return committedManagedState{}, err
		}
		marker, found, err := m.readManagedMarkerFile()
		if err != nil {
			return committedManagedState{}, err
		}
		if !found {
			return committedManagedState{Generation: generation}, nil
		}
		if marker.ModeGeneration != generation {
			return committedManagedState{}, fmt.Errorf(
				"managed marker generation %d does not equal the committed generation %d; refusing the stale marker",
				marker.ModeGeneration, generation)
		}
		// readManagedMarker already validated the schema2 contract: socket,
		// 32-hex activation id, positive generation, canonical zones.
		return committedManagedState{Generation: generation, Managed: true, Marker: marker}, nil
	}
	// Development core without persistent state: no journal and no committed
	// counter exist. A marker without the counter cannot prove its generation,
	// so it fails closed instead of silently arming managed authority.
	_, found, err := m.readManagedMarkerFile()
	if err != nil {
		return committedManagedState{}, err
	}
	if found {
		return committedManagedState{}, fmt.Errorf(
			"managed marker %s exists without a core state directory; the schema2 fence cannot be verified",
			m.managedMarkerPath())
	}
	return committedManagedState{}, nil
}

// StartupManagedAuthority runs the production managed-mode startup sequence
// (packet §5.3), in order:
//
//	RecoverManagedModeTransition
//	LoadCommittedManagedState
//	EnsurePrivilegedAuthKey(state.Managed)
//	RestoreCommittedManagedState(state)
//	RegenerateAndVerifyLeshyConfig(state)
//
// The caller may proceed to the route-authority proof, the reconciler and
// Serve only after it returns nil: every earlier failure must prevent
// readiness. With an empty stateDir (development core) the sequence skips the
// persistent authority and the config gate stays best-effort at the caller.
func (m *Manager) StartupManagedAuthority(stateDir string) (committedManagedState, error) {
	// Public API mutations stay closed from the start of production startup
	// until RestoreDesiredState publishes a consistency proof.
	m.mu.Lock()
	m.desiredDefaultPolicyRequired = true
	m.mu.Unlock()
	m.SetStateDir(stateDir)
	// The runtime paths must be final from here on: deferred mode recovery and
	// the committed-state restore below use the generated Leshy config path.
	m.closeRuntimePaths()
	// PC8A §1.3: strict policy sources load before any deferred recovery. A
	// corrupt bypass.conf or role-ipv6.json fails startup closed.
	if err := m.loadRuntimePolicySources(); err != nil {
		return committedManagedState{}, fmt.Errorf("load the committed policy sources: %w", err)
	}
	state, hasModeTransition, err := m.beginStartupModeTransitionRecovery()
	if err != nil {
		return committedManagedState{}, err
	}
	if !hasModeTransition {
		state, err = m.LoadCommittedManagedState()
		if err != nil {
			return committedManagedState{}, err
		}
	}
	if stateDir != "" {
		// A direct-to-owner ConnectRole has no source-route handover journal,
		// so its durable profile journal is the startup admission fence. Restore
		// that exact identity before checkpoints or route recovery are applied.
		if err := m.restorePendingDirectOwnerConnectRole(state); err != nil {
			return state, fmt.Errorf("restore pending direct-to-owner ConnectRole fence: %w", err)
		}
		if err := m.restorePendingProfileDefault(state); err != nil {
			return state, fmt.Errorf("restore pending set-profile-default fence: %w", err)
		}
	}
	if stateDir != "" {
		key, err := EnsurePrivilegedAuthKey(stateDir, state.Managed)
		if err != nil {
			return state, err
		}
		m.SetPrivilegedAuth(key)
	}
	if err := m.RestoreCommittedManagedState(state); err != nil {
		return state, fmt.Errorf("restore committed managed state: %w", err)
	}
	lifecycle := managedRoleLifecycleRecord{Schema: managedRoleLifecycleSchema}
	if stateDir != "" {
		lifecycle, err = readManagedRoleLifecycle(stateDir)
		if err != nil {
			return state, fmt.Errorf("read managed role lifecycle: %w", err)
		}
	}
	if len(lifecycle.Adds) > 0 && (!state.Managed || state.Marker == nil) {
		return state, fmt.Errorf("staged role additions exist without a committed managed marker")
	}
	// A mode journal keeps startupCommitted unpublished until its target config
	// has been proven and the journal has been durably removed. Without one, this
	// is the current committed descriptor used by the post-replay config gate.
	if !hasModeTransition {
		m.mu.Lock()
		m.startupCommitted = state
		m.mu.Unlock()
	}
	if stateDir == "" {
		return state, nil
	}
	// Staged additions are enrolled only after ResumeManagedRoleRetirements has
	// replayed with the route writer and RecoveryDriver installed. The early
	// PrepareManagedRoleLifecycleStartup pass has already checked the staged
	// record and exact TOML identity; changing the marker here would publish
	// registration before retirement replay has completed.
	return state, nil
}

// VerifyStartupLeshyConfig is the strict generated-config gate after lifecycle
// replay and desired-intent preparation. All-off startup defers this call until
// CompleteStartupBypassDrain has proved route/checkpoint cleanup.
func (m *Manager) VerifyStartupLeshyConfig() error {
	m.mu.Lock()
	state := m.startupCommitted
	pendingModeTransition := m.startupModeRecovery != nil
	m.mu.Unlock()
	if pendingModeTransition {
		return fmt.Errorf("the mode transition config gate must finish through startup recovery")
	}
	return m.RegenerateAndVerifyLeshyConfig(state)
}

func (m *Manager) protectStartupBypassDrainCheckpoints(state committedManagedState) error {
	m.mu.Lock()
	stateDir := m.stateDir
	selectedRoutes := m.selectedRoutes
	roles := make([]string, 0, len(m.managedSelectedRoles))
	for role, managed := range m.managedSelectedRoles {
		if managed {
			roles = append(roles, role)
		}
	}
	m.mu.Unlock()
	if stateDir == "" {
		return nil
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return fmt.Errorf("read the all-off drain receipt before checkpoint restore: %w", err)
	}
	if !exists || journal.DrainReceipt == nil {
		return nil
	}
	if !state.Managed || state.Marker == nil {
		return fmt.Errorf("an all-off drain receipt exists without a committed managed marker")
	}
	if selectedRoutes == nil {
		return fmt.Errorf("an all-off drain receipt exists without a selected-route checkpoint writer")
	}
	sort.Strings(roles)
	if len(roles) == 0 {
		return fmt.Errorf("an all-off drain receipt exists without marker-managed roles")
	}
	if journal.Phase == ProfileSwitchCheckpointCleanupPending {
		if err := selectedRoutes.restoreBypassDrainCheckpointCleanupPlan(
			context.Background(), journal, roles, state.Marker.ActivationID, state.Marker.ModeGeneration, true,
		); err != nil {
			return fmt.Errorf("restore the receipt-bound checkpoint cleanup plan before checkpoint restore: %w", err)
		}
		return nil
	}
	if err := selectedRoutes.protectBypassDrainReceiptCheckpoints(
		journal, roles, state.Marker.ActivationID, state.Marker.ModeGeneration,
	); err != nil {
		return fmt.Errorf("protect the durable all-off checkpoint witnesses before restore: %w", err)
	}
	return nil
}

// RegenerateAndVerifyLeshyConfig is the fatal startup consistency gate
// (packet §5.4): regenerate the router configuration from the restored
// committed mode, then read the durable bytes back and require their
// semantics. Any render, write, read-back or verification failure returns an
// error before the reconciler starts and before Serve binds a socket.
//
// For a managed install the read-back server section must carry exactly the
// marker identity; for a local install every managed-only field must be
// absent.
func (m *Manager) RegenerateAndVerifyLeshyConfig(state committedManagedState) error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	return m.regenerateAndVerifyLeshyConfigPolicyLocked(state)
}

// regenerateAndVerifyLeshyConfigPolicyLocked keeps generation and read-back
// verification in one policy transaction. Callers that already hold policyMu
// use this method directly instead of recursively entering the public wrapper.
func (m *Manager) regenerateAndVerifyLeshyConfigPolicyLocked(state committedManagedState) error {
	return m.regenerateAndVerifyLeshyConfigWithDesiredSnapshotPolicyLocked(state, nil)
}

func (m *Manager) regenerateAndVerifyLeshyConfigWithDesiredSnapshotPolicyLocked(
	state committedManagedState,
	desiredOverride *PersistedDesiredState,
) error {
	var renderErr error
	if desiredOverride == nil {
		renderErr = m.regenerateLeshyConfigPolicyLocked()
	} else {
		if !desiredStateAllOff(*desiredOverride) {
			return fmt.Errorf("graceful-stop Leshy render requires an all-off desired snapshot")
		}
		renderErr = m.regenerateLeshyConfigWithDesiredSnapshotPolicyLocked(*desiredOverride)
	}
	if renderErr != nil {
		return renderErr
	}
	server, err := config.ReadLeshyServerStrict(m.leshyConfigFile())
	if err != nil {
		return fmt.Errorf("read back the generated Leshy config: %w", err)
	}
	if !state.Managed {
		if server.RoutingBackend != "" || server.KikimoraSocket != "" || server.KikimoraAuthFile != "" ||
			server.KikimoraActivationID != "" || server.KikimoraModeGeneration != 0 {
			return fmt.Errorf(
				"the generated Leshy config still carries managed-only fields for a local install (routing_backend %q, socket %q)",
				server.RoutingBackend, server.KikimoraSocket)
		}
		return nil
	}
	marker := state.Marker
	if marker == nil {
		return fmt.Errorf("the committed managed descriptor carries no marker")
	}
	if server.RoutingBackend != "kikimora" {
		return fmt.Errorf("generated Leshy config routing_backend %q is not \"kikimora\"", server.RoutingBackend)
	}
	if server.KikimoraSocket != marker.Socket {
		return fmt.Errorf("generated Leshy config socket %q does not match the marker socket %q",
			server.KikimoraSocket, marker.Socket)
	}
	if server.KikimoraAuthFile != PrivilegedAuthKeyPath(m.stateDir) {
		return fmt.Errorf("generated Leshy config auth file does not match the core credential")
	}
	if server.KikimoraActivationID != marker.ActivationID {
		return fmt.Errorf("generated Leshy config activation id does not match the marker activation id")
	}
	if server.KikimoraModeGeneration != marker.ModeGeneration {
		return fmt.Errorf("generated Leshy config mode generation %d does not match the marker generation %d",
			server.KikimoraModeGeneration, marker.ModeGeneration)
	}
	if server.WriterLock != config.LeshyWriterLockPath() {
		return fmt.Errorf("generated Leshy config writer lock %q does not match the platform writer lock %q",
			server.WriterLock, config.LeshyWriterLockPath())
	}
	if desiredOverride != nil {
		zones, err := config.ReadLeshyZones(m.leshyConfigFile())
		if err != nil {
			return fmt.Errorf("read back the generated Leshy zones: %w", err)
		}
		for _, zone := range zones {
			if zone.Name == "bypass" {
				return fmt.Errorf("the graceful-stop Leshy config still contains the synthetic bypass zone")
			}
		}
	}
	return nil
}

// regenerateLeshyConfigForGracefulStop keeps the current desired/default state
// durable while rendering an all-off, direct-only Leshy config for an ordinary
// service stop. Restart-marker shutdown deliberately uses ShutdownProduct and
// does not enter this path.
func (m *Manager) regenerateLeshyConfigForGracefulStop() error {
	m.mu.Lock()
	managedInMemory := m.managedSocket != ""
	m.mu.Unlock()
	if !managedInMemory {
		return nil
	}

	state, err := m.LoadCommittedManagedState()
	if err != nil {
		return fmt.Errorf("load committed mode before graceful-stop Leshy render: %w", err)
	}
	if !state.Managed || state.Marker == nil {
		return fmt.Errorf("in-memory managed mode has no committed managed descriptor during graceful stop")
	}

	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	m.mu.Lock()
	var desired PersistedDesiredState
	if m.desiredRenderSnapshot != nil {
		desired = clonePersistedDesiredState(*m.desiredRenderSnapshot)
	} else {
		desired = m.previousDesiredLocked()
	}
	if desired.Roles == nil {
		desired.Roles = make(map[string]bool, len(m.roles))
	}
	for role := range m.roles {
		desired.Roles[role] = false
	}
	for role := range desired.Roles {
		desired.Roles[role] = false
	}
	m.mu.Unlock()

	if err := m.regenerateAndVerifyLeshyConfigWithDesiredSnapshotPolicyLocked(state, &desired); err != nil {
		return fmt.Errorf("render and verify all-off Leshy config for graceful stop: %w", err)
	}
	return nil
}

// ValidateStartupDesiredPolicy validates the persisted desired/default
// policy against the loaded role/profile and the strict bypass cache BEFORE
// the route-authority reconciler starts (R8B §2.8, 2026-11-17 residual
// audit). No process or kernel mutation. A contradiction (non-direct bypass
// owner desired=false while a sibling stays desired, desired=true outside
// the resolved active profile) fails startup closed.
//
// An explicit all-off intent (or a missing desired.json, which runServe
// synthesizes as all-off) is NOT a contradiction: the configured owner
// stays dormant and the effective runtime bypass mode becomes direct
// (PrepareStartupRoutingIntent applies that decision).
func (m *Manager) ValidateStartupDesiredPolicy(desired PersistedDesiredState) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	profile := desired.ActiveProfile
	if profile == "" {
		profile = "default"
	}
	members, ok := m.profileToRoles[profile]
	if !ok {
		// The same deterministic fallback RestoreDesiredState applies.
		members, ok = m.profileToRoles["default"]
		if !ok {
			return fmt.Errorf("persisted active profile %q is not configured and no default profile exists", profile)
		}
		profile = "default"
	}
	memberSet := make(map[string]bool, len(members))
	for _, name := range members {
		memberSet[name] = true
	}

	bypass := m.bypassMode
	if !m.bypassModeLoaded {
		strict, err := config.ReadBypassModeStrict(m.bypassPath())
		if err != nil {
			return fmt.Errorf("read the committed bypass decision: %w", err)
		}
		bypass = strict
	}

	// R8B §2.8: missing intent (nil Roles) or every configured role
	// desired=false is an explicit all-off. Missing desired state is safe
	// all-off, never permission to activate the configured default owner.
	allOff := true
	for _, on := range desired.Roles {
		if on {
			allOff = false
			break
		}
	}

	// A non-direct bypass owner MUST be desired=true inside the resolved
	// active profile, unless the intent is all-off (dormant owner).
	if bypass != "" && bypass != config.BypassDirect {
		if _, ok := m.roles[bypass]; !ok {
			return fmt.Errorf("the committed bypass owner %q is not a loaded role", bypass)
		}
		// R8A §1.3: the persisted owner must carry the same stable managed
		// route identity required by a live SetBypassMode request. Validate it
		// before all-off dormancy handling as startup still renders the committed
		// bypass policy before the effective runtime mode can be drained.
		if m.managedSocket != "" {
			if err := m.validateManagedRouteIdentityLocked(bypass); err != nil {
				return fmt.Errorf("the committed bypass owner %q has invalid managed route identity: %w", bypass, err)
			}
		}
		if !allOff {
			if !memberSet[bypass] {
				return fmt.Errorf(
					"persisted policy inconsistency: the bypass owner %q is not part of the resolved active profile %q",
					bypass, profile)
			}
			if !desired.Roles[bypass] {
				return fmt.Errorf(
					"persisted policy inconsistency: the bypass owner %q is desired=false while sibling roles stay desired; the durable default-route policy contradicts the operator intent",
					bypass)
			}
		}
	}

	// A desired=true role outside the resolved active profile is stale
	// persisted state, not a valid manual override (R8B §2.8).
	for name, on := range desired.Roles {
		if on && !memberSet[name] {
			return fmt.Errorf(
				"persisted policy inconsistency: role %q is desired=true outside the resolved active profile %q",
				name, profile)
		}
	}
	return nil
}

// PrepareStartupRoutingIntent applies the R8B §2.8 startup split between
// read-only intent validation and process startup: an explicit all-off
// desired policy (or a missing desired.json, synthesized as all-off by the
// caller) keeps the configured bypass.conf owner DORMANT while the effective
// runtime bypass mode becomes direct. The operator configuration in
// bypass.conf is never rewritten — the dormancy is re-derived from the
// desired policy on every startup.
//
// No process start, no kernel mutation. The synthetic-bypass drain itself
// needs the selected-route writer and runs later
// (CompleteStartupBypassDrain); this only records the decision and reclassifies
// restored bypass evidence from handover-resume toward drain.
func (m *Manager) PrepareStartupRoutingIntent(desired PersistedDesiredState) error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	m.mu.Lock()
	snapshot := clonePersistedDesiredState(desired)
	m.desiredRenderSnapshot = &snapshot

	allOff := desiredStateAllOff(desired)
	if !allOff {
		m.mu.Unlock()
		return nil
	}
	strictOwner := m.bypassMode
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	profile := desired.ActiveProfile
	if profile == "" {
		profile = "default"
	}
	defaults := make(map[string]string, len(m.profileDefaults)+1)
	for name, mode := range m.profileDefaults {
		defaults[name] = mode
	}
	owner := defaults[profile]
	configDir := m.configDir
	m.mu.Unlock()

	// Older installations may have only bypass.conf as their default-route
	// preference. Migrate that value before all-off startup makes the effective
	// runtime owner direct; an existing profile preference always wins.
	if owner == "" && strictOwner != config.BypassDirect {
		if configDir == "" {
			return fmt.Errorf("cannot preserve legacy default-route owner %q without a configuration directory", strictOwner)
		}
		owner = strictOwner
		defaults[profile] = owner
		if err := config.WriteProfileDefaults(configDir, config.ProfileDefaults{
			Schema: config.ProfileDefaultsSchema, Profiles: defaults,
		}); err != nil {
			return fmt.Errorf("persist the legacy default-route preference for profile %q: %w", profile, err)
		}
	}
	if owner == "" {
		owner = config.BypassDirect
	}

	m.mu.Lock()
	m.profileDefaults = defaults
	m.configuredBypassOwner = owner
	m.startupBypassDrainOwner = ""
	m.bypassMode = config.BypassDirect
	// The effective decision was derived from this validated desired snapshot.
	// Keep it loaded so captureLeshyRenderPolicyLocked cannot replace it by
	// rereading the dormant configured owner from bypass.conf.
	m.bypassModeLoaded = true
	if strictOwner != config.BypassDirect {
		m.startupBypassDrainOwner = strictOwner
	}
	if owner != config.BypassDirect {
		m.desiredStateStatus = fmt.Sprintf(
			"all-off; the configured default-route owner %q stays dormant (bypass.conf unchanged)", owner)
	} else {
		m.desiredStateStatus = "all-off; the effective default route is direct"
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) rebindStartupDrainReceiptTransition(
	journal ProfileSwitchJournal,
	owner string,
	activationID string,
	modeGeneration uint64,
) error {
	if err := validateDisconnectAllDrainReceiptBinding(journal, owner, activationID, modeGeneration); err != nil {
		return err
	}
	hold := journal.DrainReceipt.Hold
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.managedActivationID != activationID || m.modeGeneration != modeGeneration {
		return fmt.Errorf("the managed activation changed before rebinding the all-off deny-only hold")
	}
	current := m.bypassTransition
	if current.Active {
		if current.OperationID != hold.OperationID && current.OperationID != hold.OriginOperationID {
			return fmt.Errorf("the live all-off transition is unrelated to the checked drain receipt")
		}
		if (current.From != "" && current.From != hold.SourceRole) ||
			(current.To != "" && current.To != config.BypassDirect) ||
			(current.ActivationID != "" && current.ActivationID != activationID) {
			return fmt.Errorf("the live all-off transition identity conflicts with the checked drain receipt")
		}
	}
	m.bypassTransition = bypassTransition{
		Active: true, From: hold.SourceRole, To: config.BypassDirect,
		OperationID: journal.ID, ActivationID: activationID,
	}
	m.bumpLocked()
	return nil
}

// CompleteStartupBypassDrain retires the dormant owner's restored synthetic
// bypass evidence before the route-authority reconciler starts (R8B §2.8:
// "restored bypass row/park in all-off → drained before route-authority
// Ready"). It needs only the selected-route writer — no process starts, no
// role enables. A retained handover journal supplies exact source/target/park
// identities even when a checkpoint row disappeared. The drain proves fresh
// kernel absence, rewrites and reads back checkpoints, durably records the
// all-off outcome, then removes the journal. Only after the effective-direct
// config is re-rendered and reloaded does startup clear the bypass fence.
func (m *Manager) CompleteStartupBypassDrain(ctx context.Context) error {
	m.mu.Lock()
	owner := m.startupBypassDrainOwner
	committed := m.startupCommitted
	pendingMode := m.startupModeRecovery
	allOff := m.desiredRenderSnapshot != nil && desiredStateAllOff(*m.desiredRenderSnapshot)
	if pendingMode != nil {
		committed = pendingMode.current
	}
	committedManaged := committed.Managed
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	managed := make([]string, 0, len(m.managedSelectedRoles))
	for name, on := range m.managedSelectedRoles {
		if on {
			managed = append(managed, name)
		}
	}
	m.mu.Unlock()
	if owner == "" {
		if !allOff {
			return nil
		}
		// With no dormant bypass owner there is no route drain to perform, but
		// the all-off runtime policy still needs its post-intent config gate.
		return m.CompleteStartupModeTransition()
	}
	keepDrainReceiptTransition := false
	var retainedDrainReceipt *BypassDrainReceipt
	retainedJournalID := ""
	pendingStopJournalDir := ""
	pendingStopJournalID := ""
	pendingStopRequestID := ""
	if !committedManaged {
		return fmt.Errorf("local all-off startup remains fenced: the local Leshy bypass-route owner has no durable teardown proof")
	}
	if m.selectedRoutes == nil {
		return fmt.Errorf("managed all-off startup has no selected-route manager")
	}
	sort.Strings(managed)

	// Kernel/registry evidence exists only for a managed install: a local
	// install never owned synthetic bypass rows in this activation, but its
	// generated config still carries the dormant owner's zone and must be
	// re-rendered below.
	if committedManaged && m.selectedRoutes != nil {
		journalDir, err := m.selectedRoutes.handoverJournalDir()
		if err != nil {
			return fmt.Errorf("load the durable bypass handover for the all-off drain: %w", err)
		}
		journal, journalExists, err := ReadProfileSwitchJournal(journalDir)
		if err != nil {
			return fmt.Errorf("load the durable bypass handover for the all-off drain: %w", err)
		}
		if journalExists && isDirectOwnerConnectRoleJournal(journal) {
			return m.completeStartupDirectOwnerConnectRoleRollback(
				ctx, journal, managed, owner, activationID, modeGeneration,
			)
		}
		hasDrainReceipt := journalExists && journal.DrainReceipt != nil
		hasHandoverJournal := journalExists && (journal.BypassHandover != nil || hasDrainReceipt)
		if journalExists && !hasHandoverJournal {
			if err := m.validateStartupAllOffStopRequestJournal(ctx, journal, activationID, modeGeneration); err != nil {
				return fmt.Errorf("all-off startup cannot resume the pending durable profile operation: %w", err)
			}
			pendingStopJournalDir = journalDir
			pendingStopJournalID = journal.ID
			pendingStopRequestID = journal.StopRequest.ID
		}
		if !journalExists {
			if err := m.selectedRoutes.ensureStartupAllOffCheckpointInventory(ctx, managed, activationID, modeGeneration); err != nil {
				return fmt.Errorf("establish the complete all-off route checkpoint inventory: %w", err)
			}
			if err := m.selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managed, activationID, modeGeneration); err != nil {
				return fmt.Errorf("prove there is no unjournaled all-off bypass ownership before startup drain: %w", err)
			}
		}
		if journalExists && journal.Phase == ProfileSwitchCheckpointCleanupPending {
			return m.completeStartupBypassDrainCheckpointCleanup(ctx, journalDir, journal, managed, owner, activationID, modeGeneration)
		}
		if hasDrainReceipt {
			if err := validateDisconnectAllDrainReceiptBinding(journal, owner, activationID, modeGeneration); err != nil {
				return fmt.Errorf("validate the durable all-off bypass drain receipt binding: %w", err)
			}
			if err := m.selectedRoutes.verifyBypassDrainReceipt(ctx, journal, managed, activationID, modeGeneration); err != nil {
				return fmt.Errorf("verify the durable all-off bypass drain receipt: %w", err)
			}
		} else if hasHandoverJournal && journal.BypassHandover.Outcome != BypassHandoverOutcomeDrainedAllOff {
			drained, err := m.selectedRoutes.DrainBypassHandoverForAllOff(ctx)
			if err != nil {
				return fmt.Errorf("drain the exact source, target and park identities for all-off startup: %w", err)
			}
			if !drained {
				return fmt.Errorf("the durable bypass handover disappeared during the all-off drain")
			}
		}

		var errs []error
		for _, name := range managed {
			if hasDrainReceipt {
				break
			}
			if len(m.selectedRoutes.RegistrySnapshot(name)) == 0 {
				m.selectedRoutes.CompleteStartupDrain(name)
				continue
			}
			if err := m.selectedRoutes.FlushBypassOwner(ctx, name); err != nil {
				errs = append(errs, fmt.Errorf("drain the synthetic bypass evidence for %q: %w", name, err))
				continue
			}
			// A role whose registry is now empty has nothing left to resume:
			// clear the startup freeze (the recovery-driven path reaches the
			// same state through UnfreezeSelected, but a drained all-off role
			// never recovers — it is disabled).
			if len(m.selectedRoutes.RegistrySnapshot(name)) == 0 {
				m.selectedRoutes.CompleteStartupDrain(name)
			}
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
		if !hasDrainReceipt {
			for _, name := range managed {
				if err := m.selectedRoutes.persistAllOffBypassCheckpoint(name); err != nil {
					return fmt.Errorf("prove the all-off bypass checkpoint for %q: %w", name, err)
				}
			}
		}
		if hasHandoverJournal {
			if err := m.selectedRoutes.ensureStartupAllOffCheckpointInventory(ctx, managed, activationID, modeGeneration); err != nil {
				return fmt.Errorf("establish the complete all-off route checkpoint inventory after handover drain: %w", err)
			}
			if hasDrainReceipt {
				if err := validateDisconnectAllDrainReceiptBinding(journal, owner, activationID, modeGeneration); err != nil {
					return fmt.Errorf("validate the all-off bypass drain receipt binding after inventory restore: %w", err)
				}
				if err := m.selectedRoutes.verifyBypassDrainReceipt(ctx, journal, managed, activationID, modeGeneration); err != nil {
					return fmt.Errorf("re-prove the all-off bypass drain receipt: %w", err)
				}
			} else {
				if err := m.selectedRoutes.verifyBypassHandoverDrained(ctx, *journal.BypassHandover); err != nil {
					return fmt.Errorf("prove the exact all-off bypass rows absent: %w", err)
				}
				if err := m.selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managed, activationID, modeGeneration); err != nil {
					return fmt.Errorf("prove full all-off route inventory before drain completion: %w", err)
				}
				if err := m.selectedRoutes.completeBypassHandoverAllOff(journalDir, journal.ID); err != nil {
					return fmt.Errorf("durably record the all-off bypass drain: %w", err)
				}
				if journal.StopRequest != nil {
					journal, err = m.selectedRoutes.persistBypassDrainReceipt(ctx, journalDir, journal.ID, managed, activationID, modeGeneration)
					if err != nil {
						return fmt.Errorf("preserve the durable all-off bypass drain receipt: %w", err)
					}
					hasDrainReceipt = true
				}
			}
		}
		if !hasHandoverJournal {
			if err := m.selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managed, activationID, modeGeneration); err != nil {
				return fmt.Errorf("prove the unjournaled all-off bypass rows absent: %w", err)
			}
		}
		if pendingStopJournalID != "" {
			if err := m.clearStartupAllOffCheckpointBlockers(
				ctx, pendingStopJournalDir, pendingStopJournalID, pendingStopRequestID,
				owner, activationID, modeGeneration, managed,
			); err != nil {
				return fmt.Errorf("clear only the proven checkpoint recovery before all-off reload: %w", err)
			}
		}
		keepDrainReceiptTransition = hasDrainReceipt && journal.StopRequest != nil
		if keepDrainReceiptTransition {
			fresh, freshExists, freshErr := ReadProfileSwitchJournal(journalDir)
			if freshErr != nil {
				return fmt.Errorf("re-read the all-off successor before rebinding its deny-only hold: %w", freshErr)
			}
			if !freshExists || fresh.ID != journal.ID || fresh.StopRequest == nil ||
				fresh.StopRequest.ID != journal.StopRequest.ID || fresh.DrainReceipt == nil {
				return fmt.Errorf("the all-off successor changed before its deny-only hold could be rebound")
			}
			if err := validateDisconnectAllDrainReceiptBinding(fresh, owner, activationID, modeGeneration); err != nil {
				return fmt.Errorf("validate the all-off successor before rebinding its deny-only hold: %w", err)
			}
			if err := m.selectedRoutes.verifyBypassDrainReceipt(ctx, fresh, managed, activationID, modeGeneration); err != nil {
				return fmt.Errorf("re-prove the all-off successor before rebinding its deny-only hold: %w", err)
			}
			if err := m.rebindStartupDrainReceiptTransition(fresh, owner, activationID, modeGeneration); err != nil {
				return fmt.Errorf("rebind the all-off transition to the checked successor receipt: %w", err)
			}
			receipt := *fresh.DrainReceipt
			retainedDrainReceipt = &receipt
			retainedJournalID = fresh.ID
		}
	}

	// The mode recovery finalizer, when present, publishes only its already
	// digest-checked config after these route/checkpoint proofs. Otherwise write
	// the all-off effective-direct config now.
	if err := m.CompleteStartupModeTransition(); err != nil {
		return fmt.Errorf("verify the generated config after the all-off drain: %w", err)
	}
	if err := m.reloadLeshyForStartupAllOff(ctx); err != nil {
		return fmt.Errorf("reload the router after the all-off drain: %w", err)
	}
	if committedManaged && m.selectedRoutes != nil {
		journalDir, err := m.selectedRoutes.handoverJournalDir()
		if err != nil {
			return fmt.Errorf("resolve the completed all-off bypass journal: %w", err)
		}
		journal, exists, err := ReadProfileSwitchJournal(journalDir)
		if err != nil {
			return fmt.Errorf("re-read the completed all-off bypass journal: %w", err)
		}
		if exists && journal.BypassHandover != nil && journal.StopRequest == nil {
			if journal.BypassHandover.Outcome != BypassHandoverOutcomeDrainedAllOff {
				return fmt.Errorf("the bypass handover has no durable all-off outcome")
			}
			if err := RemoveProfileSwitchJournal(journalDir); err != nil {
				return fmt.Errorf("remove the completed all-off bypass journal: %w", err)
			}
			if err := m.selectedRoutes.ReleaseBypassHandoverFences(journal.ID); err != nil {
				return fmt.Errorf("release the completed all-off route fences: %w", err)
			}
		}
	}
	if pendingStopJournalID != "" {
		if err := m.completeStartupAllOffStopRequest(
			ctx, pendingStopJournalDir, pendingStopJournalID, pendingStopRequestID,
			managed, owner, activationID, modeGeneration,
		); err != nil {
			return fmt.Errorf("complete the original all-off DisconnectAll request: %w", err)
		}
	}

	// The drain resolved the startup bypass classification and clears its
	// admission fence. It must not clear unrelated policy rollback blockers;
	// those have independent proof owners.
	m.mu.Lock()
	m.bypassRecoveryOwners = nil
	if keepDrainReceiptTransition {
		if retainedDrainReceipt == nil {
			m.mu.Unlock()
			return fmt.Errorf("the retained all-off bypass receipt disappeared before startup completion")
		}
		hold := retainedDrainReceipt.Hold
		expected := bypassTransition{
			Active: true, From: hold.SourceRole, To: config.BypassDirect,
			OperationID: retainedJournalID, ActivationID: hold.ActivationID,
		}
		if m.bypassTransition != expected {
			m.mu.Unlock()
			return fmt.Errorf("the all-off transition changed after its receipt-authorized Leshy reload")
		}
	} else {
		m.clearBypassTransitionLocked()
	}
	m.startupBypassDrainOwner = ""
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}

// clearStartupAllOffCheckpointBlockers clears only checkpoint-restore
// blockers after the durable DisconnectAll authorized and proved their drain.
// The selected-route checkpoint and live kernel inventory have already been
// checked; unrelated handover owners remain blockers and prevent the Leshy
// reload.
func (m *Manager) clearStartupAllOffCheckpointBlockers(
	ctx context.Context,
	journalDir string,
	journalID string,
	stopRequestID string,
	owner string,
	activationID string,
	modeGeneration uint64,
	managedRoles []string,
) error {
	journal, exists, err := ReadProfileSwitchJournal(journalDir)
	if err != nil {
		return fmt.Errorf("re-read the pending all-off journal before rebinding checkpoint recovery: %w", err)
	}
	if !exists || journal.ID != journalID || journal.StopRequest == nil || journal.StopRequest.ID != stopRequestID ||
		journal.BypassHandover != nil || journal.DrainReceipt != nil {
		return fmt.Errorf("the pending all-off journal changed before checkpoint recovery could be rebound")
	}
	if err := m.validateStartupAllOffStopRequestJournal(ctx, journal, activationID, modeGeneration); err != nil {
		return fmt.Errorf("the durable all-off request no longer authorizes checkpoint recovery: %w", err)
	}
	configuredOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil || configuredOwner != owner {
		return fmt.Errorf("the configured bypass owner changed before checkpoint recovery could be rebound")
	}

	managed := make(map[string]bool, len(managedRoles))
	for _, role := range managedRoles {
		managed[role] = true
	}
	const checkpointBlocker = "selected-route checkpoint has an unresolved bypass entry"

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.managedActivationID != activationID || m.modeGeneration != modeGeneration {
		return fmt.Errorf("the managed activation changed before checkpoint recovery could be rebound")
	}
	request := m.pendingStopRequest
	if request == nil || request.ID != stopRequestID || request.SwitchID != journalID ||
		request.ActivationID != activationID || request.ModeGeneration != modeGeneration || request.Intent != "all_off" {
		return fmt.Errorf("the in-memory StopRequest changed before checkpoint recovery could be rebound")
	}
	checkpointRoles := make(map[string]bool)
	for key, reason := range m.bypassHandoverBlockers {
		if reason != checkpointBlocker || key.ActivationID != activationID || !managed[key.SourceRole] {
			return fmt.Errorf("an unrelated bypass handover blocker for role %q remains", key.SourceRole)
		}
		checkpointRoles[key.SourceRole] = true
	}
	for role := range m.bypassRecoveryOwners {
		if !checkpointRoles[role] {
			return fmt.Errorf("an unrelated bypass recovery owner for role %q remains", role)
		}
	}
	if current := m.bypassTransition; current.Active {
		if current.ActivationID != activationID {
			return fmt.Errorf("the active bypass transition is unrelated to restored checkpoint recovery")
		}
		if current.OperationID == journalID {
			if current.From != owner || current.To != config.BypassDirect {
				return fmt.Errorf("the active StopRequest transition does not match the all-off target")
			}
		} else {
			matchedRestoreBlocker := false
			for key, reason := range m.bypassHandoverBlockers {
				if key.SourceRole == current.From && key.OperationID == current.OperationID &&
					key.ActivationID == current.ActivationID && reason == checkpointBlocker {
					matchedRestoreBlocker = true
					break
				}
			}
			if !managed[current.From] || (current.To != owner && current.To != config.BypassDirect) ||
				!checkpointRoles[current.From] || !matchedRestoreBlocker {
				return fmt.Errorf("the active bypass transition is unrelated to restored checkpoint recovery")
			}
		}
	}
	for key := range m.bypassHandoverBlockers {
		delete(m.bypassHandoverBlockers, key)
	}
	for role := range checkpointRoles {
		delete(m.bypassRecoveryOwners, role)
	}
	if len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0 {
		return fmt.Errorf("bypass recovery ownership changed while checkpoint blockers were rebound")
	}
	if len(checkpointRoles) > 0 || m.bypassTransition.Active {
		m.clearBypassTransitionLocked()
		m.bumpLocked()
	}
	return nil
}

// validateStartupAllOffStopRequestJournal recognizes the durable DisconnectAll
// transaction restored by LoadPendingStopRequest. Early all-off route proof
// may proceed without a bypass handover only while the journal is in progress,
// or after it durably records that roles were released. The identity and
// durable target must still match the accepted request.
func (m *Manager) validateStartupAllOffStopRequestJournal(
	ctx context.Context,
	journal ProfileSwitchJournal,
	activationID string,
	modeGeneration uint64,
) error {
	phaseValid := journal.Phase == ProfileSwitchBypassInProgress && !journal.RolesReleased ||
		journal.Phase == ProfileSwitchDesiredCommitted && journal.RolesReleased
	if journal.Operation != ProfileSwitchOperation || journal.Intent != ProfileSwitchIntentDisconnectAll ||
		!phaseValid || journal.StopRequest == nil {
		return fmt.Errorf("journal is not an in-progress or proven all-off DisconnectAll with a pending stop request")
	}
	request := journal.StopRequest
	if request.Intent != "all_off" || request.SwitchID != journal.ID ||
		request.ActivationID != activationID || request.ModeGeneration != modeGeneration {
		return fmt.Errorf("stop request does not match the journal's switch, activation, mode generation, and all-off intent")
	}
	pending, _ := m.PendingStopRequestSnapshot()
	if pending == nil || pending.ID != request.ID || pending.SwitchID != request.SwitchID ||
		pending.ActivationID != request.ActivationID || pending.ModeGeneration != request.ModeGeneration ||
		pending.Intent != request.Intent {
		return fmt.Errorf("stop request is not the request restored by startup")
	}
	if !desiredStateAllOff(journal.TargetDesired) {
		return fmt.Errorf("DisconnectAll target desired state enables a role")
	}
	m.mu.Lock()
	store := m.desiredStore
	m.mu.Unlock()
	if store == nil {
		return fmt.Errorf("DisconnectAll stop request has no durable desired-state store")
	}
	durable, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("load the durable DisconnectAll target: %w", err)
	}
	if !persistedDesiredStatesEqual(durable, journal.TargetDesired) {
		return fmt.Errorf("durable desired state does not match the DisconnectAll journal target")
	}
	return nil
}

// completeStartupAllOffStopRequest finishes the already accepted StopRequest
// in its original journal. This path is valid only after the startup drain and
// Leshy reload have independently proven all-off; it never manufactures a
// route-handover receipt for an operation with no route handover.
func (m *Manager) completeStartupAllOffStopRequest(
	ctx context.Context,
	journalDir string,
	journalID string,
	stopRequestID string,
	managedRoles []string,
	owner string,
	activationID string,
	modeGeneration uint64,
) error {
	if journalDir == "" || journalID == "" || stopRequestID == "" || m.selectedRoutes == nil {
		return fmt.Errorf("the pending StopRequest finalizer lacks its durable journal or selected-route proof owner")
	}
	journal, exists, err := ReadProfileSwitchJournal(journalDir)
	if err != nil {
		return fmt.Errorf("re-read the pending StopRequest journal: %w", err)
	}
	if !exists || journal.ID != journalID || journal.StopRequest == nil || journal.StopRequest.ID != stopRequestID ||
		journal.BypassHandover != nil || journal.DrainReceipt != nil {
		return fmt.Errorf("the original StopRequest journal changed before its all-off proof completed")
	}
	if err := m.validateStartupAllOffStopRequestJournal(ctx, journal, activationID, modeGeneration); err != nil {
		return fmt.Errorf("revalidate the original StopRequest and durable target: %w", err)
	}
	configuredOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil || configuredOwner != owner {
		return fmt.Errorf("the configured bypass owner changed during pending StopRequest recovery")
	}
	if err := m.selectedRoutes.ensureStartupAllOffCheckpointInventory(ctx, managedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("re-prove the complete all-off checkpoint inventory: %w", err)
	}
	if err := m.selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("re-prove all-off selected-route absence after Leshy reload: %w", err)
	}

	m.mu.Lock()
	names := m.namesLocked()
	request := m.pendingStopRequest
	if request == nil || request.ID != stopRequestID || request.SwitchID != journalID ||
		request.ActivationID != activationID || request.ModeGeneration != modeGeneration || request.Intent != "all_off" {
		m.mu.Unlock()
		return fmt.Errorf("the in-memory StopRequest no longer matches the durable journal")
	}
	if m.bypassTransition.Active && m.bypassTransition.OperationID != journalID {
		m.mu.Unlock()
		return fmt.Errorf("an unrelated bypass transition blocks StopRequest completion")
	}
	if m.compositionTransition.Active && m.compositionTransition.ID != journalID {
		m.mu.Unlock()
		return fmt.Errorf("an unrelated composition transition blocks StopRequest completion")
	}
	if len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0 {
		m.mu.Unlock()
		return fmt.Errorf("another bypass recovery owner or handover blocker remains")
	}
	m.mu.Unlock()
	if err := m.verifyRolesReleased(ctx, names); err != nil {
		return fmt.Errorf("verify all role processes and owned endpoint/park resources are stopped: %w", err)
	}
	snapshot := m.Snapshot()
	if len(snapshot.Roles) != len(names) {
		return fmt.Errorf("the all-off role snapshot does not match the loaded role inventory")
	}
	for _, role := range snapshot.Roles {
		if role.DesiredEnabled || role.State != "Stopped" || role.PID != 0 {
			return fmt.Errorf("role %q is not proven stopped before StopRequest completion (state=%s pid=%d desired=%t)",
				role.ID, role.State, role.PID, role.DesiredEnabled)
		}
	}

	journal, exists, err = ReadProfileSwitchJournal(journalDir)
	if err != nil {
		return fmt.Errorf("final read of the original StopRequest journal: %w", err)
	}
	if !exists || journal.ID != journalID || journal.StopRequest == nil || journal.StopRequest.ID != stopRequestID ||
		journal.BypassHandover != nil || journal.DrainReceipt != nil {
		return fmt.Errorf("the original StopRequest journal changed during final all-off verification")
	}
	if err := m.validateStartupAllOffStopRequestJournal(ctx, journal, activationID, modeGeneration); err != nil {
		return fmt.Errorf("final validation of the original StopRequest failed: %w", err)
	}
	journal.Phase = ProfileSwitchDesiredCommitted
	journal.RolesReleased = true
	if err := WriteProfileSwitchJournal(journalDir, journal); err != nil {
		return fmt.Errorf("record the proven all-off role release before completing StopRequest: %w", err)
	}
	if journal.StopRequest.InterruptedRoleUpdate != nil {
		if err := m.proveInterruptedRoleUpdateStopped(ctx, journal); err != nil {
			return fmt.Errorf("prove the linked role update stopped before completing StopRequest: %w", err)
		}
	}
	if err := RemoveProfileSwitchJournal(journalDir); err != nil {
		return fmt.Errorf("durably remove the completed original StopRequest journal: %w", err)
	}
	if err := m.selectedRoutes.ReleaseBypassHandoverFences(journalID); err != nil {
		return fmt.Errorf("release only the original StopRequest route fence: %w", err)
	}
	if interrupted := journal.StopRequest.InterruptedRoleUpdate; interrupted != nil {
		if err := m.cleanupRoleConfigUpdateJournalIfProven(interrupted.ID); err != nil {
			return fmt.Errorf("clean the proven interrupted role update after StopRequest completion: %w", err)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pendingStopRequest == nil || m.pendingStopRequest.ID != stopRequestID || m.pendingStopRequest.SwitchID != journalID {
		return fmt.Errorf("the in-memory StopRequest changed after its durable journal was removed")
	}
	m.clearPendingStopRequestLocked()
	if m.bypassTransition.Active && m.bypassTransition.OperationID == journalID {
		m.clearBypassTransitionLocked()
	}
	if m.compositionTransition.Active && m.compositionTransition.ID == journalID {
		m.clearCompositionTransitionLocked(journalID)
	}
	return nil
}

// extendManagedMarkerForCurrentRoles additively extends the committed
// schema2 marker's ManagedZones for roles created since the marker was
// captured (R8A §1.7, 2026-11-17 residual audit). Without this, a
// CreateTunnel'd role exists in the UI but managed selected-route intents
// for it are denied because the old marker never authorized its zone.
//
// The extension is add-only within one activation: removed-role zones may
// remain as inert tombstones until the next Managed→Local→Managed
// activation. The marker file is durably replaced with the union (same
// activation ID and generation) and the in-memory state is updated.
func (m *Manager) extendManagedMarkerForCurrentRoles(
	state committedManagedState,
) (committedManagedState, error) {
	// 09G-W3.6: the public wrapper takes policyMu itself; the PolicyLocked
	// variant assumes the caller already holds it, so the live add
	// transaction can call it inside its own policyMu span.
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	return m.extendManagedMarkerForCurrentRolesPolicyLocked(state)
}

// extendManagedMarkerForCurrentRolesPolicyLocked is the extension body; the
// caller holds policyMu.
func (m *Manager) extendManagedMarkerForCurrentRolesPolicyLocked(
	state committedManagedState,
) (committedManagedState, error) {
	m.mu.Lock()
	roleZones := make(map[string]string, len(m.roles))
	for name, r := range m.roles {
		if r.cfg == nil {
			continue
		}
		zone := r.cfg.EffectiveEndpointPolicy().Zone
		if zone == "" {
			continue
		}
		roleZones[name] = zone
	}
	m.mu.Unlock()
	return m.extendManagedMarkerForRoleZonesPolicyLocked(state, roleZones)
}

func (m *Manager) extendManagedMarkerForRoleZones(
	state committedManagedState,
	roleZones map[string]string,
) (committedManagedState, error) {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	return m.extendManagedMarkerForRoleZonesPolicyLocked(state, roleZones)
}

// extendManagedMarkerForRoleZonesPolicyLocked extends only the explicitly
// authorized role-zone identities. The caller holds policyMu.
func (m *Manager) extendManagedMarkerForRoleZonesPolicyLocked(
	state committedManagedState,
	roleZones map[string]string,
) (committedManagedState, error) {
	if !state.Managed || state.Marker == nil {
		return state, fmt.Errorf("cannot extend a missing managed marker")
	}
	zoneOwners := make(map[string]string, len(roleZones))
	for role, zone := range roleZones {
		if role == "" || zone == "" {
			return state, fmt.Errorf("role-zone extension contains an empty identity")
		}
		if previous := zoneOwners[zone]; previous != "" && previous != role {
			return state, fmt.Errorf("managed zone %q is claimed by roles %q and %q", zone, previous, role)
		}
		zoneOwners[zone] = role
	}

	missing := make([]string, 0, len(roleZones))
	markerZones := make(map[string]bool, len(state.Marker.ManagedZones))
	for _, zone := range state.Marker.ManagedZones {
		markerZones[zone] = true
	}
	for _, zone := range roleZones {
		if !markerZones[zone] {
			missing = append(missing, zone)
		}
	}
	if len(missing) == 0 {
		return state, nil
	}
	sort.Strings(missing)

	m.mu.Lock()
	if m.managedActivationID != state.Marker.ActivationID || m.modeGeneration != state.Marker.ModeGeneration {
		m.mu.Unlock()
		return state, fmt.Errorf(
			"the committed marker changed during the extension; refusing to extend")
	}
	m.mu.Unlock()

	extended := append(append([]string(nil), state.Marker.ManagedZones...), missing...)
	sort.Strings(extended)

	if err := m.writeManagedMarker(state.Marker.Socket, extended, state.Marker.ActivationID, state.Marker.ModeGeneration); err != nil {
		return state, fmt.Errorf("write the extended managed marker: %w", err)
	}

	// Re-read and validate the extended marker.
	reread, found, err := m.readManagedMarkerFile()
	if err != nil || !found {
		return state, fmt.Errorf("re-read the extended managed marker: found=%v err=%v", found, err)
	}
	if reread.ModeGeneration != state.Marker.ModeGeneration || reread.ActivationID != state.Marker.ActivationID {
		return state, fmt.Errorf("the extended marker does not match the committed activation/generation")
	}
	if len(reread.ManagedZones) != len(extended) {
		return state, fmt.Errorf("the extended marker does not contain the requested canonical zone set")
	}
	for index, zone := range extended {
		if reread.ManagedZones[index] != zone {
			return state, fmt.Errorf("the extended marker does not contain the requested canonical zone set")
		}
	}

	// Update the committed state to carry the extended zone list.
	state.Marker.ManagedZones = extended
	return state, nil
}
