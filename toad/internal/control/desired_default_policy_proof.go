package control

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// desiredDefaultPolicyProofState is the runtime-only input set covered by a
// successful desired/default consistency proof. The selected-route kernel
// proof remains an independent readiness requirement.
type desiredDefaultPolicyProofState struct {
	ActiveProfile     string
	AllOff            bool
	ConfiguredDefault string
	EffectiveOwner    string
	OwnerDesired      bool
	OwnerInProfile    bool
	DormantOwner      string
	DesiredFlags      string
}

func (m *Manager) desiredDefaultPolicyProofStateLocked() desiredDefaultPolicyProofState {
	profile := m.activeProfile
	if profile == "" {
		profile = "default"
	}
	allOff := true
	for _, r := range m.roles {
		if r != nil && r.enabled {
			allOff = false
			break
		}
	}
	configured := m.profileDefaults[profile]
	if configured == "" {
		configured = config.BypassDirect
	}
	state := desiredDefaultPolicyProofState{
		ActiveProfile:     profile,
		AllOff:            allOff,
		ConfiguredDefault: configured,
		EffectiveOwner:    m.effectiveBypassModeLocked(),
	}
	var flags strings.Builder
	for _, name := range m.namesLocked() {
		flags.WriteString(name)
		flags.WriteByte('=')
		if r := m.roles[name]; r != nil && r.enabled {
			flags.WriteByte('1')
		} else {
			flags.WriteByte('0')
		}
		flags.WriteByte(';')
	}
	state.DesiredFlags = flags.String()
	if configured != config.BypassDirect {
		if owner, ok := m.roles[configured]; ok && owner != nil && owner.cfg != nil {
			state.OwnerDesired = owner.enabled
			state.OwnerInProfile = profile == "default" || slices.Contains(owner.cfg.Profiles, profile)
		}
	}
	if allOff && configured != config.BypassDirect {
		state.DormantOwner = m.configuredBypassOwner
	}
	return state
}

func (m *Manager) invalidateDesiredDefaultPolicyProofLocked() {
	if m.desiredDefaultPolicyProven {
		m.desiredDefaultPolicyProven = false
		m.desiredDefaultPolicyProofState = desiredDefaultPolicyProofState{}
		m.bumpLocked()
	}
}

// publishDesiredDefaultPolicyProofLocked validates the committed desired,
// profile-default and effective-owner inputs while policyMu serializes their
// writers. It publishes only if the same in-memory input set still exists
// after the durable read-back.
func (m *Manager) publishDesiredDefaultPolicyProofLocked(ctx context.Context) error {
	return m.proveDesiredDefaultPolicyLocked(ctx, "", true)
}

// validateDesiredDefaultPolicyDuringStartupConnectRoleLocked establishes the
// durable desired/default proof while the exact startup direct-owner
// ConnectRole or ConnectAll fence is still active. The caller publishes this
// proof only after it durably removes that journal and clears the matching
// fence.
func (m *Manager) validateDesiredDefaultPolicyDuringStartupConnectRoleLocked(ctx context.Context, journalID string) error {
	if journalID == "" {
		return fmt.Errorf("the startup ConnectRole proof has no journal identity")
	}
	return m.proveDesiredDefaultPolicyLocked(ctx, journalID, false)
}

