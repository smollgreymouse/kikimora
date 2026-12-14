package control

import (
	"context"
	"fmt"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// reloadLeshyForBypassTransition picks the Leshy reload for an armed default
// route transition. A journaled handover takes the handover reload. A managed
// transition without a journal takes a permit bound to the live transition:
// either the previous owner is a role without any bypass record (nothing to
// transfer, so no journal is written and no handover permit can be issued),
// or there is no previous owner at all and only the preference moves. In both
// cases the fence still closes route admission, so the ordinary reload cannot
// pass the Leshy startup gate. Outside managed mode the gate is open and the
// ordinary reload is enough.
func (m *Manager) reloadLeshyForBypassTransition(ctx context.Context) error {
	if m.hasDurableBypassHandover() {
		return m.reloadLeshyForBypassHandover(ctx)
	}
	snapshot := m.Snapshot()
	if !snapshot.StartupReady || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		// A running core whose admission is not fenced, or any core that is
		// still starting, reloads the ordinary way, as before.
		return m.reloadLeshy(ctx)
	}
	return m.reloadLeshyForBypassOwnerWithoutRecords(ctx)
}

// reloadLeshyForBypassOwnerWithoutRecords restarts Leshy for a live managed
// owner transition that has no handover journal (R8A, row 11 after a
// disconnect, 2026-12-11). The ordinary reload left the gate at
// "permit-absent" for the whole systemd timeout, the rollback failed the same
// way and the policy authority stayed quarantined until the next core start.
func (m *Manager) reloadLeshyForBypassOwnerWithoutRecords(ctx context.Context) error {
	if m.reloadHook != nil && m.startupLeshyObserver() == nil {
		// An explicit development/test reload command owns a fixture Leshy
		// process, not leshy.service. Keep the transition fence closed while
		// that process is replaced; installed production runs have no custom
		// hook and continue through the strict systemd identity permit below.
		return m.reloadHook(ctx)
	}
	permit, err := m.prepareBypassOwnerWithoutRecordsReloadPermit()
	if err != nil {
		return err
	}
	defer m.revokeLeshyReloadPermit(permit.attemptID)
	// The hook stands in for the restart only: the permit is published first,
	// so a test hook meets the same gate the real ExecStartPre helper does.
	if m.reloadHook != nil {
		if err := m.reloadHook(ctx); err != nil {
			return err
		}
	} else if err := config.ReloadLeshy(ctx); err != nil {
		return err
	}
	if err := m.verifyLeshyReload(permit); err != nil {
		return err
	}
	return m.validateBypassOwnerWithoutRecordsReloadPermit(permit)
}

