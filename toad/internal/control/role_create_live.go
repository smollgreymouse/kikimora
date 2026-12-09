package control

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
)

// 09G-W3.6: one live add transaction. Both public entry points build the
// full configuration through the canonical builders (09G-W3.4) and then run
// the same addRoleConfigLive transaction, so a successful create is live
// immediately — no core restart — and a new role is always desired=false.
//
// Lock/order rule: policyMu spans the whole transaction; m.mu is taken only
// in short sections; the Controller's and SelectedRouteManager's internal
// locks are taken under policyMu. policyMu is never held while waiting for
// a Toad process (none is started here: a created role stays stopped).

// ImportTunnel runs the canonical import as one live policy transaction.
func (m *Manager) ImportTunnel(ctx context.Context, req ImportTunnelRequest) (string, error) {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectPolicyMutationLocked("import a tunnel", ""); err != nil {
		return "", err
	}
	if err := m.preflightRoleCreateName(req.Name); err != nil {
		return "", err
	}
	cfg, err := m.buildImportedConfig(req)
	if err != nil {
		return "", err
	}
	return m.addRoleConfigLive(ctx, cfg, nil)
}

// CreateOpenConnectTunnel runs the structured OpenConnect create as one
// live policy transaction. The secret cleanup is owned by the transaction:
// a rolled-back create never leaves the secret behind.
func (m *Manager) CreateOpenConnectTunnel(ctx context.Context, req OpenConnectTunnelRequest) (string, error) {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectPolicyMutationLocked("create an OpenConnect tunnel", ""); err != nil {
		return "", err
	}
	if err := m.preflightRoleCreateName(req.Name); err != nil {
		return "", err
	}
	cfg, cleanup, err := m.buildOpenConnectConfig(req)
	if err != nil {
		return "", err
	}
	return m.addRoleConfigLive(ctx, cfg, cleanup)
}

// CreateTunnelLive runs the compatibility CreateTunnel wire method through
// the same live add transaction (09G-W3.8): compatibility callers cannot
// retain the restart-only semantics of the disk-only path.
func (m *Manager) CreateTunnelLive(ctx context.Context, spec *config.TunnelSpec) (string, error) {
	if spec == nil {
		return "", fmt.Errorf("tunnel spec is required")
	}
	if m.configDir == "" {
		return "", fmt.Errorf("the core has no configuration directory")
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if err := m.rejectPolicyMutationLocked("create a tunnel", ""); err != nil {
		return "", err
	}
	if err := m.preflightRoleCreateName(spec.Name); err != nil {
		return "", err
	}
	cfg, err := spec.ToLiveConfig(m.configDir)
	if err != nil {
		return "", err
	}
	return m.addRoleConfigLive(ctx, cfg, nil)
}

func (m *Manager) preflightRoleCreateName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || !config.ValidateInstanceName(name) {
		return nil // the canonical builder returns the field-specific validation error
	}
	if err := m.rejectManagedRoleLifecycleConflict(name); err != nil {
		return err
	}
	m.mu.Lock()
	_, loaded := m.roles[name]
	configDir := m.configDir
	m.mu.Unlock()
	if loaded {
		return fmt.Errorf("role %q is already loaded", name)
	}
	if configDir == "" {
		return nil // addRoleConfigLive reports the missing directory
	}
	destination := filepath.Join(configDir, name+".toml")
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("tunnel %q already exists", name)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect %s: %w", destination, err)
	}
	return nil
}

