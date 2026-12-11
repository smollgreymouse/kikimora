package control

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

// loadRuntimePolicySources strict-reads the committed policy sources into the
// Manager caches (PC8A §1.3): bypass.conf and role-ipv6.json must parse, or
// startup fails closed before any transition recovery renders the generated
// config from permissive fallback policy. Caller holds no locks; the caller
// must invoke it before StartupManagedAuthority arms the mode gate.
func (m *Manager) loadRuntimePolicySources() error {
	bypass, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return err
	}
	ipv6, err := config.ReadRoleIPv6SettingsStrict(m.routingDirectory())
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.bypassMode = bypass
	m.bypassModeLoaded = true
	m.roleIPv6 = make(map[string]bool, len(ipv6))
	for role, enabled := range ipv6 {
		m.roleIPv6[role] = enabled
	}
	m.roleIPv6Loaded = true
	m.mu.Unlock()
	return nil
}

// roleIPv6CacheLocked returns the committed IPv6 policy map. Callers hold m.mu.
func (m *Manager) roleIPv6CacheLocked() map[string]bool {
	out := make(map[string]bool, len(m.roleIPv6))
	for role, enabled := range m.roleIPv6 {
		out[role] = enabled
	}
	return out
}

// CreateTunnel preserves the legacy Go entry point while using the same
// serialized create transaction as the API. Managed activations stage the
// addition for startup replay; local activations enroll the stopped role live.
func (m *Manager) CreateTunnel(spec *config.TunnelSpec) (string, error) {
	return m.CreateTunnelLive(context.Background(), spec)
}

// profileSettlement carries the fenced convergence a profile or membership
// mutation produced. The caller schedules it only after releasing policyMu:
// the policy lock is never held while a Toad process starts or stops.
type profileSettlement struct {
	epoch   uint64
	changed []string
	want    map[string]bool
}

func (s profileSettlement) schedule(m *Manager) {
	if len(s.changed) > 0 {
		m.scheduleProfileSettlement(s.epoch, s.changed, s.want)
	}
}

// SetTunnelProfiles rewrites which profiles an existing tunnel belongs to - the move path
// the UI uses when a role is dragged from one profile to another. The role TOML, the
// in-memory configuration and the desired-state composition commit as one policy
// transaction, so a failed call leaves disk, memory and desired state observationally
// unchanged (AUD1, 2026-11-16 post-e7ec9c2 audit §2.4). When the role is part of the
// running composition the snapshot follows at once, so the UI sees the new membership
// without a core restart. A role that only exists on disk (created after this core
// started) keeps its disk-only move and loads with it on the next start.
func (m *Manager) SetTunnelProfiles(name string, profiles []string) (string, error) {
	m.policyMu.Lock()
	if err := m.rejectSwitchLocked("moving a role between profiles"); err != nil {
		m.policyMu.Unlock()
		return "", err
	}
	if err := m.rejectPolicyMutationLocked("move a role between profiles", ""); err != nil {
		m.policyMu.Unlock()
		return "", err
	}
	if err := m.rejectConfigUpdateLocked("moving a role between profiles"); err != nil {
		m.policyMu.Unlock()
		return "", err
	}
	path, settlement, err := m.setTunnelProfilesPolicyLocked(name, profiles)
	m.policyMu.Unlock()
	if err == nil {
		settlement.schedule(m)
	}
	return path, err
}

func (m *Manager) setTunnelProfilesPolicyLocked(name string, profiles []string) (string, profileSettlement, error) {
	if m.configDir == "" {
		return "", profileSettlement{}, fmt.Errorf("the core has no configuration directory")
	}
	if len(profiles) == 0 {
		return "", profileSettlement{}, fmt.Errorf("role %q needs at least one profile", name)
	}
	profiles = slices.Clone(profiles)
	// Capture the complete old and planned desired states while the policy
	// transaction is serialized. Nothing is published until the journal commits.
	m.mu.Lock()
	var activeProfile string
	var oldProfiles []string
	var loaded bool
	var activeWillMove bool
	var wantedActiveRoles map[string]bool
	var previousDesired PersistedDesiredState
	if r, ok := m.roles[name]; ok {
		loaded = true
		mode := m.bypassModeLocked()
		if mode != "" && mode != config.BypassDirect && mode == name &&
			slices.Contains(r.cfg.Profiles, m.activeProfile) && !slices.Contains(profiles, m.activeProfile) {
			active := m.activeProfile
			m.mu.Unlock()
			return "", profileSettlement{}, fmt.Errorf("role %q carries the global default route in the active profile %q; set the default route to %q first", name, active, config.BypassDirect)
		}
		activeProfile = m.activeProfile
		oldProfiles = slices.Clone(r.cfg.Profiles)
		activeWillMove = slices.Contains(oldProfiles, activeProfile) != slices.Contains(profiles, activeProfile)
		if activeWillMove {
			wantedActiveRoles = m.activeProfileRolesLocked()
			wantedActiveRoles[name] = slices.Contains(profiles, activeProfile)
			previousDesired = m.previousDesiredLocked()
		}
	}
	m.mu.Unlock()

	plan := config.ProfileCompositionPlan{
		Memberships: []config.ProfileMembership{{Role: name, Profiles: profiles}},
	}
	ctx := context.Background()

	var undoActive bool
	var tx *config.ProfileCompositionTxn
	var err error
	if loaded && activeWillMove {
		tx, undoActive, err = m.prepareProfileCompositionPlan(plan)
	} else {
		tx, err = config.PrepareProfileComposition(m.configDir, plan)
	}
	if err != nil {
		return "", profileSettlement{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", profileSettlement{}, m.failProfileCompositionTransaction(ctx, tx, undoActive, previousDesired, false, err)
	}

	desiredWriteAttempted := false
	desiredPersisted := false
	if loaded && activeWillMove {
		desired := PersistedDesiredState{
			Schema:        DesiredStateSchema,
			ActiveProfile: activeProfile,
			Roles:         wantedActiveRoles,
		}
		desiredWriteAttempted, err = m.persistProfileDesiredCandidate(ctx, desired)
		if err != nil {
			return "", profileSettlement{}, m.failProfileCompositionTransaction(ctx, tx, undoActive, previousDesired, desiredWriteAttempted, err)
		}
		desiredPersisted = desiredWriteAttempted
	}
	if err := m.commitProfileComposition(tx, undoActive, ctx, previousDesired, desiredWriteAttempted); err != nil {
		return "", profileSettlement{}, err
	}

	m.mu.Lock()
	var settlement profileSettlement
	if r, ok := m.roles[name]; ok {
		r.cfg.Profiles = slices.Clone(profiles)
		m.rebuildProfileMapLocked()
		if activeWillMove {
			settlement = m.publishActiveProfileIntentLocked(ctx, wantedActiveRoles, desiredPersisted)
		}
	}
	m.bumpLocked()
	m.mu.Unlock()
	if activeWillMove {
		// Moving a role into or out of the active profile changes the durable
		// desired composition and must publish a matching default-policy proof.
		if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityProfileComposition, "composition",
				"the committed active-profile membership has no desired/default proof: "+err.Error())
			m.mu.Unlock()
			return "", profileSettlement{}, fmt.Errorf("prove the committed active-profile membership: %w", err)
		}
	}
	if undoActive {
		m.cleanupProfileCompositionJournal()
	}
	return filepath.Join(m.configDir, strings.TrimSpace(name)+".toml"), settlement, nil
}

// CreateProfile registers a profile and, when roles are given, makes them its members. It
// reports whether the name was new to the registry.
//
// A profile is an explicit set of roles, so a new one starts empty: cloning every role into
// it would silently duplicate the current profile instead of letting the operator choose.
// The name is registered in profiles.list, which is what lets an empty profile exist at all.
//
// The registry and the membership commit as one transaction: a failed membership edit
// must not leave a ghost declared profile behind (AUD1 §2.3/§2.4). Every requested role
// is validated before anything is written.
//
// No restart is involved: profiles are labels, not processes, so the snapshot lists the
// profile at once and SetActiveProfile accepts it.
func (m *Manager) CreateProfile(profile string, roles []string) (int, error) {
	if m.configDir == "" {
		return 0, fmt.Errorf("the core has no configuration directory")
	}
	m.policyMu.Lock()
	if err := m.rejectSwitchLocked("creating a profile"); err != nil {
		m.policyMu.Unlock()
		return 0, err
	}
	if err := m.rejectPolicyMutationLocked("create a profile", ""); err != nil {
		m.policyMu.Unlock()
		return 0, err
	}
	if err := m.rejectConfigUpdateLocked("creating a profile"); err != nil {
		m.policyMu.Unlock()
		return 0, err
	}
	added, settlement, err := m.setProfileRolesPolicyLocked(context.Background(), profile, roles, true)
	m.policyMu.Unlock()
	// R8A §1.5: a failed call must never start/stop roles per the rejected
	// composition — schedule only a committed settlement.
	if err == nil {
		settlement.schedule(m)
	}
	return boolToInt(added), err
}