func (m *Manager) prepareBypassOwnerWithoutRecordsReloadPermit() (*leshyReloadPermit, error) {
	snapshot := m.Snapshot()
	if !snapshot.StartupReady || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return nil, fmt.Errorf("an owner change without records requires a live managed transition with route admission fenced")
	}
	m.mu.Lock()
	transition := m.bypassTransition
	transitionEpoch := m.bypassTransitionEpoch
	stateDir := m.stateDir
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	configPath := m.leshyConfigPath
	recoveryPending := len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0
	m.mu.Unlock()
	if !transition.Active || stateDir == "" || activationID == "" || modeGeneration == 0 {
		return nil, fmt.Errorf("an owner change without records requires an active managed owner transition")
	}
	if recoveryPending {
		return nil, fmt.Errorf("the owner change without records is blocked by unresolved route recovery")
	}
	// A journal that belongs to this transition owns its own reload permit.
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return nil, fmt.Errorf("read the durable bypass handover before Leshy reload: %w", err)
	}
	if exists && journal.BypassHandover != nil && journal.ID == transition.OperationID {
		return nil, fmt.Errorf("the active owner handover has a durable journal")
	}
	if configPath == "" {
		configPath = config.DefaultLeshyConfigPath()
	}
	// Forward and rollback differ in which side the durable file carries, so
	// the permit pins the owner it read instead of one fixed side.
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return nil, fmt.Errorf("read the strict owner before Leshy reload: %w", err)
	}
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	previousOwner := transition.From
	if previousOwner == "" {
		previousOwner = config.BypassDirect
	}
	if strictOwner != previousOwner && strictOwner != transition.To {
		return nil, fmt.Errorf("the durable default-route owner %q is neither side of the active owner transition", strictOwner)
	}
	configFileIdentity, err := m.readStartupFileIdentity(configPath)
	if err != nil {
		return nil, fmt.Errorf("identify the generated Leshy configuration: %w", err)
	}
	policyFingerprint, err := m.leshyPolicyFingerprintLocked()
	if err != nil {
		return nil, fmt.Errorf("fingerprint the managed Leshy policy: %w", err)
	}
	service, err := m.readStartupLeshyServiceIdentity()
	if err != nil {
		return nil, fmt.Errorf("read the Leshy service identity before reload: %w", err)
	}
	if service.InvocationID == "" || service.BinaryPath == "" || service.ConfigPath != configPath {
		return nil, fmt.Errorf("the Leshy service identity does not match the generated configuration")
	}
	if err := validateStartupLeshyExecStart(service, nil); err != nil {
		return nil, err
	}
	binaryFileIdentity, err := m.readStartupFileIdentity(service.BinaryPath)
	if err != nil {
		return nil, fmt.Errorf("identify the Leshy executable: %w", err)
	}
	attemptID, err := NewProfileSwitchID()
	if err != nil {
		return nil, err
	}
	permit := &leshyReloadPermit{
		kind:      leshyReloadPermitBypassOwnerWithoutRecords,
		attemptID: attemptID, stateDir: stateDir,
		bypassTransitionOperationID: transition.OperationID, bypassTransitionEpoch: transitionEpoch,
		sourceRole: transition.From, targetMode: transition.To,
		configuredOwner: strictOwner,
		activationID:    activationID, modeGeneration: modeGeneration,
		configPath: configPath, configSHA256: configFileIdentity.SHA256,
		policyFingerprint:  policyFingerprint,
		configFileIdentity: configFileIdentity,
		binaryPath:         service.BinaryPath, binarySHA256: binaryFileIdentity.SHA256,
		binaryFileIdentity: binaryFileIdentity, execStartArgs: append([]string(nil), service.ExecStartArgs...),
		oldInvocationID: service.InvocationID,
		expiresAt:       time.Now().Add(leshyReloadPermitLifetime),
	}
	if err := m.validateBypassOwnerWithoutRecordsReloadPermit(permit); err != nil {
		return nil, fmt.Errorf("validate the owner change permit before publication: %w", err)
	}
	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	if m.leshyReloadPermit != nil && time.Now().Before(m.leshyReloadPermit.expiresAt) {
		return nil, fmt.Errorf("another Leshy startup permit is still active")
	}
	m.leshyReloadPermit = permit
	return permit, nil
}

// validateBypassOwnerWithoutRecordsReloadPermit proves that the transition
// this permit was issued for is still the armed one, that the durable owner
// did not move under it, and that Leshy reloaded the exact files.
func (m *Manager) validateBypassOwnerWithoutRecordsReloadPermit(permit *leshyReloadPermit) error {
	if permit == nil || permit.kind != leshyReloadPermitBypassOwnerWithoutRecords || time.Now().After(permit.expiresAt) {
		return fmt.Errorf("the owner change permit is missing, expired or of another kind")
	}
	snapshot := m.Snapshot()
	if !snapshot.StartupReady || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return fmt.Errorf("the owner change without records is no longer fenced in managed mode")
	}
	m.mu.Lock()
	transition := m.bypassTransition
	transitionEpoch := m.bypassTransitionEpoch
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	m.mu.Unlock()
	if !transition.Active || transition.OperationID != permit.bypassTransitionOperationID ||
		transitionEpoch != permit.bypassTransitionEpoch ||
		transition.From != permit.sourceRole || transition.To != permit.targetMode ||
		activationID != permit.activationID || modeGeneration != permit.modeGeneration {
		return fmt.Errorf("the live owner transition no longer matches its Leshy startup permit")
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("re-read the durable owner during Leshy reload: %w", err)
	}
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	if strictOwner != permit.configuredOwner {
		return fmt.Errorf("the durable default-route owner changed during Leshy reload")
	}
	return m.validateStartupLeshyExecutionAndFiles(permit)
}

// currentLeshyReloadPermitKind names the published permit, or "none".
func (m *Manager) currentLeshyReloadPermitKind() leshyReloadPermitKind {
	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	if m.leshyReloadPermit == nil {
		return 0
	}
	return m.leshyReloadPermit.kind
}