func (m *Manager) proveDesiredDefaultPolicyLocked(ctx context.Context, allowedCompositionID string, publish bool) error {
	m.mu.Lock()
	m.desiredDefaultPolicyRequired = true
	state := m.desiredDefaultPolicyProofStateLocked()
	dir := m.configDir
	bypassPath := m.bypassPath()
	store := m.desiredStore
	desired := m.desiredStateLocked()
	defaults := make(map[string]string, len(m.profileDefaults))
	for profile, mode := range m.profileDefaults {
		defaults[profile] = mode
	}
	knownProfile := false
	if _, ok := m.profileToRoles[state.ActiveProfile]; ok || state.ActiveProfile == "default" {
		knownProfile = true
	}
	composition := m.compositionTransition
	compositionNeedsRestart := m.profileCompositionNeedsRestart
	transitioning := composition.Active || compositionNeedsRestart
	m.mu.Unlock()

	allowedStartupIntent := composition.Intent == ProfileSwitchIntentConnectRole ||
		composition.Intent == ProfileSwitchIntentConnectAll ||
		composition.Intent == ProfileSwitchIntentSetProfileDefault
	if (transitioning && allowedCompositionID == "") || compositionNeedsRestart ||
		(allowedCompositionID != "" && (!composition.Active || composition.ID != allowedCompositionID ||
			!allowedStartupIntent || composition.Kind != composition.Intent)) {
		return fmt.Errorf("desired/default policy proof is blocked by a profile composition transition")
	}
	if !knownProfile {
		return fmt.Errorf("desired/default policy proof references unknown active profile %q", state.ActiveProfile)
	}
	if state.ConfiguredDefault != config.BypassDirect {
		if !state.OwnerInProfile {
			return fmt.Errorf("configured default owner %q does not belong to active profile %q", state.ConfiguredDefault, state.ActiveProfile)
		}
		if !state.AllOff && !state.OwnerDesired {
			return fmt.Errorf("configured default owner %q is not desired", state.ConfiguredDefault)
		}
	}
	expectedEffective := state.ConfiguredDefault
	if state.AllOff {
		expectedEffective = config.BypassDirect
	}
	if state.EffectiveOwner != expectedEffective {
		return fmt.Errorf("effective default owner %q does not match desired/profile policy %q", state.EffectiveOwner, expectedEffective)
	}
	if state.AllOff && state.ConfiguredDefault != config.BypassDirect &&
		state.DormantOwner != state.ConfiguredDefault {
		return fmt.Errorf("dormant default owner %q does not match the saved profile preference %q", state.DormantOwner, state.ConfiguredDefault)
	}

	if dir != "" {
		persistedDefaults, err := config.ReadProfileDefaults(dir)
		if err != nil {
			return fmt.Errorf("read durable profile defaults for proof: %w", err)
		}
		if !sameStringMap(defaults, persistedDefaults.Profiles) {
			return fmt.Errorf("durable profile defaults differ from the committed manager state")
		}
	}
	durableBypass, err := config.ReadBypassModeStrict(bypassPath)
	if err != nil {
		return fmt.Errorf("read durable bypass owner for proof: %w", err)
	}
	if durableBypass != state.ConfiguredDefault {
		return fmt.Errorf("durable bypass owner %q differs from active profile preference %q", durableBypass, state.ConfiguredDefault)
	}
	if store != nil {
		persisted, loadErr := store.Load(ctx)
		if IsDesiredStateMissing(loadErr) {
			persisted = PersistedDesiredState{ActiveProfile: "default"}
			loadErr = nil
		}
		if loadErr != nil {
			return fmt.Errorf("read durable desired state for proof: %w", loadErr)
		}
		persistedProfile := persisted.ActiveProfile
		if persistedProfile == "" {
			persistedProfile = "default"
		}
		m.mu.Lock()
		_, profileExists := m.profileToRoles[persistedProfile]
		m.mu.Unlock()
		if !profileExists && persistedProfile != "default" {
			persistedProfile = "default"
		}
		if persistedProfile != state.ActiveProfile {
			return fmt.Errorf("durable desired profile %q differs from restored profile %q", persistedProfile, state.ActiveProfile)
		}
		for role, enabled := range desired.Roles {
			if persisted.Roles[role] != enabled {
				return fmt.Errorf("durable desired flag for role %q differs from the committed manager state", role)
			}
		}
		for role, enabled := range persisted.Roles {
			if _, loaded := desired.Roles[role]; !loaded && enabled {
				return fmt.Errorf("durable desired state enables unloaded role %q", role)
			}
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if current := m.desiredDefaultPolicyProofStateLocked(); current != state {
		return fmt.Errorf("desired/default policy changed while its consistency proof was being established")
	}
	if allowedCompositionID == "" {
		if m.compositionTransition.Active || m.profileCompositionNeedsRestart {
			return fmt.Errorf("desired/default policy entered a profile composition transition during proof")
		}
	} else if m.profileCompositionNeedsRestart || !compositionPermitIdentitiesEqual(
		compositionPermitIdentity(m.compositionTransition), compositionPermitIdentity(composition),
	) {
		return fmt.Errorf("desired/default policy entered a profile composition transition during proof")
	}
	if !publish {
		return nil
	}
	if !m.desiredDefaultPolicyProven || m.desiredDefaultPolicyProofState != state {
		m.desiredDefaultPolicyProven = true
		m.desiredDefaultPolicyProofState = state
		m.bumpLocked()
	}
	return nil
}

func sameStringMap(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}