// SetProfileRoles replaces the profile's role set. Memberships are per role: a role that
// also belongs to other profiles keeps them, which is what lets one role serve several
// profiles. Every touched role TOML commits as one transaction together with the in-memory
// membership and the desired-state composition, so a failed call leaves the running
// composition untouched (AUD1 §2.4).
func (m *Manager) SetProfileRoles(profile string, roles []string) error {
	m.policyMu.Lock()
	if err := m.rejectSwitchLocked("editing the profile roles"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	if err := m.rejectPolicyMutationLocked("edit the profile roles", ""); err != nil {
		m.policyMu.Unlock()
		return err
	}
	if err := m.rejectConfigUpdateLocked("editing the profile roles"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	_, settlement, err := m.setProfileRolesPolicyLocked(context.Background(), profile, roles, false)
	m.policyMu.Unlock()
	if err == nil {
		settlement.schedule(m)
	}
	return err
}

// membershipChange is one role whose profile list a transaction replaces.
type membershipChange struct {
	role     string
	profiles []string
	old      []string
}

// setProfileRolesPolicyLocked replaces the role set of one profile as one
// durable transaction: role TOMLs, the declared-profiles registry (when declare
// is set), in-memory membership and desired state commit together or not at all
// (AUD1, 2026-11-16 post-e7ec9c2 audit §2.4). The caller holds policyMu but not
// m.mu. declare registers the profile in profiles.list inside the same commit,
// which is how CreateProfile keeps a failed membership edit from leaving a
// ghost declared profile.
func (m *Manager) setProfileRolesPolicyLocked(ctx context.Context, profile string, roles []string, declare bool) (bool, profileSettlement, error) {
	name := strings.TrimSpace(profile)
	wanted := make(map[string]bool, len(roles))
	for _, role := range roles {
		role = strings.TrimSpace(role)
		if role == "" {
			return false, profileSettlement{}, fmt.Errorf("role name must not be empty")
		}
		wanted[role] = true
	}
	if name == "default" && (!declare || len(wanted) > 0) {
		return false, profileSettlement{}, fmt.Errorf("the default profile always contains every role")
	}

	var changes []membershipChange
	added := false
	var activeProfile string
	var activeChange bool
	var wantedActiveRoles map[string]bool
	var previousDesired PersistedDesiredState
	m.mu.Lock()
	if _, ok := m.profileToRoles[name]; !ok && !declare {
		m.mu.Unlock()
		return false, profileSettlement{}, fmt.Errorf("unknown profile %q", name)
	}
	// Role validation happens before any file is written: a failed CreateProfile
	// must not leave a ghost declared profile (AUD1 §2.3).
	for role := range wanted {
		if _, ok := m.roles[role]; !ok {
			m.mu.Unlock()
			return false, profileSettlement{}, fmt.Errorf("unknown role %q", role)
		}
	}
	if name == m.activeProfile {
		// The bypass invariant is unconditional for the active profile
		// (PC8A §1.1): an empty active profile is legal only when the global
		// default route is direct, otherwise the live bypass owner would go
		// undesired while bypass.conf still names it.
		if err := m.requireBypassInProfileLocked(wanted); err != nil {
			m.mu.Unlock()
			return false, profileSettlement{}, err
		}
	}
	changes = make([]membershipChange, 0, len(m.roles))
	for roleName, r := range m.roles {
		has := slices.Contains(r.cfg.Profiles, name)
		switch {
		case wanted[roleName] && !has:
			changes = append(changes, membershipChange{
				role:     roleName,
				profiles: append(slices.Clone(r.cfg.Profiles), name),
				old:      slices.Clone(r.cfg.Profiles),
			})
		case !wanted[roleName] && has:
			next := make([]string, 0, len(r.cfg.Profiles))
			for _, p := range r.cfg.Profiles {
				if p != name {
					next = append(next, p)
				}
			}
			if len(next) == 0 {
				next = []string{"default"}
			}
			changes = append(changes, membershipChange{role: roleName, profiles: next, old: slices.Clone(r.cfg.Profiles)})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].role < changes[j].role })

	var plan config.ProfileCompositionPlan
	if len(changes) > 0 {
		memberships := make([]config.ProfileMembership, 0, len(changes))
		for _, change := range changes {
			memberships = append(memberships, config.ProfileMembership{Role: change.role, Profiles: change.profiles})
		}
		plan.Memberships = memberships
	}
	if declare {
		declared := slices.Clone(m.declaredProfiles)
		if !slices.Contains(declared, name) {
			declared = append(declared, name)
			added = true
		}
		plan.DeclaredProfiles = &declared
		// 09G-W4.2: a new profile commits its own default-route preference in
		// the SAME transaction. The explicit "direct" entry is what makes the
		// preference list complete for the UI; the accessor already resolves
		// an absent entry to direct.
		defaults := make(map[string]string, len(m.profileDefaults)+1)
		for entry, value := range m.profileDefaults {
			defaults[entry] = value
		}
		if _, exists := defaults[name]; !exists {
			defaults[name] = config.BypassDirect
		}
		plan.ProfileDefaults = &defaults
	}
	activeProfile = m.activeProfile
	activeChange = name == activeProfile
	if activeChange {
		wantedActiveRoles = m.activeProfileRolesLocked()
		for _, change := range changes {
			wantedActiveRoles[change.role] = slices.Contains(change.profiles, activeProfile)
		}
		previousDesired = m.previousDesiredLocked()
	}
	m.mu.Unlock()

	policyChanged := len(plan.Memberships) > 0 || plan.DeclaredProfiles != nil || plan.ProfileDefaults != nil
	if !policyChanged && !activeChange {
		return added, profileSettlement{}, nil
	}
	tx, undoActive, err := m.prepareProfileCompositionPlan(plan)
	if err != nil {
		return false, profileSettlement{}, err
	}
	if err := tx.Commit(); err != nil {
		return false, profileSettlement{}, m.failProfileCompositionTransaction(ctx, tx, undoActive, previousDesired, false, err)
	}

	desiredWriteAttempted := false
	desiredPersisted := false
	if activeChange {
		desired := PersistedDesiredState{
			Schema:        DesiredStateSchema,
			ActiveProfile: activeProfile,
			Roles:         wantedActiveRoles,
		}
		desiredWriteAttempted, err = m.persistProfileDesiredCandidate(ctx, desired)
		if err != nil {
			return false, profileSettlement{}, m.failProfileCompositionTransaction(ctx, tx, undoActive, previousDesired, desiredWriteAttempted, err)
		}
		desiredPersisted = desiredWriteAttempted
	}
	if err := m.commitProfileComposition(tx, undoActive, ctx, previousDesired, desiredWriteAttempted); err != nil {
		return false, profileSettlement{}, err
	}

	m.mu.Lock()
	if declare && !slices.Contains(m.declaredProfiles, name) {
		m.declaredProfiles = append(m.declaredProfiles, name)
	}
	for _, change := range changes {
		if r, ok := m.roles[change.role]; ok {
			r.cfg.Profiles = slices.Clone(change.profiles)
		}
	}
	if plan.ProfileDefaults != nil {
		m.profileDefaults = *plan.ProfileDefaults
	}
	m.rebuildProfileMapLocked()
	var settlement profileSettlement
	if activeChange {
		settlement = m.publishActiveProfileIntentLocked(ctx, wantedActiveRoles, desiredPersisted)
	}
	m.bumpLocked()
	m.mu.Unlock()
	if activeChange {
		// Membership changes on the active profile change the durable desired
		// composition. Re-establish the desired/default proof before releasing
		// the policy transaction, just as a profile switch does.
		if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityProfileComposition, "composition",
				"the committed active-profile membership has no desired/default proof: "+err.Error())
			m.mu.Unlock()
			return false, profileSettlement{}, fmt.Errorf("prove the committed active-profile membership: %w", err)
		}
	}
	if undoActive {
		m.cleanupProfileCompositionJournal()
	}
	return added, settlement, nil
}

// prepareProfileCompositionPlan prepares one multi-file profile composition
// transaction and, when the core owns a hardened state root, its crash-atomic
// undo journal (PC8A §1.4, 09G-W4.2 defaults image, 09G-W4.5/W4.6 rename and
// remove). The exact ORIGINAL images of every touched file are journalled
// before the first write, so a crash at any point rolls back to a coherent
// composition. The caller holds policyMu.
func (m *Manager) prepareProfileCompositionPlan(plan config.ProfileCompositionPlan) (*config.ProfileCompositionTxn, bool, error) {
	if m.configDir == "" {
		return nil, false, fmt.Errorf("the core has no configuration directory")
	}
	prepared, err := config.PrepareProfileComposition(m.configDir, plan)
	if err != nil {
		return nil, false, err
	}
	if m.stateDir == "" {
		// A development/test manager keeps the in-process rollback and durable
		// single-file writes: there is no cross-directory desired authority to
		// capture.
		return prepared, false, nil
	}
	undoFiles := make([]config.ProfileUndoFile, 0, len(plan.Memberships)+3)
	for _, snap := range prepared.Snapshots() {
		undoFiles = append(undoFiles, config.ProfileUndoFile{
			Kind:    "role",
			Name:    snap.Role,
			Existed: snap.Existed,
			Mode:    uint32(snap.Mode),
			Data:    snap.Data,
		})
	}
	if prepared.Registry() != nil {
		undoFiles = append(undoFiles, config.ProfileUndoFile{
			Kind:    "registry",
			Existed: prepared.Registry().Existed,
			Mode:    uint32(prepared.Registry().Mode),
			Data:    prepared.Registry().Data,
		})
	}
	if prepared.Defaults() != nil {
		undoFiles = append(undoFiles, config.ProfileUndoFile{
			Kind:    "defaults",
			Existed: prepared.Defaults().Existed,
			Mode:    uint32(prepared.Defaults().Mode),
			Data:    prepared.Defaults().Data,
		})
	}
	snap, err := snapshotPolicyFile(filepath.Join(m.stateDir, "desired.json"))
	if err != nil {
		// desired.json unreadable: fail before any mutation (PC8A §1.2).
		return nil, false, err
	}
	undoFiles = append(undoFiles, config.ProfileUndoFile{
		Kind:    "desired",
		Existed: snap.Existed,
		Mode:    uint32(snap.Mode),
		Data:    snap.Data,
	})
	if err := config.WriteProfileCompositionUndo(m.stateDir, config.ProfileCompositionUndo{Files: undoFiles}); err != nil {
		return nil, false, fmt.Errorf("write the profile composition undo journal: %w", err)
	}
	return prepared, true, nil
}

// failProfileComposition is the single rollback path of a composition
// transaction that already committed its files but whose in-memory or desired
// commit failed. A proven rollback consumes the journal; an unproved one keeps
// it for startup recovery and quarantines the policy authority, so the core
// never reports Ready over a half-applied composition.
func (m *Manager) failProfileComposition(tx *config.ProfileCompositionTxn, undoActive bool, cause error) error {
	return m.failProfileCompositionTransaction(context.Background(), tx, undoActive, PersistedDesiredState{}, false, cause)
}

