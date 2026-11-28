package control

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W4.5-W4.7: the complete profile lifecycle. Rename and remove edit the
// same durable composition as every other profile mutation — role TOMLs,
// profiles.list and profile-defaults.json commit together through
// ProfileCompositionTxn and its undo journal — so a crash never leaves a
// half-renamed or half-deleted profile.

// RenameProfile renames a profile without touching any role's process: the
// role set and the effective default owner are unchanged, only the metadata
// key moves.
func (m *Manager) RenameProfile(ctx context.Context, from, to string) error {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if from == "default" {
		return fmt.Errorf("the default profile cannot be renamed")
	}
	if !config.ValidateInstanceName(to) {
		return fmt.Errorf("invalid profile name %q", to)
	}
	if from == to {
		return nil
	}
	if m.configDir == "" {
		return fmt.Errorf("the core has no configuration directory")
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectSwitchLocked("renaming a profile"); err != nil {
		return err
	}

	m.mu.Lock()
	if _, ok := m.profileToRoles[from]; !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown profile %q", from)
	}
	if _, exists := m.profileToRoles[to]; exists {
		m.mu.Unlock()
		return fmt.Errorf("profile %q already exists", to)
	}
	// Every role that names the old profile is rewritten in the same commit.
	members := make([]string, 0, len(m.roles))
	for name, r := range m.roles {
		if r.cfg != nil && slices.Contains(r.cfg.Profiles, from) {
			members = append(members, name)
		}
	}
	slices.Sort(members)
	changes := make([]membershipChange, 0, len(members))
	for _, name := range members {
		r := m.roles[name]
		next := make([]string, 0, len(r.cfg.Profiles))
		for _, profile := range r.cfg.Profiles {
			if profile == from {
				next = append(next, to)
				continue
			}
			next = append(next, profile)
		}
		changes = append(changes, membershipChange{role: name, profiles: next, old: slices.Clone(r.cfg.Profiles)})
	}
	declared := make([]string, 0, len(m.declaredProfiles)+1)
	for _, profile := range m.declaredProfiles {
		if profile == from {
			declared = append(declared, to)
			continue
		}
		declared = append(declared, profile)
	}
	if !slices.Contains(declared, to) {
		declared = append(declared, to)
	}
	defaults := make(map[string]string, len(m.profileDefaults))
	for profile, mode := range m.profileDefaults {
		if profile == from {
			defaults[to] = mode
			continue
		}
		defaults[profile] = mode
	}
	activeRenamed := m.activeProfile == from
	m.mu.Unlock()

	plan := config.ProfileCompositionPlan{DeclaredProfiles: &declared, ProfileDefaults: &defaults}
	if len(changes) > 0 {
		memberships := make([]config.ProfileMembership, 0, len(changes))
		for _, change := range changes {
			memberships = append(memberships, config.ProfileMembership{Role: change.role, Profiles: change.profiles})
		}
		plan.Memberships = memberships
	}
	tx, undoActive, err := m.prepareProfileCompositionPlan(plan)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return m.failProfileComposition(tx, undoActive, err)
	}

	var previousActive string
	m.mu.Lock()
	for _, change := range changes {
		if r, ok := m.roles[change.role]; ok {
			r.cfg.Profiles = change.profiles
		}
	}
	for i, profile := range m.declaredProfiles {
		if profile == from {
			m.declaredProfiles[i] = to
		}
	}
	if !slices.Contains(m.declaredProfiles, to) {
		m.declaredProfiles = append(m.declaredProfiles, to)
	}
	m.declaredProfiles = slices.DeleteFunc(slices.Clone(m.declaredProfiles), func(p string) bool {
		return p == from && !slices.Contains(declared, from)
	})
	m.profileDefaults = defaults
	if activeRenamed {
		previousActive = m.activeProfile
		m.activeProfile = to
	}
	m.rebuildProfileMapLocked()
	m.bumpLocked()
	m.mu.Unlock()

	if activeRenamed {
		// The composition itself did not change, only its name: persist the
		// renamed active profile as the durable intent. A failure here leaves
		// the renamed files on disk, so the switch is rolled back.
		m.mu.Lock()
		desired := m.previousDesiredLocked()
		m.mu.Unlock()
		if err := m.saveDesiredSnapshot(ctx, desired); err != nil {
			m.mu.Lock()
			for _, change := range changes {
				if r, ok := m.roles[change.role]; ok {
					r.cfg.Profiles = change.old
				}
			}
			m.declaredProfiles = slices.DeleteFunc(slices.Clone(m.declaredProfiles), func(p string) bool { return p == to })
			if !slices.Contains(m.declaredProfiles, from) {
				m.declaredProfiles = append(m.declaredProfiles, from)
			}
			m.activeProfile = previousActive
			m.rebuildProfileMapLocked()
			m.bumpLocked()
			m.mu.Unlock()
			return m.failProfileComposition(tx, undoActive, err)
		}
	}
	if undoActive {
		if err := config.MarkProfileCompositionCommitted(m.stateDir); err != nil {
			return fmt.Errorf("mark the profile composition committed: %w", err)
		}
	}
	return nil
}

