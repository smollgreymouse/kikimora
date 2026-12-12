package control

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

func (m *Manager) managedRoleRetirementStage(stage string) {
	m.mu.Lock()
	hook := m.managedRoleRetirementStageHook
	m.mu.Unlock()
	if hook != nil {
		hook(stage)
	}
}

// ResumeManagedRoleRetirements replays durable role removals after the selected
// route writer and RecoveryDriver have been wired, but before desired-state
// validation, route reconciliation or readiness.
func (m *Manager) ResumeManagedRoleRetirements(ctx context.Context) error {
	m.mu.Lock()
	stateDir := m.stateDir
	m.mu.Unlock()
	if stateDir == "" {
		return nil
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	for _, retirement := range record.Retirements {
		if _, err := m.retireManagedRoleForStartupReplay(ctx, retirement.Role); err != nil {
			return fmt.Errorf("resume retirement of role %q: %w", retirement.Role, err)
		}
	}
	// A staged add can coexist with a retirement for a different role. Commit
	// its marker registration only after every retirement has completed and
	// updated the loaded role set and committed marker.
	record, err = readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	if err := m.commitStagedManagedRoleAddsAfterLifecycleReplay(stateDir, record.Adds); err != nil {
		return err
	}
	return nil
}

func (m *Manager) removeManagedTunnel(ctx context.Context, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("role name is required")
	}
	removed, err := m.retireManagedRole(ctx, name)
	if err != nil {
		return "", err
	}
	if removed {
		return fmt.Sprintf("removed %s", name), nil
	}
	return fmt.Sprintf("removed %s; lifecycle cleanup is pending", name), nil
}

// retireManagedRole owns one tombstone from durable intent through metadata
// reconciliation. policyMu covers durable policy changes, but is released for
// process stop and route-driver I/O; the tombstone and removalPending fence
// remain authoritative during that interval.
func (m *Manager) retireManagedRole(ctx context.Context, name string) (bool, error) {
	return m.retireManagedRoleWithProofMode(ctx, name, false)
}

func (m *Manager) retireManagedRoleForStartupReplay(ctx context.Context, name string) (bool, error) {
	return m.retireManagedRoleWithProofMode(ctx, name, true)
}