func (m *Manager) failProfileCompositionTransaction(ctx context.Context, tx *config.ProfileCompositionTxn, undoActive bool, previousDesired PersistedDesiredState, desiredWriteAttempted bool, cause error) error {
	var rollbackErr error
	if undoActive {
		rollbackErr = config.RecoverProfileCompositionUndo(m.stateDir, m.configDir)
	} else if tx != nil {
		rollbackErr = tx.Rollback()
	}
	if desiredWriteAttempted && !m.desiredStoreCoveredByJournal(undoActive) {
		m.mu.Lock()
		store := m.desiredStore
		m.mu.Unlock()
		if store != nil {
			rollbackErr = errors.Join(rollbackErr, store.Save(ctx, previousDesired))
		}
	}
	if rollbackErr != nil {
		m.mu.Lock()
		m.profileCompositionNeedsRestart = true
		m.quarantinePolicyAuthorityLocked(policyAuthorityProfileComposition, "composition", "the profile composition rollback is unproved: "+rollbackErr.Error())
		m.mu.Unlock()
		return errors.Join(cause, rollbackErr)
	}
	return cause
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// routingDirectory is the same generated-config path every other
// routing-list read/write of this run uses (U5): a direct default-path call
// would read past an injected runtime root.
func (m *Manager) routingDirectory() string {
	if m.routingDir != "" {
		return m.routingDir
	}
	return config.DefaultRoutingDir()
}

func (m *Manager) RoutingListNames() []string {
	names := make([]string, 0, len(m.roles)+1)
	for name := range m.roles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// leshyModeTarget is the explicit mode identity a render is asked for: the
// committed mode when nil, or the journal target during a mode transition.
type leshyModeTarget struct {
	Mode           ManagedLeshyMode
	Socket         string
	ActivationID   string
	ModeGeneration uint64
}

// leshyRenderPolicy is the complete explicit input set of one generated
// Leshy configuration (AUD2, 2026-11-16 post-e7ec9c2 audit §3.6). The
// renderer consumes these values and never mutates Manager state just to
// calculate bytes: every live policy transaction renders the committed
// policy, and a rollback re-renders from the captured old policy instead of
// re-reading a mixture of already-restored and not-yet-restored files.
type leshyRenderPolicy struct {
	Mode           ManagedLeshyMode
	Socket         string
	ActivationID   string
	ModeGeneration uint64
	BypassMode     string
	RoleZones      map[string]string
	RoleIPv6       map[string]bool
	RoutingDir     string
	PublicationDir string
}

func roleZonesForLoadedRoles(roles map[string]*role) (map[string]string, error) {
	roleZones := make(map[string]string, len(roles))
	zoneOwners := make(map[string]string, len(roles))
	for name, loaded := range roles {
		if loaded == nil || loaded.cfg == nil {
			return nil, fmt.Errorf("loaded role %q has no configuration", name)
		}
		if loaded.cfg.Name != name {
			return nil, fmt.Errorf("loaded role %q has configuration identity %q", name, loaded.cfg.Name)
		}
		zone := loaded.cfg.EffectiveEndpointPolicy().Zone
		if zone != "" {
			if previous, exists := zoneOwners[zone]; exists {
				return nil, fmt.Errorf("managed zone %q is claimed by roles %q and %q; a managed zone must map to exactly one role", zone, previous, name)
			}
			zoneOwners[zone] = name
		}
		roleZones[name] = zone
	}
	return roleZones, nil
}

func applyRoleIPv6Settings(zones []config.LeshyZoneSpec, roleZones map[string]string, settings map[string]bool, bypassMode string) {
	zoneRoles := make(map[string]string, len(roleZones))
	for role, zone := range roleZones {
		if zone != "" {
			zoneRoles[zone] = role
		}
	}
	for i := range zones {
		role := zoneRoles[zones[i].Name]
		if zones[i].Name == config.BypassList {
			role = bypassMode
		}
		enabled, ok := settings[role]
		if !ok {
			enabled = config.DefaultLeshyIPv6
		}
		zones[i].IPv6 = &enabled
	}
}

// captureLeshyRenderPolicyLocked snapshots the policy inputs from the manager
// state. When target is non-nil its mode identity overrides the committed one
// (mode-transition recovery); everything else stays the live committed state.
// The caller holds policyMu; m.mu is taken for short reads only.
func (m *Manager) captureLeshyRenderPolicyLocked(target *leshyModeTarget) (leshyRenderPolicy, error) {
	return m.captureLeshyRenderPolicyWithDesiredSnapshotLocked(target, nil)
}

// captureLeshyRenderPolicyWithDesiredSnapshotLocked captures the committed
// render inputs while allowing a caller to provide a one-operation desired
// snapshot. The override is copied and never replaces durable operator intent.
// The caller holds policyMu; m.mu is taken for short reads only.
func (m *Manager) captureLeshyRenderPolicyWithDesiredSnapshotLocked(
	target *leshyModeTarget,
	desiredOverride *PersistedDesiredState,
) (leshyRenderPolicy, error) {
	m.mu.Lock()
	socket := m.managedSocket
	activationID := m.managedActivationID
	generation := m.modeGeneration
	m.mu.Unlock()
	if target != nil {
		switch target.Mode {
		case ManagedLeshyManaged:
			if target.Socket == "" {
				return leshyRenderPolicy{}, fmt.Errorf("managed mode requires the kikimora_socket path")
			}
			socket = target.Socket
			activationID = target.ActivationID
			generation = target.ModeGeneration
		case ManagedLeshyLocal:
			socket = ""
			activationID = ""
			generation = 0
		default:
			return leshyRenderPolicy{}, fmt.Errorf("unknown committed mode %q", target.Mode)
		}
	}
	if socket != "" && m.stateDir == "" {
		return leshyRenderPolicy{}, fmt.Errorf("a managed configuration requires the core state directory")
	}
	mode := ManagedLeshyLocal
	if socket != "" {
		mode = ManagedLeshyManaged
	}
	routingDir := m.routingDirectory()
	// PC8A §1.3: render ONLY from the committed strict caches. bypassMode is
	// loaded (strictly) on first read; the IPv6 cache comes from the same
	// strict startup load or the committed live-policy mutations. A file
	// modified behind the running core never silently changes runtime truth.
	m.mu.Lock()
	if !m.bypassModeLoaded {
		strict, err := config.ReadBypassModeStrict(m.bypassPath())
		if err != nil {
			m.mu.Unlock()
			return leshyRenderPolicy{}, fmt.Errorf("load the bypass decision: %w", err)
		}
		m.bypassMode = strict
		m.bypassModeLoaded = true
	}
	bypass := m.bypassMode
	var desiredSnapshot *PersistedDesiredState
	if desiredOverride != nil {
		snapshot := clonePersistedDesiredState(*desiredOverride)
		desiredSnapshot = &snapshot
	} else if m.desiredRenderSnapshot != nil {
		snapshot := clonePersistedDesiredState(*m.desiredRenderSnapshot)
		desiredSnapshot = &snapshot
	}
	ipv6 := make(map[string]bool, len(m.roleIPv6))
	if m.roleIPv6Loaded {
		for role, enabled := range m.roleIPv6 {
			ipv6[role] = enabled
		}
	}
	roleZones, err := roleZonesForLoadedRoles(m.roles)
	if err != nil {
		m.mu.Unlock()
		return leshyRenderPolicy{}, err
	}
	m.mu.Unlock()
	if desiredSnapshot != nil && desiredStateAllOff(*desiredSnapshot) {
		bypass = config.BypassDirect
	}
	return leshyRenderPolicy{
		Mode:           mode,
		Socket:         socket,
		ActivationID:   activationID,
		ModeGeneration: generation,
		BypassMode:     bypass,
		RoleZones:      roleZones,
		RoleIPv6:       ipv6,
		RoutingDir:     routingDir,
		PublicationDir: m.leshyPublicationDirectory(),
	}, nil
}

// renderLeshyConfig renders the exact generated-config bytes for one explicit
// policy. It is a pure function of the policy plus the role/list files: no
// Manager field is read or written here.
func (m *Manager) renderLeshyConfig(policy leshyRenderPolicy) ([]byte, error) {
	data, _, err := m.renderLeshyConfigWithZones(policy)
	return data, err
}

// renderLeshyConfigWithZones returns the generated bytes and the exact zone
// snapshot used to produce them. Callers that need to prove a rendered zone
// against the source policy must use both results from this single render.
func (m *Manager) renderLeshyConfigWithZones(policy leshyRenderPolicy) ([]byte, []config.LeshyZoneSpec, error) {
	server, err := m.buildLeshyServer(m.leshyConfigFile(), policy.Socket, policy.ActivationID, policy.ModeGeneration)
	if err != nil {
		return nil, nil, err
	}
	zones, err := config.BuildLeshyZonesForRoles(policy.RoutingDir, policy.PublicationDir, policy.BypassMode, policy.RoleZones)
	if err != nil {
		return nil, nil, err
	}
	applyRoleIPv6Settings(zones, policy.RoleZones, policy.RoleIPv6, policy.BypassMode)
	data, err := config.RenderLeshyConfig(server, zones)
	if err != nil {
		return nil, nil, err
	}
	return data, zones, nil
}

// writeLeshyConfigPolicyLocked renders and atomically replaces the generated
// configuration for one explicit policy. The caller holds policyMu.
func (m *Manager) writeLeshyConfigPolicyLocked(policy leshyRenderPolicy) error {
	data, err := m.renderLeshyConfig(policy)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomicFile(m.leshyConfigFile(), data, 0o644)
}

// regenerateLeshyConfigPolicyLocked re-renders the generated configuration
// from the current committed policy. The caller holds policyMu.
func (m *Manager) regenerateLeshyConfigPolicyLocked() error {
	policy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return err
	}
	return m.writeLeshyConfigPolicyLocked(policy)
}

// regenerateLeshyConfigWithDesiredSnapshotPolicyLocked performs one generated
// config write from a caller-owned desired snapshot without changing the
// manager's durable render snapshot. The caller holds policyMu.
func (m *Manager) regenerateLeshyConfigWithDesiredSnapshotPolicyLocked(desired PersistedDesiredState) error {
	policy, err := m.captureLeshyRenderPolicyWithDesiredSnapshotLocked(nil, &desired)
	if err != nil {
		return err
	}
	return m.writeLeshyConfigPolicyLocked(policy)
}

// RegenerateLeshyConfig writes the router configuration from the roles and their lists. The file
// is a product of the core: hand edits are lost by design, the lists are the source of truth.
// The write is part of the policyMu-serialized policy transaction (AUD2 §3.5).
func (m *Manager) RegenerateLeshyConfig() error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	return m.regenerateLeshyConfigPolicyLocked()
}

// buildLeshyServer composes the server section for one mode. An empty socket
// means local mode, which must not carry any managed-only field.
func (m *Manager) buildLeshyServer(path, socket, activationID string, generation uint64) (config.LeshyServer, error) {
	// PC8A §1.3: an existing generated config must parse — a malformed file
	// is a regeneration error, never silent default DNS/server settings.
	// Omitted fields still mean the current defaults.
	server, err := config.ReadLeshyServerForRegeneration(path)
	if err != nil {
		return server, err
	}
	if socket != "" {
		if m.stateDir == "" {
			return server, fmt.Errorf("a managed configuration requires the core state directory")
		}
		server.RoutingBackend = "kikimora"
		server.KikimoraSocket = socket
		server.KikimoraAuthFile = PrivilegedAuthKeyPath(m.stateDir)
		server.KikimoraActivationID = activationID
		server.KikimoraModeGeneration = generation
		return server, nil
	}
	// The rollback must strip every managed key even though they are still in
	// the file this generation reads back: the core owns the generated
	// configuration, hand edits are lost by design.
	server.RoutingBackend = ""
	server.KikimoraSocket = ""
	server.KikimoraAuthFile = ""
	server.KikimoraActivationID = ""
	server.KikimoraModeGeneration = 0
	return server, nil
}

