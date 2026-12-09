package control

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W3.7: the live remove transaction. A successful remove is live
// immediately — no core restart. The order is fixed:
//
//	preconditions (stopped, desired=false, not the bypass owner, nothing
//	    in flight) → removalPending fence → selected-route admission
//	    Freeze → drain (the Freeze waits for zero in-flight) → flush the
//	    exact role/zone → UnregisterRole while still frozen → only then
//	    config.RemoveTunnel, the DELETE LINEARIZATION POINT → Controller
//	    and Manager cleanup → Leshy regeneration/reload → ancillary
//	    cleanup that must never resurrect the role.
//
// Any failure before the TOML deletion rolls the live side back
// (RegisterRole + Unfreeze) and leaves the TOML and the Manager role
// untouched. After the TOML deletion, ancillary cleanup failure returns
// success with a warning: the role must never resurrect.

// RemoveTunnel deletes one role and returns the operator-facing message.
// Managed removals use the durable R8A lifecycle; local removals keep the
// live transaction below.
func (m *Manager) RemoveTunnelCtx(ctx context.Context, name string) (string, error) {
	m.mu.Lock()
	managed := m.stateDir != "" && m.startupCommitted.Managed && m.startupCommitted.Marker != nil
	m.mu.Unlock()
	if managed {
		return m.removeManagedTunnel(ctx, name)
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectPolicyMutationLocked("remove a tunnel", ""); err != nil {
		return "", err
	}

	// ---- preconditions: policyMu held, m.mu briefly ----
	if m.configDir == "" {
		return "", fmt.Errorf("the core has no configuration directory")
	}
	m.mu.Lock()
	r, loaded := m.roles[name]
	if !loaded {
		// After W3 a role absent from the running composition does not
		// exist: there is nothing to remove and no disk-only story.
		m.mu.Unlock()
		return "", fmt.Errorf("role %q is not loaded", name)
	}
	if r.enabled {
		m.mu.Unlock()
		return "", fmt.Errorf("role %q is connected; disconnect it before removal", name)
	}
	if runtime, _ := m.product.Role(name); runtime.Desired {
		m.mu.Unlock()
		return "", fmt.Errorf("role %q is desired=true; disable it before removal", name)
	}
	if owner, hasOwner := m.bypassOwnerLocked(); hasOwner && owner == name {
		m.mu.Unlock()
		return "", fmt.Errorf("role %q owns the global default route; set the default route to %q first", name, config.BypassDirect)
	}
	if r.validationInFlight || r.recoveryInFlight || r.startInFlight || r.startPending {
		m.mu.Unlock()
		return "", fmt.Errorf("role %q has an operation in flight; retry after it settles", name)
	}
	if r.process != nil {
		m.mu.Unlock()
		return "", fmt.Errorf("role %q still has a process; disconnect it before removal", name)
	}
	zone := ""
	if r.cfg != nil {
		zone = r.cfg.EffectiveEndpointPolicy().Zone
	}
	// The removal fence: the role must not be re-enabled, started or made
	// the default route while the transaction runs.
	r.removalPending = true
	managedSelected := m.managedSelectedRoles[name]
	m.mu.Unlock()

	clearFence := func() {
		m.mu.Lock()
		if rr, ok := m.roles[name]; ok {
			rr.removalPending = false
		}
		m.mu.Unlock()
	}

	// ---- the selected-route admission fence and drain ----
	// The role is stopped, but Leshy may still hold a concurrent
	// selected-route request in flight; a one-time zero observation is not
	// a fence, Freeze is.
	frozen := false
	if managedSelected {
		if _, _, err := m.selectedRoutes.Freeze(ctx, name); err != nil {
			clearFence()
			return "", fmt.Errorf("freeze the selected-route admission: %w", err)
		}
		frozen = true
		// Drain the exact role/zone through the internal flush: the role is
		// deliberately frozen and the Manager owns the exact identity, so
		// the public FlushZone resolver path must not be consulted.
		if zone != "" {
			if err := m.selectedRoutes.flushZoneForRole(ctx, name, zone, 0, false); err != nil {
				m.rollbackRemovePreDelete(name, zone, frozen)
				clearFence()
				return "", fmt.Errorf("drain the selected-route zone: %w", err)
			}
		}
		// Prove the cleanup: the registry snapshot for the role is empty and
		// the role state has zero in-flight work before the unregister.
		if snapshot := m.selectedRoutes.RegistrySnapshot(name); len(snapshot) != 0 {
			m.rollbackRemovePreDelete(name, zone, frozen)
			clearFence()
			return "", fmt.Errorf("the selected-route registry still carries %d rows for %q", len(snapshot), name)
		}
		if err := m.selectedRoutes.UnregisterRole(name, zone); err != nil {
			m.rollbackRemovePreDelete(name, zone, frozen)
			clearFence()
			return "", fmt.Errorf("unregister the selected-route role: %w", err)
		}
		// The role is unregistered while still frozen; it is never
		// unfrozen again — an unregistered role has no admission to
		// re-open.
		frozen = false
	}

	// ---- the delete linearization point ----
	if err := config.RemoveTunnel(m.configDir, name); err != nil {
		m.rollbackRemovePreDelete(name, zone, frozen)
		clearFence()
		return "", err
	}

	// ---- live cleanup after the commit: never resurrects the role ----
	if err := m.product.RemoveRole(name); err != nil {
		// desired=false was proven before the commit, so this must
		// succeed; a failure is an internal consistency failure. The role
		// stays absent from disk, policy authority is quarantined and the
		// cleanup continues — the TOML is never recreated.
		m.mu.Lock()
		m.quarantinePolicyAuthorityLocked(policyAuthorityRoleRemoval, name, fmt.Sprintf(
			"the controller refused the removal of the deleted role %q: %v", name, err))
		m.mu.Unlock()
	}

	m.mu.Lock()
	if rr, ok := m.roles[name]; ok {
		delete(m.roles, name)
		_ = rr
	}
	delete(m.backoffs, name)
	delete(m.recoveryBackoffs, name)
	delete(m.recoveryRetryPending, name)
	delete(m.recoveryCancels, name)
	delete(m.startBackoffs, name)
	delete(m.startRetryPending, name)
	delete(m.restartHandoffPending, name)
	delete(m.managedOwnership, name)
	delete(m.managedSelectedRoles, name)
	delete(m.networkManagerBlocked, name)
	m.rebuildProfileMapLocked()
	m.bumpLocked()
	m.mu.Unlock()

	// ---- the generated policy reflects the smaller composition ----
	var leshyErr error
	if err := m.regenerateLeshyConfigPolicyLocked(); err != nil {
		leshyErr = err
	} else if err := m.reloadLeshy(ctx); err != nil {
		leshyErr = err
	}

	// ---- ancillary cleanup: failure is a warning, never a resurrection ----
	var warnings []string
	if err := config.RemoveRoleSecret(m.secretsDirectory(), name, config.SecretPassword); err != nil {
		warnings = append(warnings, fmt.Sprintf("the password secret survived: %v", err))
	}
	if err := config.RemoveRoleSecret(m.secretsDirectory(), name, config.SecretToken); err != nil {
		warnings = append(warnings, fmt.Sprintf("the token secret survived: %v", err))
	}
	if err := os.Remove(filepath.Join(m.routingDirectory(), name)); err != nil && !os.IsNotExist(err) {
		warnings = append(warnings, fmt.Sprintf("the role routing list survived: %v", err))
	}
	if leshyErr != nil {
		warnings = append(warnings, fmt.Sprintf("the Leshy policy refresh failed: %v", leshyErr))
	}
	if len(warnings) > 0 {
		message := fmt.Sprintf("removed %s with cleanup warnings", name)
		for _, warning := range warnings {
			message += "; " + warning
		}
		return message, nil
	}
	return fmt.Sprintf("removed %s", name), nil
}

// rollbackRemovePreDelete restores the live side when any step before the
// TOML deletion fails: an already-unregistered role is re-registered, a
// frozen role is unfrozen, the removal fence clears. The TOML and the
// Manager/Controller role remain untouched.
func (m *Manager) rollbackRemovePreDelete(name, zone string, frozen bool) {
	if frozen {
		if err := m.selectedRoutes.RegisterRole(name, zone); err != nil {
			// The re-registration is the restore of the live index; if it
			// cannot be proven the policy authority is quarantined.
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityRoleRemoval, name, fmt.Sprintf(
				"the live role remove rollback is unproved: register %q: %v", name, err))
			m.mu.Unlock()
		}
		m.selectedRoutes.Unfreeze(name)
	}
}
