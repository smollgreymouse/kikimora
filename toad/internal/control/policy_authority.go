package control

import (
	"fmt"
	"sort"
)

type policyAuthorityProofDomain string

const (
	policyAuthorityProfileComposition policyAuthorityProofDomain = "profile-composition"
	policyAuthoritySourcePolicy       policyAuthorityProofDomain = "source-policy"
	policyAuthorityProfileDefaults    policyAuthorityProofDomain = "profile-defaults"
	policyAuthorityRoleConfiguration  policyAuthorityProofDomain = "role-configuration"
	policyAuthorityProfileSwitch      policyAuthorityProofDomain = "profile-switch"
	policyAuthorityRoleRemoval        policyAuthorityProofDomain = "role-removal"
	policyAuthorityManagedLifecycle   policyAuthorityProofDomain = "managed-role-lifecycle"
	policyAuthorityLiveRoleCreate     policyAuthorityProofDomain = "live-role-create"
)

type policyAuthorityBlockerKey struct {
	Domain policyAuthorityProofDomain
	Owner  string
}

type policyAuthorityBlocker struct {
	Reason   string
	Sequence uint64
}

// quarantinePolicyAuthorityLocked adds one independently-owned proof blocker.
// Callers hold m.mu. Repeating the same key preserves its first diagnostic;
// different proof domains and owners remain independently clearable.
func (m *Manager) quarantinePolicyAuthorityLocked(domain policyAuthorityProofDomain, owner, reason string) {
	if m.policyAuthorityBlockers == nil {
		m.policyAuthorityBlockers = make(map[policyAuthorityBlockerKey]policyAuthorityBlocker)
	}
	key := policyAuthorityBlockerKey{Domain: domain, Owner: owner}
	if _, exists := m.policyAuthorityBlockers[key]; exists {
		return
	}
	m.policyAuthorityBlockerSequence++
	m.policyAuthorityBlockers[key] = policyAuthorityBlocker{Reason: reason, Sequence: m.policyAuthorityBlockerSequence}
	m.refreshPolicyAuthorityErrorLocked()
	m.bumpLocked()
}

// clearPolicyAuthorityBlockerLocked clears exactly one proof owner.
// Callers hold m.mu.
func (m *Manager) clearPolicyAuthorityBlockerLocked(domain policyAuthorityProofDomain, owner string) {
	key := policyAuthorityBlockerKey{Domain: domain, Owner: owner}
	if _, exists := m.policyAuthorityBlockers[key]; !exists {
		return
	}
	delete(m.policyAuthorityBlockers, key)
	m.refreshPolicyAuthorityErrorLocked()
	m.bumpLocked()
}

// clearPolicyAuthorityDomainAfterProofLocked clears only blockers whose proof
// domain was fully re-established by the caller. Callers hold m.mu.
func (m *Manager) clearPolicyAuthorityDomainAfterProofLocked(domain policyAuthorityProofDomain) {
	changed := false
	for key := range m.policyAuthorityBlockers {
		if key.Domain == domain {
			delete(m.policyAuthorityBlockers, key)
			changed = true
		}
	}
	if changed {
		m.refreshPolicyAuthorityErrorLocked()
		m.bumpLocked()
	}
}

func (m *Manager) refreshPolicyAuthorityErrorLocked() {
	m.policyAuthorityError = ""
	if len(m.policyAuthorityBlockers) == 0 {
		return
	}
	keys := make([]policyAuthorityBlockerKey, 0, len(m.policyAuthorityBlockers))
	for key := range m.policyAuthorityBlockers {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		left, right := m.policyAuthorityBlockers[keys[i]], m.policyAuthorityBlockers[keys[j]]
		return left.Sequence < right.Sequence
	})
	m.policyAuthorityError = m.policyAuthorityBlockers[keys[0]].Reason
}

// rejectPolicyMutationLocked is the server-side policy admission gate. Callers
// hold policyMu so the check and their durable policy transaction share one
// serialization boundary. transitionID is non-empty only for the phase-C
// continuation of the profile switch that owns that exact transition.
func (m *Manager) rejectPolicyMutationLocked(action, transitionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	reason := m.policyMutationBlockerLocked(transitionID)
	if reason == "" {
		return nil
	}
	return fmt.Errorf("cannot %s while policy authority is blocked: %s", action, reason)
}

// policyMutationBlockerLocked returns the first deterministic reason an
// ordinary mutation may not enter. Callers hold m.mu.
func (m *Manager) policyMutationBlockerLocked(transitionID string) string {
	ownsActiveTransition := transitionID != "" && m.compositionTransition.Active &&
		m.compositionTransition.ID == transitionID
	stopOwnsTransition := transitionID != "" && m.disconnectAllPending &&
		m.compositionTransition.Active && m.compositionTransition.ID == transitionID &&
		m.compositionTransition.Kind == ProfileSwitchIntentDisconnectAll
	if m.disconnectAllPending &&
		!stopOwnsTransition {
		return "DisconnectAll teardown is pending"
	}
	// An exact all-off continuation remains available through unrelated policy
	// blockers. The route writer still requires its own live ownership proofs.
	if stopOwnsTransition {
		return ""
	}
	if len(m.policyAuthorityBlockers) > 0 {
		if reason := m.routeAuthorityErrorLocked(); reason != "" {
			return reason
		}
		return "one or more policy-authority proofs are unestablished"
	}
	if len(m.bypassHandoverBlockers) > 0 {
		if reason := m.routeAuthorityErrorLocked(); reason != "" {
			return reason
		}
		return "default-route handover recovery is pending"
	}
	if len(m.bypassRecoveryOwners) > 0 || m.startupBypassDrainOwner != "" {
		return "startup default-route handover recovery is pending"
	}
	if m.bypassTransition.Active {
		return "default-route handover transition is active"
	}
	if m.compositionTransition.Active &&
		(transitionID == "" || m.compositionTransition.ID != transitionID) {
		return "a different profile-composition transition is active"
	}
	if m.profileCompositionNeedsRestart {
		return "profile composition requires recovery"
	}
	// The exact profile-switch continuation has already durably prepared its
	// target desired state, so the pre-switch desired/default snapshot is stale
	// until Phase D. Other mutations still require the published proof, and
	// this continuation remains subject to every independent authority gate.
	if !ownsActiveTransition && m.desiredDefaultPolicyRequired &&
		(!m.desiredDefaultPolicyProven ||
			m.desiredDefaultPolicyProofState != m.desiredDefaultPolicyProofStateLocked()) {
		return "desired/default routing policy has not been proven"
	}
	if m.managedSocket != "" && len(m.managedSelectedRoles) > 0 &&
		(m.selectedRoutes == nil || !m.selectedRoutes.authorityReady.Load()) {
		if reason := m.routeAuthorityErrorLocked(); reason != "" {
			return reason
		}
		return "managed selected-route authority is not ready"
	}
	return ""
}