// buildLeshyZones composes the zone list the generated configuration carries.
func (m *Manager) buildLeshyZones() ([]config.LeshyZoneSpec, error) {
	// One publication root shared with the leshy.FileBridge (U5): a direct
	// config.DefaultLeshyVPNDir() call here would route generated zones
	// outside an injected runtime root.
	vpnDir := m.leshyPublicationDirectory()

	// PC8A §1.3: the verification oracle mirrors runtime truth — the strict
	// committed bypass cache and the IPv6 policy cache, not permissive disk
	// reads.
	m.mu.Lock()
	if !m.bypassModeLoaded {
		strict, err := config.ReadBypassModeStrict(m.bypassPath())
		if err != nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("load the bypass decision: %w", err)
		}
		m.bypassMode = strict
		m.bypassModeLoaded = true
	}
	bypass := m.bypassMode
	settings := make(map[string]bool, len(m.roleIPv6))
	if m.roleIPv6Loaded {
		for role, enabled := range m.roleIPv6 {
			settings[role] = enabled
		}
	}
	roleZones, err := roleZonesForLoadedRoles(m.roles)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.mu.Unlock()
	zones, err := config.BuildLeshyZonesForRoles(m.routingDirectory(), vpnDir, bypass, roleZones)
	if err != nil {
		return nil, err
	}
	// Per-role IPv6 policy (default: on). The controller's per-family
	// readiness still decides what actually routes; this flag only lets the
	// operator opt a role out of AAAA handling entirely.
	applyRoleIPv6Settings(zones, roleZones, settings, bypass)
	return zones, nil
}

// RegenerateLeshyConfigForMode writes the router configuration for an
// explicit committed mode (08D1 §31.17): the transition-journal recovery
// (Stage 6) calls it with the journal target; ordinary startup keeps
// RegenerateLeshyConfig, which reads the restored committed mode. The target
// identity is passed explicitly — the renderer never temporarily mutates the
// live Manager mode fields to produce target bytes (AUD2 §3.6).
func (m *Manager) RegenerateLeshyConfigForMode(mode ManagedLeshyMode, socket, activationID string, generation uint64) error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	return m.regenerateLeshyConfigForModePolicyLocked(mode, socket, activationID, generation)
}

// regenerateLeshyConfigForModePolicyLocked is the policyMu-locked
// RegenerateLeshyConfigForMode body: mode transitions enter policyMu before
// their writer-lock transaction and call this directly.
func (m *Manager) regenerateLeshyConfigForModePolicyLocked(mode ManagedLeshyMode, socket, activationID string, generation uint64) error {
	policy, err := m.captureLeshyRenderPolicyLocked(&leshyModeTarget{
		Mode:           mode,
		Socket:         socket,
		ActivationID:   activationID,
		ModeGeneration: generation,
	})
	if err != nil {
		return err
	}
	return m.writeLeshyConfigPolicyLocked(policy)
}

// renderLeshyConfigForTarget renders the exact generated-config bytes for an
// explicit mode target without writing them: the mode transactions need the
// bytes for their journaled digest before anything is committed. The caller
// holds policyMu (Enable/Disable/Recover enter it before the writer lock).
func (m *Manager) renderLeshyConfigForTarget(target *leshyModeTarget) ([]byte, error) {
	policy, err := m.captureLeshyRenderPolicyLocked(target)
	if err != nil {
		return nil, err
	}
	return m.renderLeshyConfig(policy)
}

// RoleIPv6 returns the role's AAAA enable policy from the committed strict
// cache (PC8A §1.3): disk truth is loaded once at startup and moved only by
// committed live policy mutations.
func (m *Manager) RoleIPv6(role string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.roleIPv6Locked(role)
}

// roleIPv6Locked is the lock-held read used by the snapshot composition.
// Callers hold m.mu.
func (m *Manager) roleIPv6Locked(role string) bool {
	if m.roleIPv6Loaded {
		if enabled, ok := m.roleIPv6[role]; ok {
			return enabled
		}
		return config.DefaultLeshyIPv6
	}
	// Cache not loaded (development/test manager without a startup strict
	// load): fall back to a strict read of the current policy file.
	settings, err := config.ReadRoleIPv6SettingsStrict(m.routingDirectory())
	if err != nil {
		return config.DefaultLeshyIPv6
	}
	if enabled, ok := settings[role]; ok {
		return enabled
	}
	return config.DefaultLeshyIPv6
}

// SetRoleIPv6 stores the role's AAAA enable policy as one fail-closed live
// policy transaction (AUD2B, 2026-11-16 post-e7ec9c2 audit §3.5): the
// setting file, the generated configuration and the running Leshy commit
// together, and a successful call reloads Leshy exactly once. On any failure
// the exact previous role-ipv6.json bytes/existence are restored, the old
// generated config is rewritten from the captured old policy and the old
// policy is reloaded, so the running router never keeps a policy the API
// reported as failed.
func (m *Manager) SetRoleIPv6(role string, enabled bool) error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectPolicyMutationLocked("change the role IPv6 policy", ""); err != nil {
		return err
	}
	// Serialize membership and lifecycle checks with retirement. Checking the
	// role before policyMu lets a concurrent removal delete it before this
	// transaction writes an orphan IPv6 policy.
	m.mu.Lock()
	_, known := m.roles[role]
	m.mu.Unlock()
	if !known {
		return fmt.Errorf("unknown role %q", role)
	}
	if err := m.rejectManagedRoleLifecycleConflict(role); err != nil {
		return err
	}
	ctx := context.Background()
	routingDir := m.routingDirectory()
	path := config.RoleIPv6SettingsPath(routingDir)
	// PC8A §1.2: a pre-existing unreadable policy file is an error BEFORE any
	// mutation — never misclassified as absent.
	snapshot, err := snapshotPolicyFile(path)
	if err != nil {
		return err
	}

	oldPolicy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return err
	}

	if _, err := config.WriteRoleIPv6Setting(routingDir, role, enabled); err != nil {
		return err
	}
	// The committed cache moves to the target before the regenerate so the
	// renderer reflects the durable policy (PC8A §1.3); a rollback restores
	// the snapshot content into the cache.
	m.mu.Lock()
	if m.roleIPv6 == nil {
		m.roleIPv6 = make(map[string]bool)
	}
	m.roleIPv6[role] = enabled
	m.roleIPv6Loaded = true
	m.mu.Unlock()
	if err := m.regenerateLeshyConfigPolicyLocked(); err != nil {
		rollbackErr := m.rollbackRoleIPv6Policy(ctx, snapshot, oldPolicy)
		if rollbackErr != nil {
			// PC8A §1.9: an unproved rollback quarantines the policy
			// authority — route_authority_ready=false until an explicit
			// reproof.
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, role, "the IPv6 policy rollback is unproved: "+rollbackErr.Error())
			m.mu.Unlock()
		}
		return errors.Join(
			fmt.Errorf("write the generated router configuration: %w", err), rollbackErr)
	}
	if err := m.reloadLeshy(ctx); err != nil {
		rollbackErr := m.rollbackRoleIPv6Policy(ctx, snapshot, oldPolicy)
		if rollbackErr != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, role, "the IPv6 policy rollback is unproved: "+rollbackErr.Error())
			m.mu.Unlock()
		}
		return errors.Join(
			fmt.Errorf("reload Leshy after the IPv6 policy change: %w", err), rollbackErr)
	}
	// The mutation committed; notify the subscribers.
	m.mu.Lock()
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}

// policyFileSnapshot is the exact-byte image of one authoritative policy
// source file (PC8A §1.2): existence, bytes and mode, with read errors
// reported as errors BEFORE any mutation instead of being misread as "the
// file is absent".
type policyFileSnapshot struct {
	Path    string
	Existed bool
	Data    []byte
	Mode    os.FileMode
}

// restorePolicyFile writes the exact captured image back: original bytes and
// original mode when the file existed, durable removal when it did not. It is the
// byte-for-byte rollback a failed edit needs (09G-W5.7); re-encoding a parsed
// configuration would normalize formatting and could not claim an exact restore.
func restorePolicyFile(snapshot policyFileSnapshot) error {
	if !snapshot.Existed {
		if err := fsutil.RemoveDurable(snapshot.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", snapshot.Path, err)
		}
		return nil
	}
	mode := snapshot.Mode
	if mode == 0 {
		mode = 0o600
	}
	if err := fsutil.WriteAtomicFile(snapshot.Path, snapshot.Data, mode); err != nil {
		return fmt.Errorf("restore %s: %w", snapshot.Path, err)
	}
	return nil
}

// snapshotPolicyFile captures the exact state of one policy file. Any stat or
// read error other than a clean absence is an error: a rollback that misclassifies
// a pre-existing unreadable file as absent would durably delete user policy.
func snapshotPolicyFile(path string) (policyFileSnapshot, error) {
	info, statErr := os.Stat(path)
	if errors.Is(statErr, os.ErrNotExist) {
		return policyFileSnapshot{Path: path}, nil
	}
	if statErr != nil {
		return policyFileSnapshot{}, fmt.Errorf("snapshot %s: %w", path, statErr)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		return policyFileSnapshot{}, fmt.Errorf("snapshot %s: %w", path, readErr)
	}
	return policyFileSnapshot{Path: path, Existed: true, Data: data, Mode: info.Mode().Perm()}, nil
}

// Restore returns the file to its exact pre-transaction state durably
// (PC8A §1.2): exact bytes and mode through the shared atomic primitive, or a
// durable removal when the transaction created the file.
func (s policyFileSnapshot) Restore() error {
	if !s.Existed {
		if err := fsutil.RemoveDurable(s.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("restore absent %s: %w", s.Path, err)
		}
		return nil
	}
	if err := fsutil.WriteAtomicFile(s.Path, s.Data, s.Mode); err != nil {
		return fmt.Errorf("restore %s: %w", s.Path, err)
	}
	return nil
}