func (m *Manager) retireManagedRoleWithProofMode(ctx context.Context, name string, deferStartupProof bool) (bool, error) {
	m.policyMu.Lock()
	stateDir, committed := m.managedRetirementAuthority()
	if stateDir == "" || !committed.Managed || committed.Marker == nil {
		m.policyMu.Unlock()
		return false, fmt.Errorf("managed role retirement requires a committed managed activation")
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		m.policyMu.Unlock()
		return false, err
	}
	retirement, exists := findManagedRoleRetirement(record, name)
	if !exists {
		if err := m.rejectPolicyMutationLocked("start managed tunnel removal", ""); err != nil {
			m.policyMu.Unlock()
			return false, err
		}
		retirement, err = m.newManagedRoleRetirementLocked(name, stateDir, committed)
		if err != nil {
			m.policyMu.Unlock()
			return false, err
		}
		if err = putManagedRoleRetirement(stateDir, retirement); err != nil {
			current, readErr := readManagedRoleLifecycle(stateDir)
			if readErr != nil {
				m.policyMu.Unlock()
				return false, m.failManagedRoleRetirement(name, retirement.OperationID, errors.Join(err, readErr))
			}
			written, found := findManagedRoleRetirement(current, name)
			if !found || written != retirement {
				m.policyMu.Unlock()
				return false, err
			}
			m.policyMu.Unlock()
			return false, m.failManagedRoleRetirement(name, retirement.OperationID, fmt.Errorf("retirement record write was not confirmed: %w", err))
		}
	}
	m.managedRoleRetirementStage("tombstone_committed")
	if retirement.ActivationID != committed.Marker.ActivationID || retirement.Generation != committed.Marker.ModeGeneration {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID, fmt.Errorf("role retirement belongs to a different managed activation"))
	}
	if err := m.rejectRoleDefaultReferencesLocked(name); err != nil {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID, err)
	}

	if retirement.Phase == managedRoleRetiring {
		if err := m.validateRetiringRoleLoaded(retirement); err != nil {
			m.policyMu.Unlock()
			return false, m.failManagedRoleRetirement(name, retirement.OperationID, err)
		}
		if err := m.closeManagedRoleForRetirement(ctx, name); err != nil {
			m.policyMu.Unlock()
			return false, m.failManagedRoleRetirement(name, retirement.OperationID, err)
		}
		if err := m.updateDesiredRoleForRetirement(ctx, name, false); err != nil {
			m.policyMu.Unlock()
			return false, m.failManagedRoleRetirement(name, retirement.OperationID, fmt.Errorf("persist desired=false before retirement: %w", err))
		}
		m.managedRoleRetirementStage("desired_false_committed")
		m.policyMu.Unlock()

		stopCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		teardownErr := m.stopAndReleaseRole(stopCtx, name)
		cancel()
		m.managedRoleRetirementStage("teardown_returned")

		m.policyMu.Lock()
		if teardownErr != nil {
			m.policyMu.Unlock()
			return false, m.failManagedRoleRetirement(name, retirement.OperationID, fmt.Errorf("stop and release role resources: %w", teardownErr))
		}
		if err := m.proveManagedRoleResourcesClean(name); err != nil {
			m.policyMu.Unlock()
			return false, m.failManagedRoleRetirement(name, retirement.OperationID, err)
		}
		if err := setManagedRoleRetirementPhase(stateDir, name, retirement.OperationID, managedRoleResourcesClean); err != nil {
			current, readErr := readManagedRoleLifecycle(stateDir)
			currentRetirement, found := findManagedRoleRetirement(current, name)
			if readErr != nil || !found || currentRetirement.OperationID != retirement.OperationID || currentRetirement.Phase != managedRoleResourcesClean {
				m.policyMu.Unlock()
				return false, m.failManagedRoleRetirement(name, retirement.OperationID, errors.Join(fmt.Errorf("persist resources_clean phase: %w", err), readErr))
			}
			// The phase is visible but its durable commit was not confirmed. Keep
			// the source TOML and retry from the exact tombstone on next startup.
			m.policyMu.Unlock()
			return false, m.failManagedRoleRetirement(name, retirement.OperationID, fmt.Errorf("resources_clean phase write was not confirmed: %w", err))
		}
		retirement.Phase = managedRoleResourcesClean
		m.managedRoleRetirementStage("resources_clean_committed")
	}

	if retirement.Phase != managedRoleResourcesClean {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID, fmt.Errorf("unsupported retirement phase %q", retirement.Phase))
	}
	if err := m.finishManagedRoleRetirementLockedMode(ctx, stateDir, retirement, deferStartupProof); err != nil {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID, err)
	}
	if deferStartupProof {
		m.mu.Lock()
		m.quarantinePolicyAuthorityLocked(
			policyAuthorityManagedLifecycle,
			retirement.OperationID,
			fmt.Sprintf("managed role retirement for %q awaits startup Leshy and desired/default proofs", name),
		)
		m.mu.Unlock()
		m.policyMu.Unlock()
		return false, nil
	}
	// Leshy was just restarted on the retirement permit for these exact
	// bytes; the source-policy proof does not repeat that restart.
	if err := m.reprovePolicyAuthorityLoadedLocked(ctx, m.takeRetirementReloadSHA256()); err != nil {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID,
			fmt.Errorf("retired role %q, but source-policy proof remains incomplete: %w", name, err))
	}
	if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID,
			fmt.Errorf("retired role %q, but desired/default proof remains incomplete: %w", name, err))
	}
	record, err = readManagedRoleLifecycle(stateDir)
	if err != nil {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID,
			fmt.Errorf("verify retirement record before clearing its proof fence: %w", err))
	}
	current, found := findManagedRoleRetirement(record, name)
	if !found || current.OperationID != retirement.OperationID || current.Phase != managedRoleResourcesClean {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID,
			fmt.Errorf("retirement identity or phase changed before clearing its proof fence"))
	}
	m.managedRoleRetirementStage("before_tombstone_clear")
	if err := removeManagedRoleLifecycleEntry(stateDir, name, retirement.OperationID); err != nil {
		m.policyMu.Unlock()
		return false, m.failManagedRoleRetirement(name, retirement.OperationID,
			fmt.Errorf("clear retirement record after both policy proofs: %w", err))
	}
	m.mu.Lock()
	m.clearPolicyAuthorityBlockerLocked(policyAuthorityManagedLifecycle, retirement.OperationID)
	m.mu.Unlock()
	m.policyMu.Unlock()
	return true, nil
}