// RemoveProfile deletes one profile. Removing the ACTIVE profile first switches
// to the operator's fallback through the ordinary atomic switch, so a crash
// never leaves the core active on a profile that no longer exists.
func (m *Manager) RemoveProfile(ctx context.Context, name, fallback string) error {
	name = strings.TrimSpace(name)
	fallback = strings.TrimSpace(fallback)
	if name == "default" {
		return fmt.Errorf("the default profile cannot be removed")
	}
	if m.configDir == "" {
		return fmt.Errorf("the core has no configuration directory")
	}
	m.mu.Lock()
	_, known := m.profileToRoles[name]
	active := m.activeProfile
	m.mu.Unlock()
	if !known {
		return fmt.Errorf("unknown profile %q", name)
	}

	// An active profile is switched BEFORE the delete transaction: the switch
	// is the crash-safe operation, and a crash between the two leaves the old
	// profile present but inactive — safe and retryable.
	if active == name {
		if fallback == "" {
			return fmt.Errorf("removing the active profile %q requires a fallback profile", name)
		}
		if fallback == name {
			return fmt.Errorf("the fallback profile must differ from the removed profile")
		}
		m.mu.Lock()
		_, fallbackKnown := m.profileToRoles[fallback]
		m.mu.Unlock()
		if !fallbackKnown {
			return fmt.Errorf("unknown fallback profile %q", fallback)
		}
		if err := m.SetActiveProfile(fallback); err != nil {
			return fmt.Errorf("switch to the fallback profile %q before the removal: %w", fallback, err)
		}
	}

	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectSwitchLocked("removing a profile"); err != nil {
		return err
	}

	m.mu.Lock()
	if _, ok := m.profileToRoles[name]; !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown profile %q", name)
	}
	changes := make([]membershipChange, 0, len(m.roles))
	for roleName, r := range m.roles {
		if r.cfg == nil || !slices.Contains(r.cfg.Profiles, name) {
			continue
		}
		next := make([]string, 0, len(r.cfg.Profiles))
		for _, profile := range r.cfg.Profiles {
			if profile != name {
				next = append(next, profile)
			}
		}
		if len(next) == 0 {
			// A role never belongs to no profile: it returns to the implicit
			// default, which keeps every membership validation satisfied.
			next = []string{"default"}
		}
		changes = append(changes, membershipChange{role: roleName, profiles: next, old: slices.Clone(r.cfg.Profiles)})
	}
	slices.SortFunc(changes, func(a, b membershipChange) int { return strings.Compare(a.role, b.role) })
	declared := slices.DeleteFunc(slices.Clone(m.declaredProfiles), func(p string) bool { return p == name })
	defaults := make(map[string]string, len(m.profileDefaults))
	for profile, mode := range m.profileDefaults {
		if profile == name {
			continue
		}
		defaults[profile] = mode
	}
	m.mu.Unlock()

	plan := config.ProfileCompositionPlan{DeclaredProfiles: &declared, ProfileDefaults: &defaults}
	if len(changes) > 0 {
		memberships := make([]config.ProfileMembership, 0, len(changes))
		for _, change := range changes {
			memberships = append(memberships, config.ProfileMembership{Role: change.role, Profiles: change.profiles})
		}
		plan.Memberships = memberships
	}
	tx, undoActive, err := m.prepareProfileCompositionPlan(plan)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return m.failProfileComposition(tx, undoActive, err)
	}

	m.mu.Lock()
	previousDeclared := slices.Clone(m.declaredProfiles)
	previousDefaults := m.profileDefaults
	for _, change := range changes {
		if r, ok := m.roles[change.role]; ok {
			r.cfg.Profiles = change.profiles
		}
	}
	m.declaredProfiles = declared
	m.profileDefaults = defaults
	m.rebuildProfileMapLocked()
	m.bumpLocked()
	m.mu.Unlock()

	// The profile being removed is inactive, so the running composition does
	// not change; the durable intent only loses a non-member profile name.
	m.mu.Lock()
	desired := m.previousDesiredLocked()
	m.mu.Unlock()
	if err := m.saveDesiredSnapshot(ctx, desired); err != nil {
		m.mu.Lock()
		for _, change := range changes {
			if r, ok := m.roles[change.role]; ok {
				r.cfg.Profiles = change.old
			}
		}
		m.declaredProfiles = previousDeclared
		m.profileDefaults = previousDefaults
		m.rebuildProfileMapLocked()
		m.bumpLocked()
		m.mu.Unlock()
		return m.failProfileComposition(tx, undoActive, err)
	}
	if undoActive {
		if err := config.MarkProfileCompositionCommitted(m.stateDir); err != nil {
			return fmt.Errorf("mark the profile composition committed: %w", err)
		}
	}
	return nil
}

// DisconnectDefaultRole turns the effective default route back to direct and
// then performs the ordinary disconnect (09G-W4.7). The bare DisconnectRole
// keeps its fail-closed rejection of the current owner; this method is the
// VALID high-level action the UI advertises instead of an impossible one.
func (m *Manager) DisconnectDefaultRole(ctx context.Context, role string) error {
	m.mu.Lock()
	owner, hasOwner := m.bypassOwnerLocked()
	active := m.activeProfile
	m.mu.Unlock()
	if !hasOwner || owner != role {
		return fmt.Errorf("role %q is not the current global default route", role)
	}
	// Step 1 commits the protected handover to direct. A crash here leaves the
	// role connected with a direct default — safe, and the retry finishes the
	// disconnect.
	if err := m.SetProfileDefault(ctx, active, config.BypassDirect); err != nil {
		return fmt.Errorf("move the global default route to %q: %w", config.BypassDirect, err)
	}
	return m.DisconnectRole(role)
}