// rollbackRoleIPv6Policy restores the exact previous role-ipv6.json
// bytes/mode/existence through the durable snapshot primitive, rewrites the
// generated configuration from the captured old policy and reloads the old
// policy. Best effort: the caller's error stays visible, and any rollback
// step that cannot be proven quarantines the policy authority (PC8A §1.9).
func (m *Manager) rollbackRoleIPv6Policy(ctx context.Context, snapshot policyFileSnapshot, oldPolicy leshyRenderPolicy) error {
	var errs []error
	if err := snapshot.Restore(); err != nil {
		errs = append(errs, fmt.Errorf("restore the IPv6 policy file: %w", err))
	}
	// The strict cache follows the durable file: re-read the restored image.
	if ipv6, err := config.ReadRoleIPv6SettingsStrict(m.routingDirectory()); err == nil {
		m.mu.Lock()
		m.roleIPv6 = ipv6
		m.roleIPv6Loaded = true
		m.mu.Unlock()
	}
	if err := m.writeLeshyConfigPolicyLocked(oldPolicy); err != nil {
		errs = append(errs, fmt.Errorf("restore the generated router configuration: %w", err))
	}
	if err := m.reloadLeshy(ctx); err != nil {
		errs = append(errs, fmt.Errorf("restore the Leshy reload: %w", err))
	}
	return errors.Join(errs...)
}

// bypassPath is where the global bypass decision lives; overridable in tests.
func (m *Manager) bypassPath() string {
	if m.bypassConfigPath != "" {
		return m.bypassConfigPath
	}
	return config.DefaultBypassPath()
}

// bypassModeLocked returns the cached global decision, loading it once from
// disk. The caller holds m.mu.
// ProfileDefaults returns the durable per-profile default preference map
// (09G-W4.3 snapshot field). The caller must not mutate it.
func (m *Manager) ProfileDefaults() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string, len(m.profileDefaults))
	for profile, mode := range m.profileDefaults {
		out[profile] = mode
	}
	return out
}

// ProfileDefault resolves one profile's preference: an explicit entry, or
// "direct" for a known profile without one.
func (m *Manager) ProfileDefault(profile string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if mode, ok := m.profileDefaults[profile]; ok {
		return mode
	}
	return config.BypassDirect
}

// SetProfileDefault stages the per-profile default-route preference
// (09G-W4.3). An INACTIVE profile accepts any valid preference — direct or
// a role of that profile, connected or not — as pure metadata: bypass.conf
// and the running roles stay untouched. The ACTIVE profile commits its
// preference through the protected effective handover; a disconnected role
// is rejected there (zero mutation) because policyMu is never held while a
// Toad starts — the UI stages that choice through the profile switch
// instead.
func (m *Manager) SetProfileDefault(ctx context.Context, profile, mode string) error {
	mode = strings.TrimSpace(mode)
	if err := config.ValidateProfileDefaultMode(mode); err != nil {
		return err
	}
	if m.configDir == "" {
		return fmt.Errorf("the core has no configuration directory")
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectSwitchLocked("changing the profile default route"); err != nil {
		return err
	}
	if err := m.rejectPolicyMutationLocked("change the profile default route", ""); err != nil {
		return err
	}
	if err := m.rejectConfigUpdateLocked("changing the profile default route"); err != nil {
		return err
	}

	m.mu.Lock()
	active := m.activeProfile
	_, profileKnown := m.profileToRoles[profile]
	oldMap := make(map[string]string, len(m.profileDefaults))
	for entry, value := range m.profileDefaults {
		oldMap[entry] = value
	}
	m.mu.Unlock()
	if !profileKnown && profile != "default" {
		return fmt.Errorf("profile %q does not exist", profile)
	}

	// Validate the mode against the profile: direct, or a role that belongs
	// to it (an inactive profile may reference a disconnected role; the
	// active profile's handover requires enabled).
	m.mu.Lock()
	var validationErr error
	if mode != config.BypassDirect {
		validationErr = m.validateBypassRoleForProfileLocked(mode, profile, active == profile)
	}
	m.mu.Unlock()
	if validationErr != nil {
		return validationErr
	}

	inactive := profile != active
	if !inactive && mode != config.BypassDirect {
		m.mu.Lock()
		configuredPreference := m.profileDefaults[profile]
		if configuredPreference == "" {
			configuredPreference = config.BypassDirect
		}
		effectiveMode := m.effectiveBypassModeLocked()
		m.mu.Unlock()
		snapshot := m.Snapshot()
		if mode == configuredPreference {
			return nil
		}
		if snapshot.ManagedMode && effectiveMode == config.BypassDirect && configuredPreference == config.BypassDirect {
			return m.setProfileDefaultDirectOwnerLocked(ctx, profile, mode, oldMap)
		}
	}
	if inactive {
		// Pure metadata: durably write the map, publish, bump. bypass.conf
		// and the running roles are untouched.
		m.mu.Lock()
		clone := make(map[string]string, len(oldMap)+1)
		for entry, value := range oldMap {
			clone[entry] = value
		}
		clone[profile] = mode
		m.mu.Unlock()
		if err := config.WriteProfileDefaults(m.configDir, config.ProfileDefaults{
			Schema: config.ProfileDefaultsSchema, Profiles: clone,
		}); err != nil {
			return err
		}
		m.mu.Lock()
		m.profileDefaults = clone
		m.bumpLocked()
		m.mu.Unlock()
		return nil
	}

	// Active profile: preference + protected effective handover commit as
	// one transaction; a handover failure restores the exact previous map.
	newMap := make(map[string]string, len(oldMap)+1)
	for entry, value := range oldMap {
		newMap[entry] = value
	}
	newMap[profile] = mode
	if err := config.WriteProfileDefaults(m.configDir, config.ProfileDefaults{
		Schema: config.ProfileDefaultsSchema, Profiles: newMap,
	}); err != nil {
		return err
	}
	if err := m.setBypassModeForProfilePolicyLocked(ctx, profile, mode); err != nil {
		// Roll the exact old defaults image back; the handover helper proved
		// its own rollback to the previous owner before returning an error.
		if restoreErr := config.WriteProfileDefaults(m.configDir, config.ProfileDefaults{
			Schema: config.ProfileDefaultsSchema, Profiles: oldMap,
		}); restoreErr != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityProfileDefaults, profile, fmt.Sprintf(
				"the profile-default restore after the failed handover is unproved: %v", restoreErr))
			m.mu.Unlock()
			return fmt.Errorf("the handover failed (%v) and the preference restore failed: %w", err, restoreErr)
		}
		m.mu.Lock()
		m.profileDefaults = oldMap
		m.bumpLocked()
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	m.profileDefaults = newMap
	m.bumpLocked()
	m.mu.Unlock()
	return m.publishDesiredDefaultPolicyProofLocked(ctx)
}

// ReconcileActiveProfileDefault makes the ACTIVE profile's durable
// preference agree with whatever strict bypass.conf recovery proved as the
// effective owner (09G-W4.1). Startup-only: it runs after
// StartupManagedAuthority strict-loaded bypass.conf and before
// ValidateStartupDesiredPolicy. Inactive profile preferences are untouched.
//
// policyMu spans the read-modify-write so a concurrent policy transaction
// cannot interleave during startup; m.mu is taken only briefly.
func (m *Manager) ReconcileActiveProfileDefault(desired PersistedDesiredState) error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()

	// 1. resolve the desired active profile exactly like startup validation.
	profile := desired.ActiveProfile
	if profile == "" {
		profile = "default"
	}
	m.mu.Lock()
	if _, exists := m.profileToRoles[profile]; !exists && profile != "default" {
		if _, hasDefault := m.profileToRoles["default"]; !hasDefault {
			m.mu.Unlock()
			return fmt.Errorf("reconcile active profile default: persisted profile %q is not configured and no default profile exists", profile)
		}
		profile = "default"
	}
	// 2. the strict effective owner.
	mode := m.bypassModeLocked()
	if mode == "" {
		mode = config.BypassDirect
	}
	allOff := true
	for _, enabled := range desired.Roles {
		if enabled {
			allOff = false
			break
		}
	}
	// A runtime DisconnectAll commits effective direct while preserving the
	// profile's saved owner as a dormant preference. Reconcile that startup
	// state without overwriting the preference from bypass.conf.
	if allOff && mode == config.BypassDirect {
		if preference := m.profileDefaults[profile]; preference != "" && preference != config.BypassDirect {
			mode = preference
		}
	}
	// 3. a non-direct owner must exist and belong to the resolved profile.
	if mode != "" && mode != config.BypassDirect {
		role, known := m.roles[mode]
		if !known {
			m.mu.Unlock()
			return fmt.Errorf("reconcile active profile default: bypass owner %q is not a loaded role", mode)
		}
		if !slices.Contains(role.cfg.Profiles, profile) && profile != "default" {
			m.mu.Unlock()
			return fmt.Errorf("reconcile active profile default: bypass owner %q does not belong to profile %q", mode, profile)
		}
	}
	// 4. already agreed: nothing to do.
	if current, ok := m.profileDefaults[profile]; ok && current == mode {
		m.mu.Unlock()
		return nil
	}
	// 5.-6. clone, assign, durably write with no m.mu held.
	clone := make(map[string]string, len(m.profileDefaults)+1)
	for p, entry := range m.profileDefaults {
		clone[p] = entry
	}
	clone[profile] = mode
	m.mu.Unlock()
	if m.configDir == "" {
		return fmt.Errorf("reconcile active profile default: the core has no configuration directory")
	}
	if err := config.WriteProfileDefaults(m.configDir, config.ProfileDefaults{
		Schema:   config.ProfileDefaultsSchema,
		Profiles: clone,
	}); err != nil {
		return fmt.Errorf("reconcile active profile default: %w", err)
	}
	// 7. publish in memory.
	m.mu.Lock()
	m.profileDefaults = clone
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}

func (m *Manager) bypassModeLocked() string {
	if !m.bypassModeLoaded {
		m.bypassMode = config.ReadBypassMode(m.bypassPath())
		m.bypassModeLoaded = true
	}
	return m.bypassMode
}

// bypassOwnerLocked returns the role currently carrying the global catch-all
// zone. "direct" (or a role that is no longer loaded) means no owner.
func (m *Manager) bypassOwnerLocked() (string, bool) {
	mode := m.bypassModeLocked()
	if mode == "" || mode == config.BypassDirect {
		return "", false
	}
	if _, ok := m.roles[mode]; !ok {
		return "", false
	}
	return mode, true
}

