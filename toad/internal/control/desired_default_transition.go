package control

import (
	"context"
	"fmt"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// runSameProfileDesiredTransitionLocked runs a same-profile desired/default
// transaction. The caller holds policyMu; it returns with policyMu held.
func (m *Manager) runSameProfileDesiredTransitionLocked(
	ctx context.Context,
	intent string,
	targetDefault string,
	target PersistedDesiredState,
) (string, error) {
	m.mu.Lock()
	profile := m.activeProfile
	if profile == "" {
		profile = "default"
	}
	var previousOverride *PersistedDesiredState
	if intent == ProfileSwitchIntentDisconnectAll && m.pendingStopRequest != nil && m.pendingStopPrevious != nil {
		previous := clonePersistedDesiredState(*m.pendingStopPrevious)
		previousOverride = &previous
		profile = previous.ActiveProfile
	}
	fromDefault := m.effectiveBypassModeLocked()
	if fromDefault == "" {
		fromDefault = config.BypassDirect
	}
	configuredDefault, hasConfiguredDefault := m.profileDefaults[profile]
	if configuredDefault == "" {
		configuredDefault = m.configuredBypassOwner
	}
	if configuredDefault == "" {
		configuredDefault = fromDefault
	}
	if configuredDefault == "" {
		configuredDefault = config.BypassDirect
	}
	if targetDefault == "" {
		targetDefault = config.BypassDirect
	}
	target = clonePersistedDesiredState(target)
	target.ActiveProfile = profile
	if targetDefault != config.BypassDirect {
		if !target.Roles[targetDefault] {
			m.mu.Unlock()
			return "", fmt.Errorf("target default owner %q is not desired in the transition", targetDefault)
		}
		if _, ok := m.roles[targetDefault]; !ok ||
			(profile != "default" && !profileContainsRole(m.profileToRoles[profile], targetDefault)) {
			m.mu.Unlock()
			return "", fmt.Errorf("target default owner %q does not belong to active profile %q", targetDefault, profile)
		}
	}
	m.mu.Unlock()
	if !hasConfiguredDefault && configuredDefault != config.BypassDirect {
		if err := m.profileSwitchOwnsTarget(ctx, profile, configuredDefault); err != nil {
			return "", fmt.Errorf("persist the configured default owner for profile %q: %w", profile, err)
		}
	}

	options := applyProfileSwitchOptions{
		fromProfile:       profile,
		toProfile:         profile,
		fromDefault:       fromDefault,
		toDefault:         targetDefault,
		configuredDefault: configuredDefault,
		intent:            intent,
		previous:          previousOverride,
		target:            &target,
	}
	plan, err := m.planProfileSwitch(ctx, options)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	if m.transitionMatchesLocked(plan.transitionID) {
		m.compositionTransition.Kind = intent
	}
	m.mu.Unlock()

	m.policyMu.Unlock()
	err = m.runProfileSwitch(ctx, options, plan)
	m.policyMu.Lock()
	return plan.transitionID, err
}