func (m *Manager) managedRetirementAuthority() (string, committedManagedState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateDir, m.startupCommitted
}

func (m *Manager) newManagedRoleRetirementLocked(name, stateDir string, committed committedManagedState) (managedRoleRetirement, error) {
	if !config.ValidateInstanceName(name) {
		return managedRoleRetirement{}, fmt.Errorf("invalid role name %q", name)
	}
	if err := m.rejectRoleDefaultReferencesLocked(name); err != nil {
		return managedRoleRetirement{}, err
	}
	m.mu.Lock()
	r, loaded := m.roles[name]
	if !loaded || r == nil || r.cfg == nil || r.configPath == "" {
		m.mu.Unlock()
		return managedRoleRetirement{}, fmt.Errorf("role %q is not loaded", name)
	}
	if r.validationInFlight || r.recoveryInFlight || r.startInFlight || r.startPending {
		m.mu.Unlock()
		return managedRoleRetirement{}, fmt.Errorf("role %q has an operation in flight; retry after it settles", name)
	}
	if m.compositionTransition.Active || m.roleConfigUpdate.Active || m.bypassTransition.Active {
		m.mu.Unlock()
		return managedRoleRetirement{}, fmt.Errorf("a policy transition is in flight; retry role retirement after it settles")
	}
	path := r.configPath
	zone := r.cfg.EffectiveEndpointPolicy().Zone
	rulePriority := r.cfg.EffectiveEndpointPolicy().Priority
	m.mu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return managedRoleRetirement{}, fmt.Errorf("read role %q TOML for retirement: %w", name, err)
	}
	operationID, err := newManagedRoleOperationID()
	if err != nil {
		return managedRoleRetirement{}, err
	}
	return managedRoleRetirement{
		OperationID:  operationID,
		Role:         name,
		Zone:         zone,
		RulePriority: rulePriority,
		ActivationID: committed.Marker.ActivationID,
		Generation:   committed.Marker.ModeGeneration,
		ConfigSHA256: managedRoleConfigHash(data),
		Phase:        managedRoleRetiring,
	}, nil
}

func findManagedRoleRetirement(record managedRoleLifecycleRecord, role string) (managedRoleRetirement, bool) {
	for _, retirement := range record.Retirements {
		if retirement.Role == role {
			return retirement, true
		}
	}
	return managedRoleRetirement{}, false
}

func (m *Manager) rejectRoleDefaultReferencesLocked(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bypassMode == name {
		return fmt.Errorf("role %q owns the global default route; change the default route before retirement", name)
	}
	for profile, owner := range m.profileDefaults {
		if owner == name {
			return fmt.Errorf("role %q is the default route for profile %q; change that profile default before retirement", name, profile)
		}
	}
	return nil
}

// rejectRemovalPendingDesiredTargetLocked prevents a new composition intent
// from re-enabling a role whose durable retirement is already in progress.
// Callers hold m.mu and serialize the intent with policyMu.
func (m *Manager) rejectRemovalPendingDesiredTargetLocked(action string, target PersistedDesiredState) error {
	for _, name := range m.namesLocked() {
		if !target.Roles[name] {
			continue
		}
		if role := m.roles[name]; role != nil && role.removalPending {
			return fmt.Errorf("cannot %s: role %q is pending removal", action, name)
		}
	}
	return nil
}

func (m *Manager) validateRetiringRoleLoaded(retirement managedRoleRetirement) error {
	m.mu.Lock()
	r, loaded := m.roles[retirement.Role]
	if !loaded || r == nil || r.cfg == nil || r.configPath == "" {
		m.mu.Unlock()
		return fmt.Errorf("retiring role %q has no loaded source TOML", retirement.Role)
	}
	path := r.configPath
	cfg := r.cfg
	m.mu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read retiring role %q TOML: %w", retirement.Role, err)
	}
	if managedRoleConfigHash(data) != retirement.ConfigSHA256 || cfg.Name != retirement.Role || cfg.EffectiveEndpointPolicy().Zone != retirement.Zone {
		return fmt.Errorf("retiring role %q TOML identity does not match its tombstone", retirement.Role)
	}
	return nil
}