// beginBypassTransitionLocked closes admission with a new epoch. Callers hold
// m.mu, and the transition remains active until commit or a proven rollback.
func (m *Manager) beginBypassTransitionLocked(from, to string) {
	m.bypassTransitionEpoch++
	if m.bypassTransitionEpoch == 0 {
		m.bypassTransitionEpoch++
	}
	m.bypassTransition = bypassTransition{
		Active: true, From: from, To: to,
		OperationID:  fmt.Sprintf("bypass-%d", m.bypassTransitionEpoch),
		ActivationID: m.managedActivationID,
	}
}

// clearBypassTransitionLocked reopens admission with a fresh epoch so a
// request queued before the fence cannot become valid again after rollback.
// Callers hold m.mu.
func (m *Manager) clearBypassTransitionLocked() {
	if m.bypassTransition.Active {
		m.bypassTransitionEpoch++
		if m.bypassTransitionEpoch == 0 {
			m.bypassTransitionEpoch++
		}
	}
	m.bypassTransition = bypassTransition{}
}

// bypassTransitionActive reports whether a global default-route owner switch
// is in flight (AUD2 §3.3): while active, external bypass intents are
// fenced.
func (m *Manager) bypassTransitionActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bypassTransition.Active
}

// validateProfileBypassLocked rejects a profile switch that would leave the
// global default route pointing at a role the target profile disables. It runs
// before any desired-state mutation (PROD2B, 2026-11-16 audit §4).
func (m *Manager) validateProfileBypassLocked(profile string) error {
	mode := m.bypassModeLocked()
	if mode == "" || mode == config.BypassDirect {
		return nil
	}
	if !slices.Contains(m.profileToRoles[profile], mode) {
		return fmt.Errorf("profile %q does not contain the global default-route role %q; set the default route to %q first", profile, mode, config.BypassDirect)
	}
	return nil
}

// validateBypassRoleLocked rejects a default-route role that does not exist or
// that the active profile disables.
func (m *Manager) validateBypassRoleLocked(role string) error {
	// The historical shape: the active profile, requireEnabled=true
	// (09G-W4.3 keeps the old contract for the public wrapper).
	return m.validateBypassRoleForProfileLocked(role, m.activeProfile, true)
}

// validateBypassRoleForProfileLocked checks one candidate default-route owner
// against an explicit profile (09G-W4.3): existence, membership in THAT
// profile, the managed zone identity, no removal fence and — when
// requireEnabled is set — an enabled role. Callers hold m.mu.
func (m *Manager) validateBypassRoleForProfileLocked(
	role string,
	profile string,
	requireEnabled bool,
) error {
	r, ok := m.roles[role]
	if !ok {
		return fmt.Errorf("unknown role %q for the global default route", role)
	}
	if !slices.Contains(m.profileToRoles[profile], role) {
		return fmt.Errorf("role %q does not belong to the profile %q", role, profile)
	}
	// PC8A §1.5 / R8A §1.3: in managed mode EVERY default-route role must
	// carry a stable unique managed zone identity — the guard is gated only
	// on the committed socket, never on whether the broken role already made
	// it into the managed-role set.
	if m.managedSocket != "" {
		if err := m.validateManagedRouteIdentityLocked(role); err != nil {
			return err
		}
	}
	// R8A §1.7: a role pending removal must not become the default route.
	if r.removalPending {
		return fmt.Errorf("role %q is pending removal; it cannot become the global default route", role)
	}
	// R8B §2.7 (requireEnabled): a disconnected role must not become the
	// durable default route — the policy would point at a tunnel the
	// operator turned off. An inactive-profile PREFERENCE may reference a
	// disconnected role; only the effective handover requires enabled.
	if requireEnabled && r.enabled == false {
		return fmt.Errorf(
			"role %q is disconnected; connect it before making it the global default route",
			role)
	}
	return nil
}

// validateManagedRouteIdentityLocked rejects a role that cannot own managed
// selected traffic: it must exist and carry a non-empty Leshy zone that is
// unique across the loaded roles (PC8A §1.5). Callers hold m.mu.
func (m *Manager) validateManagedRouteIdentityLocked(role string) error {
	r, ok := m.roles[role]
	if !ok {
		return fmt.Errorf("unknown role %q", role)
	}
	zone := r.cfg.EffectiveEndpointPolicy().Zone
	if zone == "" {
		return fmt.Errorf(
			"role %q cannot own the global default route in managed mode because it has no leshy_zone; add leshy_zone = %q (or recreate/import the tunnel) and retry",
			role, role)
	}
	for name, other := range m.roles {
		if name == role {
			continue
		}
		if other.cfg.EffectiveEndpointPolicy().Zone == zone {
			return fmt.Errorf("managed zone %q is claimed by roles %q and %q; a managed zone must map to exactly one role", zone, role, name)
		}
	}
	return nil
}

// requireBypassInProfileLocked rejects a membership edit whose new role set
// would drop the current global default-route role from the active profile.
func (m *Manager) requireBypassInProfileLocked(wanted map[string]bool) error {
	mode := m.bypassModeLocked()
	if mode == "" || mode == config.BypassDirect {
		return nil
	}
	if !wanted[mode] {
		return fmt.Errorf("the active profile must keep the global default-route role %q; set the default route to %q first", mode, config.BypassDirect)
	}
	return nil
}

// BypassMode returns the current global decision: "direct" or a role name.
func (m *Manager) BypassMode() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bypassModeLocked()
}

// SetBypassMode moves the global default route as one fail-closed
// route-authority transaction (AUD2, 2026-11-16 post-e7ec9c2 audit §3.3):
// the switch arms a bypass transition fence, the old owner's synthetic zone
// is drained through the internal explicit-owner flush, the new owner is
// committed and Leshy reloads, and only then does the core accept intents for
// the new owner. While the transition is active no external bypass Ensure,
// Forget or Flush can re-add the old owner, because the resolver reports the
// transition instead of a routable owner. A failed rewrite or reload restores
// the previous mode, the bypass file, the captured old generated config and
// the old Leshy policy, and returns a visible error instead of exposing a
// half-switched default path.
func (m *Manager) SetBypassMode(mode string) error {
	// 09G-W4.3: the compatibility wrapper — the effective owner change is
	// scoped to the ACTIVE profile and runs the protected handover body
	// through the profile-aware private path.
	ctx := context.Background()
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = config.BypassDirect
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectSwitchLocked("changing the default route"); err != nil {
		return err
	}
	if retry, err := m.validateEmptyBypassModeRetry(ctx, mode); err != nil {
		return err
	} else if !retry {
		if err := m.rejectPolicyMutationLocked("change the default route", ""); err != nil {
			return err
		}
	}
	if err := m.rejectConfigUpdateLocked("changing the default route"); err != nil {
		return err
	}
	m.mu.Lock()
	active := m.activeProfile
	oldMap := make(map[string]string, len(m.profileDefaults))
	for profile, preference := range m.profileDefaults {
		oldMap[profile] = preference
	}
	m.mu.Unlock()
	if active == "" {
		active = "default"
	}
	newMap := make(map[string]string, len(oldMap)+1)
	for profile, preference := range oldMap {
		newMap[profile] = preference
	}
	newMap[active] = mode
	defaultsWritten := false
	if m.configDir != "" {
		if err := config.WriteProfileDefaults(m.configDir, config.ProfileDefaults{
			Schema: config.ProfileDefaultsSchema, Profiles: newMap,
		}); err != nil {
			return err
		}
		defaultsWritten = true
	}
	if err := m.setBypassModeForProfilePolicyLocked(ctx, active, mode); err != nil {
		if defaultsWritten {
			strictMode, strictErr := config.ReadBypassModeStrict(m.bypassPath())
			if strictErr != nil {
				m.mu.Lock()
				m.quarantinePolicyAuthorityLocked(policyAuthorityProfileDefaults, active, fmt.Sprintf(
					"the durable default-route owner is unreadable after SetBypassMode failed: %v", strictErr))
				m.mu.Unlock()
				return errors.Join(err, fmt.Errorf("read the durable default-route owner after SetBypassMode failed: %w", strictErr))
			}
			if strictMode == "" {
				strictMode = config.BypassDirect
			}
			if strictMode == mode {
				// The target owner is already durable. A later route-proof or
				// recovery failure must not roll the profile default behind it.
				m.mu.Lock()
				m.profileDefaults = newMap
				m.bumpLocked()
				m.mu.Unlock()
				if persistErr := config.WriteProfileDefaults(m.configDir, config.ProfileDefaults{
					Schema: config.ProfileDefaultsSchema, Profiles: newMap,
				}); persistErr != nil {
					m.mu.Lock()
					m.quarantinePolicyAuthorityLocked(policyAuthorityProfileDefaults, active, fmt.Sprintf(
						"the target default-route owner is committed but profile defaults could not be retained: %v", persistErr))
					m.mu.Unlock()
					return errors.Join(err, fmt.Errorf("retain committed target profile defaults: %w", persistErr))
				}
				return err
			}
			if restoreErr := config.WriteProfileDefaults(m.configDir, config.ProfileDefaults{
				Schema: config.ProfileDefaultsSchema, Profiles: oldMap,
			}); restoreErr != nil {
				m.mu.Lock()
				m.quarantinePolicyAuthorityLocked(policyAuthorityProfileDefaults, active, fmt.Sprintf(
					"the profile-default restore after SetBypassMode failed is unproved: %v", restoreErr))
				m.mu.Unlock()
				return errors.Join(err, fmt.Errorf("restore the previous profile defaults: %w", restoreErr))
			}
		}
		return err
	}
	m.mu.Lock()
	m.profileDefaults = newMap
	m.bumpLocked()
	m.mu.Unlock()
	return m.publishDesiredDefaultPolicyProofLocked(ctx)
}