// addRoleConfigLive is the single create transaction: preflight, durable
// TOML publication (the create linearization point), live registration in
// the Manager, the Controller and the selected-route manager, the
// desired-state commit, the managed marker extension, the generated Leshy
// policy regeneration and reload, and a proven rollback closure.
func (m *Manager) addRoleConfigLive(ctx context.Context, cfg *config.Config, cleanupSecret func() error) (string, error) {
	name := cfg.Name
	// ---- preflight: policyMu held, m.mu only briefly ----
	if m.configDir == "" {
		return "", fmt.Errorf("the core has no configuration directory")
	}
	m.mu.Lock()
	_, loaded := m.roles[name]
	committed := m.startupCommitted
	existing := make([]*config.Config, 0, len(m.roles))
	for _, r := range m.roles {
		existing = append(existing, r.cfg)
	}
	m.mu.Unlock()
	if loaded {
		return "", fmt.Errorf("role %q is already loaded", name)
	}
	if policy := cfg.EffectiveEndpointPolicy(); policy.Zone != "" && policy.Priority == 0 {
		priority, err := m.allocateEndpointRulePriority(ctx)
		if err != nil {
			return "", fmt.Errorf("allocate endpoint rule priority for %q: %w", name, err)
		}
		cfg.EndpointPolicy.RulePriority = priority
	}
	destination := filepath.Join(m.configDir, name+".toml")
	if _, err := os.Stat(destination); err == nil {
		return "", fmt.Errorf("tunnel %q already exists", name)
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("inspect %s: %w", destination, err)
	}
	// The composition isolates roles by rule priority and Leshy zone: the
	// NEW configuration must not add a conflict. Legacy sets that already
	// violate the strict shape stay boot-warned (control.go), but a new UI
	// configuration never makes one worse.
	if cfgPolicy := cfg.EffectiveEndpointPolicy(); cfgPolicy.Zone != "" || cfgPolicy.Priority != 0 {
		if cfgPolicy.Priority != 0 && cfgPolicy.Zone == "" {
			return "", fmt.Errorf("endpoint policy for %q claims rule priority %d without a Leshy zone", name, cfgPolicy.Priority)
		}
		for _, other := range existing {
			otherPolicy := other.EffectiveEndpointPolicy()
			if cfgPolicy.Zone != "" && otherPolicy.Zone == cfgPolicy.Zone {
				return "", fmt.Errorf("leshy zone %q is used by %q and %q", cfgPolicy.Zone, other.Name, name)
			}
			if cfgPolicy.Priority != 0 && otherPolicy.Priority == cfgPolicy.Priority {
				return "", fmt.Errorf("endpoint rule priority %d is used by %q and %q", cfgPolicy.Priority, other.Name, name)
			}
		}
	}
	zone := cfg.EffectiveEndpointPolicy().Zone
	if committed.Managed && committed.Marker != nil && zone == "" {
		return "", fmt.Errorf("a managed core requires a nonempty Leshy zone for %q", name)
	}
	if committed.Managed && committed.Marker != nil {
		return m.stageManagedRoleAddLocked(cfg, cleanupSecret)
	}

	// ---- 1. durable publication: the create linearization point ----
	if _, err := config.WriteTunnelConfig(m.configDir, cfg); err != nil {
		return "", err
	}

	// Everything after this point must roll back on failure.
	registered := false
	controllerAdded := false
	markerExtended := false
	rollback := func(primary error) error {
		// 1. the managed flag first: the role loses selected-route
		// admission before anything else tears down.
		m.mu.Lock()
		m.managedSelectedRoles[name] = false
		m.mu.Unlock()
		// 2. unregister the selected-route role while it is still known.
		var rollbackErr error
		if registered {
			if err := m.selectedRoutes.UnregisterRole(name, zone); err != nil {
				rollbackErr = fmt.Errorf("unregister the selected-route role: %w", err)
			}
		}
		// 3. remove the Controller role.
		if controllerAdded {
			if err := m.product.RemoveRole(name); err != nil && rollbackErr == nil {
				rollbackErr = fmt.Errorf("remove the controller role: %w", err)
			}
		}
		// 4. remove the Manager role and capture the restored desired view.
		// The role never started, so no per-role backoff/recovery/start
		// state exists to clean.
		m.mu.Lock()
		delete(m.roles, name)
		m.rebuildProfileMapLocked()
		restored := m.desiredStateLocked()
		m.mu.Unlock()
		// 5. persist the restored desired snapshot without m.mu held.
		if err := m.saveDesiredSnapshot(ctx, restored); err != nil && rollbackErr == nil {
			rollbackErr = fmt.Errorf("persist the restored desired state: %w", err)
		}
		// 6. durably remove the published TOML: the rollback undoes the
		// create linearization point only after the live side is clean.
		if err := config.RemoveTunnel(m.configDir, name); err != nil && rollbackErr == nil {
			rollbackErr = fmt.Errorf("remove the published configuration: %w", err)
		}
		// 7. remove the newly-created secret.
		if cleanupSecret != nil {
			if err := cleanupSecret(); err != nil && rollbackErr == nil {
				rollbackErr = fmt.Errorf("remove the created secret: %w", err)
			}
		}
		// 8. regenerate and reload the old policy if this transaction
		// already changed it.
		if markerExtended || registered {
			if err := m.regenerateLeshyConfigPolicyLocked(); err != nil && rollbackErr == nil {
				rollbackErr = fmt.Errorf("regenerate the previous Leshy policy: %w", err)
			} else if err == nil {
				if err := m.reloadLeshy(ctx); err != nil && rollbackErr == nil {
					rollbackErr = fmt.Errorf("reload the previous Leshy policy: %w", err)
				}
			}
		}
		if rollbackErr != nil {
			// The rollback cannot be proven: quarantine policy authority.
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityLiveRoleCreate, name, fmt.Sprintf("live role create rollback is unproved: %v (original failure: %v)", rollbackErr, primary))
			m.mu.Unlock()
		}
		return primary
	}

	// ---- 2. register the Manager role: enabled=false, never auto-connects ----
	m.mu.Lock()
	if _, exists := m.roles[name]; exists {
		m.mu.Unlock()
		return "", rollback(fmt.Errorf("role %q was loaded concurrently", name))
	}
	m.roles[name] = &role{configPath: destination, cfg: cfg}
	m.rebuildProfileMapLocked()
	desired := m.desiredStateLocked()
	m.mu.Unlock()

	// ---- 3. the Controller gains the role ----
	if err := m.product.AddRole(core.RoleSpec{
		ID:        name,
		Protocol:  string(cfg.Protocol),
		Interface: cfg.Interface,
		LeshyZone: zone,
	}); err != nil {
		return "", rollback(fmt.Errorf("register the controller role: %w", err))
	}
	controllerAdded = true

	// ---- 4. the selected-route manager gains the role/zone ----
	if err := m.selectedRoutes.RegisterRole(name, zone); err != nil {
		return "", rollback(fmt.Errorf("register the selected-route role: %w", err))
	}
	registered = true

	// ---- 5. the desired snapshot: explicitly false for the new name ----
	if err := m.saveDesiredSnapshot(ctx, desired); err != nil {
		return "", rollback(fmt.Errorf("persist the desired state: %w", err))
	}

	// ---- 6. managed marker extension + selected-route authorization ----
	if committed.Managed && committed.Marker != nil {
		m.mu.Lock()
		committedState := m.startupCommitted
		m.mu.Unlock()
		extended, err := m.extendManagedMarkerForCurrentRolesPolicyLocked(committedState)
		if err != nil {
			return "", rollback(fmt.Errorf("extend the managed marker: %w", err))
		}
		m.mu.Lock()
		m.startupCommitted = extended
		m.managedSelectedRoles[name] = true
		m.mu.Unlock()
		markerExtended = true
	}

	// ---- 7. the generated Leshy policy + reload ----
	if err := m.regenerateLeshyConfigPolicyLocked(); err != nil {
		return "", rollback(fmt.Errorf("regenerate the Leshy policy: %w", err))
	}
	if err := m.reloadLeshy(ctx); err != nil {
		return "", rollback(fmt.Errorf("reload the Leshy policy: %w", err))
	}
	// Adding a role changes the desired-state proof input set even though the
	// new role is deliberately disabled. Re-establish the proof before this
	// transaction returns, or every later policy mutation remains fail-closed.
	if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
		return "", rollback(fmt.Errorf("prove the live role create desired/default policy: %w", err))
	}

	// ---- 8. the role is live: visible and stopped ----
	m.mu.Lock()
	m.bumpLocked()
	m.mu.Unlock()
	return name, nil
}