func (m *Manager) closeManagedRoleForRetirement(ctx context.Context, name string) error {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok || r == nil {
		m.mu.Unlock()
		return fmt.Errorf("role %q is not loaded", name)
	}
	if r.validationInFlight || r.recoveryInFlight || r.startInFlight || r.startPending {
		m.mu.Unlock()
		return fmt.Errorf("role %q has an operation in flight; retry after it settles", name)
	}
	r.removalPending = true
	if r.enabled {
		r.operation++
	}
	r.enabled = false
	r.startPending = false
	r.startReason = ""
	delete(m.startRetryPending, name)
	delete(m.startBackoffs, name)
	m.roles[name] = r
	m.bumpLocked()
	product := m.product
	selected := m.selectedRoutes
	managed := m.managedSelectedRoles[name]
	m.mu.Unlock()
	if product == nil {
		return fmt.Errorf("product controller is unavailable while retiring %q", name)
	}
	if err := product.SetRoleDesired(ctx, name, false); err != nil {
		return fmt.Errorf("disable product desired state for %q: %w", name, err)
	}
	if !product.SetRecovery(name, core.RecoveryState{}, core.RoleStopped, "retiring") {
		return fmt.Errorf("stop product recovery state for unknown role %q", name)
	}
	if managed {
		if selected == nil {
			return fmt.Errorf("managed selected-route manager is unavailable")
		}
		if _, _, err := selected.Freeze(ctx, name); err != nil {
			return fmt.Errorf("close selected-route admission for %q: %w", name, err)
		}
	}
	return nil
}

func (m *Manager) updateDesiredRoleForRetirement(ctx context.Context, role string, remove bool) error {
	m.mu.Lock()
	store := m.desiredStore
	m.mu.Unlock()
	if store == nil {
		return nil
	}
	state, err := store.Load(ctx)
	if IsDesiredStateMissing(err) {
		state = PersistedDesiredState{Schema: DesiredStateSchema, ActiveProfile: "default", Roles: map[string]bool{}}
		err = nil
	}
	if err != nil {
		return err
	}
	if state.Roles == nil {
		state.Roles = map[string]bool{}
	}
	if remove {
		delete(state.Roles, role)
	} else {
		state.Roles[role] = false
	}
	if err := store.Save(ctx, state); err != nil {
		return err
	}
	m.mu.Lock()
	m.desiredStateStatus = "persisted"
	m.mu.Unlock()
	return nil
}

func (m *Manager) proveManagedRoleResourcesClean(name string) error {
	m.mu.Lock()
	r, loaded := m.roles[name]
	selected := m.selectedRoutes
	m.mu.Unlock()
	if !loaded || r == nil {
		return fmt.Errorf("role %q disappeared before resources_clean proof", name)
	}
	if r.process != nil || r.enabled {
		return fmt.Errorf("role %q still has a live process or desired state", name)
	}
	if selected == nil {
		return fmt.Errorf("selected-route manager is unavailable during retirement proof")
	}
	if entries := selected.RegistrySnapshot(name); len(entries) != 0 {
		return fmt.Errorf("role %q still owns %d selected routes or parks", name, len(entries))
	}
	if err := selected.RemoveEmptyCheckpoint(name); err != nil {
		return err
	}
	return nil
}

func (m *Manager) finishManagedRoleRetirementLocked(ctx context.Context, stateDir string, retirement managedRoleRetirement) error {
	return m.finishManagedRoleRetirementLockedMode(ctx, stateDir, retirement, false)
}