// validateEmptyBypassModeRetry admits only the exact in-memory retry whose
// durable owner was restored by ReprovePolicyAuthority and whose failed
// attempt owned no selected routes. A route-bearing retry needs its durable
// handover journal and permit proofs; those are never inferred from this
// no-journal path.
func (m *Manager) validateEmptyBypassModeRetry(ctx context.Context, requested string) (bool, error) {
	m.mu.Lock()
	transition := m.bypassTransition
	managedActivationID := m.managedActivationID
	if !transition.Active {
		m.mu.Unlock()
		return false, nil
	}
	if transition.OperationID == "" || transition.ActivationID != managedActivationID {
		m.mu.Unlock()
		return false, fmt.Errorf("pending default-route retry identity does not match the active policy generation")
	}
	if transition.To != requested {
		m.mu.Unlock()
		return false, fmt.Errorf("default-route handover to %q is still pending; retry its exact target", transition.To)
	}
	if m.disconnectAllPending || m.compositionTransition.Active || m.profileCompositionNeedsRestart ||
		m.roleConfigUpdate.Active || len(m.policyAuthorityBlockers) != 0 ||
		len(m.bypassHandoverBlockers) != 0 || len(m.bypassRecoveryOwners) != 0 || m.startupBypassDrainOwner != "" {
		m.mu.Unlock()
		return false, fmt.Errorf("the pending default-route handover has unrelated recovery blockers")
	}
	stateDir := m.stateDir
	selectedRoutes := m.selectedRoutes
	from := transition.From
	m.mu.Unlock()

	if from == "" {
		from = config.BypassDirect
	}
	strictMode, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return false, fmt.Errorf("read strict owner for the pending default-route retry: %w", err)
	}
	if strictMode == "" {
		strictMode = config.BypassDirect
	}
	if strictMode != from {
		return false, fmt.Errorf("pending default-route retry expects source %q, durable owner is %q", from, strictMode)
	}
	if stateDir != "" {
		journal, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil {
			return false, fmt.Errorf("read pending default-route retry journal: %w", err)
		}
		if exists {
			return false, fmt.Errorf("pending default-route retry %s has a durable handover journal and requires route-proof recovery", journal.ID)
		}
	}
	if selectedRoutes == nil {
		return false, fmt.Errorf("pending default-route retry has no selected-route manager to prove it owns no routes")
	}
	intents, err := selectedRoutes.SnapshotBypassIntents(from)
	if err != nil {
		return false, fmt.Errorf("inspect source routes for pending default-route retry: %w", err)
	}
	if len(intents) != 0 {
		return false, fmt.Errorf("pending default-route retry has %d selected routes but no matching durable handover journal", len(intents))
	}
	return true, nil
}

// setBypassModeForProfilePolicyLocked performs the protected effective
// default-owner change for one profile (09G-W4.3). The caller holds
// policyMu; the helper must never acquire it again.
func (m *Manager) setBypassModeForProfilePolicyLocked(
	ctx context.Context,
	profile string,
	mode string,
) error {
	return m.applyBypassModeForProfilePolicyLocked(ctx, profile, mode, true)
}

// setEffectiveBypassModeForProfilePolicyLocked changes only the rendered and
// running Leshy policy. Same-profile desired transitions use this path because
// bypass.conf remains the configured owner while all-off runtime policy is
// direct.
func (m *Manager) setEffectiveBypassModeForProfilePolicyLocked(
	ctx context.Context,
	profile string,
	mode string,
) error {
	return m.applyBypassModeForProfilePolicyLocked(ctx, profile, mode, false)
}

func (m *Manager) applyBypassModeForProfilePolicyLocked(
	ctx context.Context,
	profile string,
	mode string,
	persistConfiguredOwner bool,
) error {
	// The bypass commit is part of the same policy transaction as the profile
	// and membership edits (AUD1 §2.4): validation and commit must observe one
	// serialized composition, otherwise a concurrent membership edit could
	// disable the new owner between validation and commit.
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = config.BypassDirect
	}

	m.mu.Lock()
	if mode != config.BypassDirect {
		if err := m.validateBypassRoleForProfileLocked(mode, profile, true); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	previous := m.bypassModeLocked()
	oldOwner, _ := m.bypassOwnerLocked()
	previousConfiguredOwner := m.configuredBypassOwner
	configuredOwner := previousConfiguredOwner
	if configuredOwner == "" {
		configuredOwner = m.profileDefaults[profile]
	}
	m.mu.Unlock()
	if !persistConfiguredOwner {
		durableMode, err := config.ReadBypassModeStrict(m.bypassPath())
		if err != nil {
			return fmt.Errorf("read configured owner before runtime-only policy change: %w", err)
		}
		if durableMode == "" {
			durableMode = config.BypassDirect
		}
		if configuredOwner == "" {
			configuredOwner = durableMode
		}
		if durableMode != configuredOwner {
			return fmt.Errorf("runtime-only policy change expects configured owner %q, found %q", configuredOwner, durableMode)
		}
	}

	newOwner := ""
	if mode != config.BypassDirect {
		newOwner = mode
	}
	targetMode := mode
	m.mu.Lock()
	composition := m.compositionTransition
	directOwnerProfileTransition := !persistConfiguredOwner && oldOwner == "" && newOwner != "" &&
		composition.Active && (composition.Intent == ProfileSwitchIntentConnectRole || composition.Intent == ProfileSwitchIntentConnectAll) &&
		composition.FromDefault == config.BypassDirect && composition.ToDefault == newOwner
	m.mu.Unlock()

	// PC8A §1.2: capture the exact bypass.conf image BEFORE any mutation. A
	// pre-existing unreadable file is an error here, never "absent" — the
	// rollback would otherwise durably delete live user policy.
	bypassSnapshot, err := snapshotPolicyFile(m.bypassPath())
	if err != nil {
		return err
	}

	// Capture the old policy before any mutation: the rollback re-renders the
	// generated config from this snapshot instead of re-reading a mixture of
	// already-restored and not-yet-restored files (AUD2 §3.6).
	oldPolicy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return err
	}

	// Arm the transition fence: from here on the old owner is not routable for
	// external bypass intents, so the drain below is a real fence, not a
	// window an Ensure can slip into.
	m.mu.Lock()
	if m.bypassTransition.Active {
		if m.bypassTransition.From != oldOwner || m.bypassTransition.To != targetMode {
			m.mu.Unlock()
			return fmt.Errorf("a different default-route handover %q -> %q is still fenced",
				m.bypassTransition.From, m.bypassTransition.To)
		}
		// An explicit exact retry retains the original fence identity.
	} else {
		m.beginBypassTransitionLocked(oldOwner, targetMode)
	}
	m.mu.Unlock()

	// Role-to-role and role-to-direct changes share one protected recovery
	// state machine. Direct has a source-only journal and no target route.
	handover := oldOwner != "" && oldOwner != newOwner && m.selectedRoutes != nil && m.selectedRoutes.ManagesRole(oldOwner)
	var intents []BypassHandoverIntent
	pendingHandover := false
	if handover {
		var captured []BypassHandoverIntent
		var err error
		if newOwner == "" {
			captured, err = m.selectedRoutes.PrepareBypassDirectHandover(ctx, oldOwner)
		} else {
			captured, err = m.selectedRoutes.PrepareBypassHandover(ctx, oldOwner, newOwner)
		}
		if err != nil {
			m.mu.Lock()
			m.clearBypassTransitionLocked()
			m.mu.Unlock()
			return fmt.Errorf("snapshot the bypass intents from role %q: %w", oldOwner, err)
		}
		intents = captured
		if len(intents) > 0 {
			if newOwner != "" {
				// R8B §2.3/§2.5: preflight the target BEFORE any destructive
				// mutation — readiness, interface, per-family readiness, and
				// every transferred prefix.
				if err := m.selectedRoutes.PreflightBypassTarget(ctx, newOwner, intents); err != nil {
					m.mu.Lock()
					m.clearBypassTransitionLocked()
					m.mu.Unlock()
					return fmt.Errorf("the default-route handover to role %q cannot start: %w", newOwner, err)
				}
			}
			operationID, _, err := m.selectedRoutes.BeginBypassHandoverJournal(oldOwner, targetMode, intents)
			if err != nil {
				m.mu.Lock()
				m.registerBypassHandoverBlockerLocked(oldOwner, m.bypassTransition.OperationID,
					m.bypassTransition.ActivationID, "writing the durable handover journal failed")
				m.mu.Unlock()
				return fmt.Errorf("durably record the default-route handover: %w", err)
			}
			m.mu.Lock()
			activationID := m.bypassTransition.ActivationID
			if m.bypassTransition.OperationID != operationID || m.bypassTransition.From != oldOwner || m.bypassTransition.To != targetMode {
				m.registerBypassHandoverBlockerLocked(oldOwner, operationID, activationID,
					"journal and in-memory transition identities differ")
				m.mu.Unlock()
				return fmt.Errorf("the durable bypass handover does not match the active owner transition")
			}
			m.registerBypassHandoverBlockerLocked(oldOwner, operationID, activationID,
				"protected route transfer is pending")
			m.mu.Unlock()
			pendingHandover = true
		}
	}
	resumePendingHandover := func() error {
		if !pendingHandover {
			return nil
		}
		durableMode, err := config.ReadBypassModeStrict(m.bypassPath())
		if err != nil {
			return fmt.Errorf("read the durable bypass mode before recovery: %w", err)
		}
		if persistConfiguredOwner {
			m.mu.Lock()
			m.bypassMode = durableMode
			m.bypassModeLoaded = true
			m.mu.Unlock()
		} else if durableMode != configuredOwner {
			return fmt.Errorf("runtime-only handover recovery expected configured owner %q, found %q", configuredOwner, durableMode)
		}
		return m.resumeBypassHandoverPolicyLocked(ctx, oldOwner)
	}
	if handover {
		// PC8B §2.2 (2026-11-17 post-X1 audit): protected A->B handover.
		// Every already-resolved catch-all prefix must keep protection at
		// every instant: install proven parks on A's bypass records and
		// remove the A rows while the park evidence stays — the new owner's
		// rows are applied AFTER the new policy commits, below. The zone
		// fence (bypassTransition) denies new external bypass intents; the
		// role is NEVER frozen wholesale (ordinary role-zone routes stay
		// live through the whole handover).
		if err := m.selectedRoutes.ParkAndWithdrawBypass(ctx, oldOwner); err != nil {
			if !persistConfiguredOwner {
				return fmt.Errorf("the committed runtime-only default-route handover from role %q remains pending: %w", oldOwner, err)
			}
			recoveryErr := resumePendingHandover()
			return errors.Join(fmt.Errorf("the protected default-route handover from role %q: %w", oldOwner, err), recoveryErr)
		}
	}

	if persistConfiguredOwner {
		if err := config.WriteBypassMode(m.bypassPath(), mode); err != nil {
			rollback := m.rollbackBypassPolicyLocked(ctx, previous, bypassSnapshot, oldPolicy, true, handover)
			var recoveryErr error
			m.mu.Lock()
			if rollback == nil {
				m.bypassMode = previous
				m.bypassModeLoaded = true
				m.configuredBypassOwner = previousConfiguredOwner
			} else {
				m.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, profile, "the default-route handover rollback is unproved: "+rollback.Error())
			}
			m.mu.Unlock()
			if rollback == nil {
				recoveryErr = resumePendingHandover()
				if !pendingHandover && recoveryErr == nil {
					m.mu.Lock()
					m.clearBypassTransitionLocked()
					m.mu.Unlock()
				}
			}
			return errors.Join(err, rollback, recoveryErr)
		}
	}
	// The committed bypass cache moves to the target BEFORE the regenerate:
	// the renderer must reflect the policy the durable file now carries, and
	// the rollback below restores the exact old image (and cache) or the
	// failure quarantines the authority (PC8A §1.9).
	m.mu.Lock()
	m.bypassMode = mode
	m.bypassModeLoaded = true
	if persistConfiguredOwner {
		m.configuredBypassOwner = mode
	} else {
		m.configuredBypassOwner = configuredOwner
	}
	m.mu.Unlock()
	if err := m.regenerateLeshyConfigPolicyLocked(); err != nil {
		if directOwnerProfileTransition {
			return m.failPendingDirectOwnerConnectTransition(fmt.Errorf("write the generated owner configuration: %w", err))
		}
		rollback := m.rollbackBypassPolicyLocked(ctx, previous, bypassSnapshot, oldPolicy, persistConfiguredOwner, handover)
		var recoveryErr error
		m.mu.Lock()
		m.bypassMode = previous
		m.configuredBypassOwner = previousConfiguredOwner
		m.bumpLocked()
		if rollback != nil {
			m.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, profile, "the default-route rollback is unproved: "+rollback.Error())
		}
		m.mu.Unlock()
		if rollback == nil && persistConfiguredOwner {
			recoveryErr = resumePendingHandover()
			if !pendingHandover && recoveryErr == nil {
				m.mu.Lock()
				m.clearBypassTransitionLocked()
				m.mu.Unlock()
			}
		}
		return errors.Join(fmt.Errorf("write the generated router configuration: %w", err), rollback, recoveryErr)
	}
	reloadLeshy := m.reloadLeshy
	// Only a journaled handover takes the handover reload: its permit is
	// bound to exactly that journal.
	if handover && m.hasDurableBypassHandover() {
		reloadLeshy = m.reloadLeshyForBypassHandover
	} else if directOwnerProfileTransition {
		reloadLeshy = func(reloadCtx context.Context) error {
			return m.reloadLeshyForDirectOwnerConnectRole(reloadCtx, false)
		}
	}
	if err := reloadLeshy(ctx); err != nil {
		if directOwnerProfileTransition {
			return m.failPendingDirectOwnerConnectTransition(err)
		}
		rollback := m.rollbackBypassPolicyLocked(ctx, previous, bypassSnapshot, oldPolicy, persistConfiguredOwner, handover)
		var recoveryErr error
		m.mu.Lock()
		m.bypassMode = previous
		m.configuredBypassOwner = previousConfiguredOwner
		m.bumpLocked()
		if rollback != nil {
			m.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, profile, "the default-route rollback is unproved: "+rollback.Error())
		}
		m.mu.Unlock()
		if rollback == nil && persistConfiguredOwner {
			recoveryErr = resumePendingHandover()
			if !pendingHandover && recoveryErr == nil {
				m.mu.Lock()
				m.clearBypassTransitionLocked()
				m.mu.Unlock()
			}
		}
		return errors.Join(fmt.Errorf("reload Leshy after the global default-route change: %w", err), rollback, recoveryErr)
	}

	if pendingHandover {
		if err := m.resumeBypassHandoverPolicyLocked(ctx, oldOwner); err != nil {
			return fmt.Errorf("resume the committed default-route handover: %w", err)
		}
	} else {
		// A direct-owner ConnectAll has a second, zone-promotion reload after
		// this owner reload. Keep the synthetic bypass fence armed until that
		// promotion has published its exact zone and passed fresh route proof.
		if !directOwnerProfileTransition || composition.Intent != ProfileSwitchIntentConnectAll {
			m.mu.Lock()
			m.clearBypassTransitionLocked()
			m.bumpLocked()
			m.mu.Unlock()
		}
	}
	return nil
}

// rollbackBypassPolicyLocked returns the default route to its previous owner
// after a failed commit: the bypass file, the generated configuration (from
// the captured old policy) and the running Leshy policy. The transition fence
// stays armed for the whole sequence, so no bypass intent can commit between
// the failure and the restored policy. Best effort: the caller's error stays
// visible even when the rollback itself fails. The caller holds policyMu.
func (m *Manager) rollbackBypassPolicyLocked(ctx context.Context, previous string, bypassSnapshot policyFileSnapshot, oldPolicy leshyRenderPolicy, restoreConfiguredOwner bool, handover bool) error {
	if previous == "" {
		previous = config.BypassDirect
	}
	var errs []error
	if restoreConfiguredOwner {
		// PC8A §1.2: restore the exact pre-transaction bypass.conf image
		// durably — an absent file is durably absent again, not rewritten as
		// "direct".
		if err := bypassSnapshot.Restore(); err != nil {
			errs = append(errs, fmt.Errorf("restore the previous default route: %w", err))
		}
	}
	if err := m.writeLeshyConfigPolicyLocked(oldPolicy); err != nil {
		errs = append(errs, fmt.Errorf("restore the generated router configuration: %w", err))
	}
	reloadLeshy := m.reloadLeshy
	if handover && m.hasDurableBypassHandover() {
		reloadLeshy = m.reloadLeshyForBypassHandover
	}
	if err := reloadLeshy(ctx); err != nil {
		errs = append(errs, fmt.Errorf("restore the Leshy reload: %w", err))
	}
	return errors.Join(errs...)
}

// RoutingList returns the current content of one list.
func (m *Manager) RoutingList(name string) (string, error) {
	return config.ReadRoutingList(m.routingDirectory(), name)
}

// SetRoutingListLive replaces one routing list as one fail-closed live policy
// transaction (AUD2B, 2026-11-16 post-e7ec9c2 audit §3.5): the list, the
// generated configuration and the running Leshy commit together. On a
// regenerate or reload failure the exact previous list bytes/existence are
// restored (a list the transaction created is removed again), the old
// generated config is rewritten from the captured old policy and the old
// policy is reloaded. There is no allowed "saved, but Leshy did not restart"
// result: a reload failure is a command failure.
func (m *Manager) SetRoutingListLive(ctx context.Context, name, content string) error {
	if name == config.BypassList {
		return fmt.Errorf("bypass is a global rule, not a list")
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectPolicyMutationLocked("change a routing list", ""); err != nil {
		return err
	}
	// R8A §1.4: every routing list belongs to exactly one loaded role — an
	// orphan list would become a live Leshy zone the core later denies. Keep
	// this check under policyMu so a concurrent retirement cannot remove the
	// role between validation and the list/config writes.
	m.mu.Lock()
	_, known := m.roles[name]
	m.mu.Unlock()
	if !known {
		return fmt.Errorf("unknown role %q for the routing list", name)
	}
	if err := m.rejectManagedRoleLifecycleConflict(name); err != nil {
		return err
	}

	dir := m.routingDirectory()
	listPath := filepath.Join(dir, name+".txt")
	// PC8A §1.2: a pre-existing unreadable list file is an error BEFORE any
	// mutation — never misclassified as absent.
	snapshot, err := snapshotPolicyFile(listPath)
	if err != nil {
		return err
	}
	oldPolicy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return err
	}

	if err := config.WriteRoutingList(dir, name, content); err != nil {
		return err
	}
	if err := m.regenerateLeshyConfigPolicyLocked(); err != nil {
		rollbackErr := m.rollbackRoutingListPolicy(ctx, snapshot, oldPolicy)
		if rollbackErr != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, name, "the routing-list rollback is unproved: "+rollbackErr.Error())
			m.mu.Unlock()
		}
		return errors.Join(
			fmt.Errorf("write the generated router configuration: %w", err), rollbackErr)
	}
	if err := m.reloadLeshy(ctx); err != nil {
		rollbackErr := m.rollbackRoutingListPolicy(ctx, snapshot, oldPolicy)
		if rollbackErr != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, name, "the routing-list rollback is unproved: "+rollbackErr.Error())
			m.mu.Unlock()
		}
		return errors.Join(
			fmt.Errorf("reload Leshy after the list change: %w", err), rollbackErr)
	}
	// The role drawer renders the saved list from the snapshot; the revision
	// bump is what tells every subscriber the policy moved.
	m.mu.Lock()
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}

// rollbackRoutingListPolicy restores the exact previous list
// bytes/existence, rewrites the generated configuration from the captured old
// policy and reloads the old policy. Best effort: the caller's error stays
// visible even when the rollback itself fails.
func (m *Manager) rollbackRoutingListPolicy(ctx context.Context, snapshot policyFileSnapshot, oldPolicy leshyRenderPolicy) error {
	var errs []error
	if err := snapshot.Restore(); err != nil {
		errs = append(errs, fmt.Errorf("restore the routing list: %w", err))
	}
	if err := m.writeLeshyConfigPolicyLocked(oldPolicy); err != nil {
		errs = append(errs, fmt.Errorf("restore the generated router configuration: %w", err))
	}
	if err := m.reloadLeshy(ctx); err != nil {
		errs = append(errs, fmt.Errorf("restore the Leshy reload: %w", err))
	}
	return errors.Join(errs...)
}

// reloadLeshy restarts the router so it re-reads the lists. The hook exists so tests do not
// restart a real service.
func (m *Manager) reloadLeshy(ctx context.Context) error {
	if m.reloadHook != nil {
		return m.reloadHook(ctx)
	}
	if m.ordinaryReloadHook != nil {
		return m.ordinaryReloadHook(ctx)
	}
	return config.ReloadLeshy(ctx)
}

// hasDurableBypassHandover reports whether the active owner transition has
// the journal the handover reload permit requires. A managed owner with no
// bypass record has nothing to protect and writes no journal; its
// default-route change is an ordinary one. Choosing the handover reload
// without the journal failed the change, failed its rollback the same way
// and quarantined the policy authority until the next core start.
func (m *Manager) hasDurableBypassHandover() bool {
	m.mu.Lock()
	operationID := m.bypassTransition.OperationID
	stateDir := m.stateDir
	m.mu.Unlock()
	if stateDir == "" || operationID == "" {
		return false
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	return err == nil && exists && journal.ID == operationID && journal.BypassHandover != nil
}