func (m *Manager) finishManagedRoleRetirementLockedMode(
	ctx context.Context,
	stateDir string,
	retirement managedRoleRetirement,
	deferLeshyReload bool,
) error {
	if err := m.rejectRoleDefaultReferencesLocked(retirement.Role); err != nil {
		return err
	}
	path := filepath.Join(m.configDir, retirement.Role+".toml")
	if data, err := os.ReadFile(path); err == nil {
		if managedRoleConfigHash(data) != retirement.ConfigSHA256 {
			return fmt.Errorf("role %q TOML changed after resources_clean", retirement.Role)
		}
		if err := config.RemoveTunnel(m.configDir, retirement.Role); err != nil {
			return fmt.Errorf("remove retired role TOML: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect retired role TOML: %w", err)
	}
	m.managedRoleRetirementStage("toml_removed")
	if err := config.RemoveRoleSecret(m.secretsDirectory(), retirement.Role, config.SecretPassword); err != nil {
		return fmt.Errorf("remove retired role password file: %w", err)
	}
	if err := config.RemoveRoleSecret(m.secretsDirectory(), retirement.Role, config.SecretToken); err != nil {
		return fmt.Errorf("remove retired role token file: %w", err)
	}
	if err := fsutil.RemoveDurable(filepath.Join(m.routingDirectory(), retirement.Role+".txt")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove retired role routing list: %w", err)
	}
	ipv6Settings, err := config.RemoveRoleIPv6Setting(m.routingDirectory(), retirement.Role)
	if err != nil {
		return fmt.Errorf("remove retired role IPv6 policy: %w", err)
	}
	m.mu.Lock()
	m.roleIPv6 = ipv6Settings
	m.roleIPv6Loaded = true
	m.mu.Unlock()

	m.mu.Lock()
	r, loaded := m.roles[retirement.Role]
	m.mu.Unlock()
	if loaded && r != nil {
		if r.process != nil || r.enabled {
			return fmt.Errorf("role %q became active after resources_clean", retirement.Role)
		}
		if m.selectedRoutes != nil {
			if err := m.selectedRoutes.UnregisterRole(retirement.Role, retirement.Zone); err != nil {
				return fmt.Errorf("unregister retired selected-route role: %w", err)
			}
		}
		if err := m.product.RemoveRole(retirement.Role); err != nil {
			return fmt.Errorf("remove retired role from the controller: %w", err)
		}
		m.mu.Lock()
		delete(m.roles, retirement.Role)
		delete(m.managedSelectedRoles, retirement.Role)
		delete(m.managedOwnership, retirement.Role)
		delete(m.backoffs, retirement.Role)
		delete(m.recoveryBackoffs, retirement.Role)
		delete(m.recoveryRetryPending, retirement.Role)
		delete(m.recoveryCancels, retirement.Role)
		delete(m.startBackoffs, retirement.Role)
		delete(m.startRetryPending, retirement.Role)
		delete(m.restartHandoffPending, retirement.Role)
		delete(m.networkManagerBlocked, retirement.Role)
		m.rebuildProfileMapLocked()
		m.bumpLocked()
		m.mu.Unlock()
	}
	if err := m.updateDesiredRoleForRetirement(ctx, retirement.Role, true); err != nil {
		return fmt.Errorf("remove retired role from desired state: %w", err)
	}
	m.managedRoleRetirementStage("desired_entry_removed")
	state, err := m.removeRetiredManagedZone(retirement)
	if err != nil {
		return err
	}
	m.managedRoleRetirementStage("marker_reconciled")
	if err := m.regenerateAndVerifyLeshyConfigPolicyLocked(state); err != nil {
		return fmt.Errorf("regenerate and verify the retired policy: %w", err)
	}
	if deferLeshyReload {
		return nil
	}
	if err := m.reloadLeshyForManagedRoleRetirement(ctx); err != nil {
		return fmt.Errorf("reload Leshy after role retirement: %w", err)
	}
	return nil
}

// takeRetirementReloadSHA256 hands the digest of the configuration bytes that
// the last permitted retirement reload loaded to the proof that follows it.
func (m *Manager) takeRetirementReloadSHA256() *[sha256.Size]byte {
	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	loaded := m.retirementReloadSHA256
	m.retirementReloadSHA256 = nil
	return loaded
}

// reloadLeshyForManagedRoleRetirement restarts Leshy for a live managed role
// removal on the retirement permit. The removal fences route authority, so
// the ordinary reload met a closed startup gate (R8A, W6.7 row 17, traced on
// the lab VM 2026-12-12: "permit-absent" until systemd gave up). The removal
// then stopped at resources_clean with the TOML already gone, stayed pending
// until the next core start, and refused every further removal meanwhile.
func (m *Manager) reloadLeshyForManagedRoleRetirement(ctx context.Context) error {
	// A hook without a service observer is a pure stub: nothing models the
	// unit, so there is nothing to permit. With an observer the test models
	// the service, and the hook only stands in for the restart.
	if m.reloadHook != nil && m.startupLeshyObserver() == nil {
		return m.reloadHook(ctx)
	}
	mode := retirementReloadLive
	if m.reloadHook != nil {
		mode = retirementReloadInjected
	}
	permit, err := m.prepareManagedRoleRetirementReloadPermit(ctx, mode)
	if err != nil {
		return err
	}
	defer m.revokeLeshyReloadPermit(permit.attemptID)
	m.leshyStartupMu.Lock()
	if m.leshyReloadPermit != nil && time.Now().Before(m.leshyReloadPermit.expiresAt) {
		m.leshyStartupMu.Unlock()
		return fmt.Errorf("another Leshy startup permit is still active")
	}
	m.leshyReloadPermit = permit
	m.leshyStartupMu.Unlock()
	if m.reloadHook != nil {
		// The hook stands in for the restart only: the permit is published
		// first, so a test hook meets the same gate the real ExecStartPre
		// helper does. The service itself is the test's to describe.
		if err := m.reloadHook(ctx); err != nil {
			return err
		}
	} else if err := config.ReloadLeshy(ctx); err != nil {
		return err
	} else if err := m.verifyLeshyReload(permit); err != nil {
		return err
	}
	if err := m.validateManagedRoleRetirementReloadPermit(ctx, permit); err != nil {
		return err
	}
	// A pure stub says nothing about the service, so only a permitted reload
	// proves which bytes Leshy runs.
	if m.startupLeshyObserver() != nil || m.reloadHook == nil {
		digest := permit.configSHA256
		m.leshyStartupMu.Lock()
		m.retirementReloadSHA256 = &digest
		m.leshyStartupMu.Unlock()
	}
	return nil
}

func (m *Manager) removeRetiredManagedZone(retirement managedRoleRetirement) (committedManagedState, error) {
	_, state := m.managedRetirementAuthority()
	if !state.Managed || state.Marker == nil || state.Marker.ActivationID != retirement.ActivationID || state.Marker.ModeGeneration != retirement.Generation {
		return state, fmt.Errorf("managed marker identity changed during role retirement")
	}
	if retirement.Zone == "" {
		return state, nil
	}
	m.mu.Lock()
	for name, current := range m.roles {
		if name == retirement.Role || current == nil || current.cfg == nil {
			continue
		}
		if current.cfg.EffectiveEndpointPolicy().Zone == retirement.Zone {
			m.mu.Unlock()
			return state, fmt.Errorf("retired zone %q is still used by role %q", retirement.Zone, name)
		}
	}
	m.mu.Unlock()
	filtered := make([]string, 0, len(state.Marker.ManagedZones))
	found := false
	for _, zone := range state.Marker.ManagedZones {
		if zone == retirement.Zone {
			found = true
			continue
		}
		filtered = append(filtered, zone)
	}
	if found {
		if err := m.writeManagedMarker(state.Marker.Socket, filtered, state.Marker.ActivationID, state.Marker.ModeGeneration); err != nil {
			return state, fmt.Errorf("remove retired zone from managed marker: %w", err)
		}
		marker, exists, err := m.readManagedMarkerFile()
		if err != nil || !exists || marker.ActivationID != retirement.ActivationID || marker.ModeGeneration != retirement.Generation {
			return state, fmt.Errorf("re-read managed marker after role retirement: found=%v err=%v", exists, err)
		}
		if len(marker.ManagedZones) != len(filtered) {
			return state, fmt.Errorf("managed marker still carries the retired zone")
		}
		for index, zone := range filtered {
			if marker.ManagedZones[index] != zone {
				return state, fmt.Errorf("managed marker zone set changed unexpectedly during retirement")
			}
		}
		state.Marker = marker
	}
	m.mu.Lock()
	m.startupCommitted = state
	delete(m.managedSelectedRoles, retirement.Role)
	m.mu.Unlock()
	return state, nil
}

func (m *Manager) failManagedRoleRetirement(role, operationID string, err error) error {
	m.mu.Lock()
	m.quarantinePolicyAuthorityLocked(policyAuthorityManagedLifecycle, operationID, fmt.Sprintf("managed role retirement for %q is incomplete: %v", role, err))
	m.mu.Unlock()
	return err
}
