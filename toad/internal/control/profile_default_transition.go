package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// setProfileDefaultDirectOwnerLocked owns the direct-to-role default change as
// one durable operation. policyMu is held by SetProfileDefault for the whole
// call. The role remains desired on both sides; only its saved/effective
// default policy changes.
func (m *Manager) setProfileDefaultDirectOwnerLocked(
	ctx context.Context,
	profile string,
	target string,
	previousDefaults map[string]string,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.stateDir == "" || m.configDir == "" || m.desiredStore == nil || m.selectedRoutes == nil {
		m.mu.Unlock()
		return fmt.Errorf("managed set-profile-default needs state, configuration, desired-state and selected-route stores")
	}
	if m.compositionTransition.Active || m.bypassTransition.Active {
		m.mu.Unlock()
		return fmt.Errorf("another profile or default-route transition is active")
	}
	if m.activeProfile != profile || m.effectiveBypassModeLocked() != config.BypassDirect {
		m.mu.Unlock()
		return fmt.Errorf("the active profile is no longer using the direct default policy")
	}
	if previous, ok := previousDefaults[profile]; ok && previous != config.BypassDirect {
		m.mu.Unlock()
		return fmt.Errorf("the profile preference changed before the direct-to-owner transaction")
	}
	if !m.desiredStateLocked().Roles[target] {
		m.mu.Unlock()
		return fmt.Errorf("default owner %q must remain desired during the default-policy change", target)
	}
	store := m.desiredStore
	selectedRoutes := m.selectedRoutes
	stateDir := m.stateDir
	configDir := m.configDir
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	previousDesired := clonePersistedDesiredState(m.desiredStateLocked())
	previousConfiguredOwner := m.configuredBypassOwner
	if previousConfiguredOwner == "" {
		previousConfiguredOwner = config.BypassDirect
	}
	m.mu.Unlock()

	if activationID == "" || modeGeneration == 0 || previousDesired.ActiveProfile != profile {
		return fmt.Errorf("the managed set-profile-default transaction lacks a stable activation, generation, or desired profile")
	}
	if previousConfiguredOwner != config.BypassDirect {
		return fmt.Errorf("the direct-to-owner transaction found configured owner %q", previousConfiguredOwner)
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("read durable desired state before changing the profile default: %w", err)
	}
	if !persistedDesiredStatesEqual(previousDesired, durableDesired) {
		return fmt.Errorf("durable desired state changed before the profile default transaction")
	}
	committed, err := m.LoadCommittedManagedState()
	if err != nil || !committed.Managed || committed.Marker == nil ||
		committed.Marker.ActivationID != activationID || committed.Marker.ModeGeneration != modeGeneration {
		if err != nil {
			return fmt.Errorf("read committed managed state before changing the profile default: %w", err)
		}
		return fmt.Errorf("the committed managed activation changed before the profile default transaction")
	}
	m.mu.Lock()
	readinessErr := m.alreadyEnabledTargetReadinessLocked(target)
	m.mu.Unlock()
	if readinessErr != nil {
		return fmt.Errorf("default owner %q is not ready: %w", target, readinessErr)
	}
	managedRoles := m.managedRoleNames()
	sort.Strings(managedRoles)
	if err := selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("the direct-to-owner transition found existing bypass route ownership: %w", err)
	}
	bypassSnapshot, err := snapshotPolicyFile(m.bypassPath())
	if err != nil {
		return err
	}
	oldPolicy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return err
	}
	id, err := NewProfileSwitchID()
	if err != nil {
		return err
	}
	_, fromPresent := previousDefaults[profile]
	newDefaults := cloneProfileDefaultsMap(previousDefaults)
	newDefaults[profile] = target
	journal := ProfileSwitchJournal{
		Operation:          ProfileSwitchOperation,
		Intent:             ProfileSwitchIntentSetProfileDefault,
		Schema:             ProfileSwitchJournalDefaultPolicySchema,
		Phase:              ProfileSwitchPrepared,
		ID:                 id,
		FromProfile:        profile,
		ToProfile:          profile,
		FromDefault:        config.BypassDirect,
		ToDefault:          target,
		FromDefaultPresent: fromPresent,
		ConfiguredDefault:  target,
		ActivationID:       activationID,
		ModeGeneration:     modeGeneration,
		PreviousDesired:    clonePersistedDesiredState(previousDesired),
		TargetDesired:      clonePersistedDesiredState(previousDesired),
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		return fmt.Errorf("durably prepare the set-profile-default transaction: %w", err)
	}

	m.mu.Lock()
	if m.compositionTransition.Active || m.bypassTransition.Active || m.activeProfile != profile ||
		m.managedActivationID != activationID || m.modeGeneration != modeGeneration {
		m.mu.Unlock()
		if err := RemoveProfileSwitchJournal(stateDir); err != nil {
			return m.blockProfileDefaultTransaction(journal, fmt.Errorf("the managed profile changed while preparing the default transaction; remove its unused journal: %w", err))
		}
		return fmt.Errorf("the managed profile changed while preparing the default transaction")
	}
	m.compositionTransition = compositionTransition{
		Active: true, ID: id, Kind: ProfileSwitchIntentSetProfileDefault,
		Intent: ProfileSwitchIntentSetProfileDefault, From: profile, To: profile,
		FromDefault: config.BypassDirect, ToDefault: target,
		PreviousDesired: clonePersistedDesiredState(previousDesired),
		TargetDesired:   clonePersistedDesiredState(previousDesired),
	}
	m.beginBypassTransitionLocked("", target)
	m.bypassTransition.OperationID = id
	m.bypassTransition.ActivationID = activationID
	m.invalidateDesiredDefaultPolicyProofLocked()
	m.mu.Unlock()

	if err := MarkProfileSwitchPhase(stateDir, id, ProfileSwitchBypassInProgress); err != nil {
		return m.rollbackProfileDefaultTransaction(ctx, journal, previousDefaults, bypassSnapshot, oldPolicy,
			fmt.Errorf("record the forward profile-default phase: %w", err))
	}
	journal.Phase = ProfileSwitchBypassInProgress
	if err := config.WriteProfileDefaults(configDir, config.ProfileDefaults{
		Schema: config.ProfileDefaultsSchema, Profiles: newDefaults,
	}); err != nil {
		return m.rollbackProfileDefaultTransaction(ctx, journal, previousDefaults, bypassSnapshot, oldPolicy,
			fmt.Errorf("write the target profile-default preference: %w", err))
	}
	if err := config.WriteBypassMode(m.bypassPath(), target); err != nil {
		return m.rollbackProfileDefaultTransaction(ctx, journal, previousDefaults, bypassSnapshot, oldPolicy,
			fmt.Errorf("write the target effective default owner: %w", err))
	}
	m.mu.Lock()
	m.profileDefaults = cloneProfileDefaultsMap(newDefaults)
	m.bypassMode = target
	m.bypassModeLoaded = true
	m.configuredBypassOwner = target
	m.mu.Unlock()
	if err := m.regenerateLeshyConfigPolicyLocked(); err != nil {
		return m.rollbackProfileDefaultTransaction(ctx, journal, previousDefaults, bypassSnapshot, oldPolicy,
			fmt.Errorf("render the target Leshy default policy: %w", err))
	}
	if err := m.reloadLeshyForProfileDefault(ctx, journal, false, false); err != nil {
		return m.rollbackProfileDefaultTransaction(ctx, journal, previousDefaults, bypassSnapshot, oldPolicy,
			fmt.Errorf("reload Leshy for the target profile default: %w", err))
	}
	if err := MarkProfileSwitchPhase(stateDir, id, ProfileSwitchBypassCommitted); err != nil {
		return m.blockProfileDefaultTransaction(journal, fmt.Errorf("record the proven target default policy: %w", err))
	}
	journal.Phase = ProfileSwitchBypassCommitted
	if err := m.finishProfileDefaultTransaction(ctx, journal, newDefaults, target); err != nil {
		return m.blockProfileDefaultTransaction(journal, err)
	}
	return nil
}

func cloneProfileDefaultsMap(value map[string]string) map[string]string {
	clone := make(map[string]string, len(value)+1)
	for profile, mode := range value {
		clone[profile] = mode
	}
	return clone
}

func (m *Manager) rollbackProfileDefaultTransaction(
	ctx context.Context,
	journal ProfileSwitchJournal,
	previousDefaults map[string]string,
	bypassSnapshot policyFileSnapshot,
	oldPolicy leshyRenderPolicy,
	forwardErr error,
) error {
	if err := MarkProfileSwitchPhase(journalStateDir(m), journal.ID, ProfileSwitchRollbackPending); err != nil {
		return m.blockProfileDefaultTransaction(journal,
			errors.Join(forwardErr, fmt.Errorf("persist the rollback-pending profile-default phase: %w", err)))
	}
	journal.Phase = ProfileSwitchRollbackPending
	configDir := m.configDir
	if err := config.WriteProfileDefaults(configDir, config.ProfileDefaults{
		Schema: config.ProfileDefaultsSchema, Profiles: cloneProfileDefaultsMap(previousDefaults),
	}); err != nil {
		return m.blockProfileDefaultTransaction(journal,
			errors.Join(forwardErr, fmt.Errorf("restore the previous profile-default preference: %w", err)))
	}
	if err := bypassSnapshot.Restore(); err != nil {
		return m.blockProfileDefaultTransaction(journal,
			errors.Join(forwardErr, fmt.Errorf("restore the previous effective default owner: %w", err)))
	}
	m.mu.Lock()
	m.profileDefaults = cloneProfileDefaultsMap(previousDefaults)
	m.bypassMode = config.BypassDirect
	m.bypassModeLoaded = true
	m.configuredBypassOwner = config.BypassDirect
	m.mu.Unlock()
	if err := m.writeLeshyConfigPolicyLocked(oldPolicy); err != nil {
		return m.blockProfileDefaultTransaction(journal,
			errors.Join(forwardErr, fmt.Errorf("render the restored direct Leshy policy: %w", err)))
	}
	if err := m.verifyProfileDefaultBypassAbsence(ctx, journal); err != nil {
		return m.blockProfileDefaultTransaction(journal,
			errors.Join(forwardErr, fmt.Errorf("prove bypass ownership is drained before rollback: %w", err)))
	}
	if err := m.reloadLeshyForProfileDefault(ctx, journal, false, true); err != nil {
		return m.blockProfileDefaultTransaction(journal,
			errors.Join(forwardErr, fmt.Errorf("scoped rollback reload to direct failed: %w", err)))
	}
	if err := m.finishProfileDefaultTransaction(ctx, journal, previousDefaults, config.BypassDirect); err != nil {
		return m.blockProfileDefaultTransaction(journal, errors.Join(forwardErr, err))
	}
	return forwardErr
}

// journalStateDir reads the already-frozen state root without exposing it in a
// permit or journal. The caller owns policyMu.
func journalStateDir(m *Manager) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateDir
}

func (m *Manager) verifyProfileDefaultBypassAbsence(ctx context.Context, journal ProfileSwitchJournal) error {
	m.mu.Lock()
	selectedRoutes := m.selectedRoutes
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	m.mu.Unlock()
	roles := m.managedRoleNames()
	if selectedRoutes == nil || activationID != journal.ActivationID || modeGeneration != journal.ModeGeneration {
		return fmt.Errorf("the selected-route writer or managed generation changed during the profile-default transaction")
	}
	sort.Strings(roles)
	return selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, roles, activationID, modeGeneration)
}

func (m *Manager) blockProfileDefaultTransaction(journal ProfileSwitchJournal, cause error) error {
	if cause == nil {
		cause = fmt.Errorf("profile-default transition proof failed")
	}
	m.mu.Lock()
	m.quarantinePolicyAuthorityLocked(policyAuthorityProfileSwitch, journal.ID,
		"set-profile-default remains fenced after an unproved transition: "+cause.Error())
	m.bumpLocked()
	m.mu.Unlock()
	return fmt.Errorf("set-profile-default operation %s remains pending under its admission fence: %w", journal.ID, cause)
}

func (m *Manager) finishProfileDefaultTransaction(
	ctx context.Context,
	journal ProfileSwitchJournal,
	defaults map[string]string,
	effective string,
) error {
	if err := m.proveDesiredDefaultPolicyLocked(ctx, journal.ID, false); err != nil {
		return fmt.Errorf("prove the completed profile-default policy: %w", err)
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("re-read the configured owner after profile-default reload: %w", err)
	}
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	if strictOwner != effective {
		return fmt.Errorf("configured owner after profile-default reload is %q, want %q", strictOwner, effective)
	}
	persistedDefaults, err := config.ReadProfileDefaults(m.configDir)
	if err != nil || !equalStringMap(persistedDefaults.Profiles, defaults) {
		if err != nil {
			return fmt.Errorf("re-read profile defaults after Leshy reload: %w", err)
		}
		return fmt.Errorf("profile-default map changed during the Leshy reload")
	}
	if err := m.verifyProfileDefaultBypassAbsence(ctx, journal); err != nil {
		return fmt.Errorf("re-prove selected-route state after Leshy reload: %w", err)
	}
	current, exists, err := ReadProfileSwitchJournal(journalStateDir(m))
	if err != nil || !exists || current.ID != journal.ID || current.Phase != journal.Phase ||
		current.ActivationID != journal.ActivationID || current.ModeGeneration != journal.ModeGeneration {
		if err != nil {
			return fmt.Errorf("re-read the profile-default journal after reload: %w", err)
		}
		return fmt.Errorf("profile-default journal changed during the Leshy reload")
	}
	m.mu.Lock()
	fenceMatches := m.compositionTransition.Active && m.compositionTransition.ID == journal.ID &&
		m.bypassTransition.Active && m.bypassTransition.OperationID == journal.ID
	m.mu.Unlock()
	if !fenceMatches {
		return fmt.Errorf("the profile-default admission fence changed before completion")
	}
	if err := RemoveProfileSwitchJournal(journalStateDir(m)); err != nil {
		return fmt.Errorf("remove the proven profile-default journal: %w", err)
	}
	m.mu.Lock()
	m.clearPolicyAuthorityBlockerLocked(policyAuthorityProfileSwitch, journal.ID)
	m.compositionTransition = compositionTransition{}
	m.clearBypassTransitionLocked()
	m.desiredDefaultPolicyRequired = true
	m.desiredDefaultPolicyProven = true
	m.desiredDefaultPolicyProofState = m.desiredDefaultPolicyProofStateLocked()
	m.profileDefaults = cloneProfileDefaultsMap(defaults)
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}

func equalStringMap(left, right map[string]string) bool {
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

func (m *Manager) restorePendingProfileDefault(state committedManagedState) error {
	m.mu.Lock()
	stateDir := m.stateDir
	store := m.desiredStore
	m.mu.Unlock()
	if stateDir == "" {
		return nil
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return fmt.Errorf("read pending set-profile-default journal during startup: %w", err)
	}
	if !exists || journal.Intent != ProfileSwitchIntentSetProfileDefault {
		return nil
	}
	if journal.Phase != ProfileSwitchRollbackPending && journal.Phase != ProfileSwitchBypassCommitted {
		return fmt.Errorf("set-profile-default startup replay has unreconciled phase %q", journal.Phase)
	}
	if !state.Managed || state.Marker == nil || store == nil ||
		state.Marker.ActivationID != journal.ActivationID || state.Marker.ModeGeneration != journal.ModeGeneration {
		return fmt.Errorf("pending set-profile-default journal does not match the committed managed activation")
	}
	durableDesired, err := store.Load(context.Background())
	if err != nil || !persistedDesiredStatesEqual(durableDesired, journal.TargetDesired) ||
		!persistedDesiredStatesEqual(durableDesired, journal.PreviousDesired) {
		if err != nil {
			return fmt.Errorf("read desired state for pending profile-default startup: %w", err)
		}
		return fmt.Errorf("pending profile-default journal no longer matches desired state")
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("read effective owner for pending profile-default startup: %w", err)
	}
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	expectedOwner := journal.ToDefault
	from, to := "", journal.ToDefault
	if journal.Phase == ProfileSwitchRollbackPending {
		expectedOwner = journal.FromDefault
		from, to = journal.ToDefault, journal.FromDefault
	}
	if strictOwner != expectedOwner {
		return fmt.Errorf("pending set-profile-default phase %q requires owner %q, found %q", journal.Phase, expectedOwner, strictOwner)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.compositionTransition.Active || m.bypassTransition.Active {
		return fmt.Errorf("another transition already owns set-profile-default startup recovery")
	}
	if (m.managedActivationID != "" && m.managedActivationID != journal.ActivationID) ||
		(m.modeGeneration != 0 && m.modeGeneration != journal.ModeGeneration) {
		return fmt.Errorf("pending set-profile-default journal belongs to another mode generation")
	}
	m.bypassTransitionEpoch++
	if m.bypassTransitionEpoch == 0 {
		m.bypassTransitionEpoch++
	}
	m.bypassTransition = bypassTransition{
		Active: true, From: from, To: to, OperationID: journal.ID,
		ActivationID: journal.ActivationID,
	}
	m.compositionTransition = compositionTransition{
		Active: true, ID: journal.ID, Kind: journal.Intent, Intent: journal.Intent,
		From: journal.FromProfile, To: journal.ToProfile,
		FromDefault: journal.FromDefault, ToDefault: journal.ToDefault,
		PreviousDesired: clonePersistedDesiredState(journal.PreviousDesired),
		TargetDesired:   clonePersistedDesiredState(journal.TargetDesired),
	}
	m.configuredBypassOwner = expectedOwner
	m.bypassMode = expectedOwner
	m.bypassModeLoaded = true
	m.startupProfileDefaultJournalID = journal.ID
	m.invalidateDesiredDefaultPolicyProofLocked()
	m.bumpLocked()
	return nil
}

func (m *Manager) CompleteStartupProfileDefault(ctx context.Context) error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	m.mu.Lock()
	stateDir := m.stateDir
	journalID := m.startupProfileDefaultJournalID
	store := m.desiredStore
	m.mu.Unlock()
	if stateDir == "" || journalID == "" {
		return nil
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || journal.ID != journalID || journal.Intent != ProfileSwitchIntentSetProfileDefault {
		if err != nil {
			return fmt.Errorf("read pending set-profile-default startup journal: %w", err)
		}
		return fmt.Errorf("pending set-profile-default startup journal changed")
	}
	if store == nil {
		return fmt.Errorf("pending set-profile-default startup has no desired-state reader")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil || !persistedDesiredStatesEqual(durableDesired, journal.TargetDesired) ||
		!persistedDesiredStatesEqual(durableDesired, journal.PreviousDesired) {
		if err != nil {
			return fmt.Errorf("read pending set-profile-default desired state: %w", err)
		}
		return fmt.Errorf("pending set-profile-default desired state changed")
	}
	owner := journal.ToDefault
	if journal.Phase == ProfileSwitchRollbackPending {
		owner = journal.FromDefault
	} else if journal.Phase != ProfileSwitchBypassCommitted {
		return m.blockProfileDefaultTransaction(journal, fmt.Errorf("startup replay found unsupported phase %q", journal.Phase))
	}
	if owner != config.BypassDirect {
		m.mu.Lock()
		readinessErr := m.alreadyEnabledTargetReadinessLocked(owner)
		m.mu.Unlock()
		if readinessErr != nil {
			return m.blockProfileDefaultTransaction(journal, fmt.Errorf("startup default owner %q is not ready: %w", owner, readinessErr))
		}
	}
	if err := m.verifyProfileDefaultBypassAbsence(ctx, journal); err != nil {
		return m.blockProfileDefaultTransaction(journal, fmt.Errorf("startup replay cannot prove bypass route ownership absent: %w", err))
	}
	rollback := journal.Phase == ProfileSwitchRollbackPending
	if err := m.reloadLeshyForProfileDefault(ctx, journal, true, rollback); err != nil {
		return m.blockProfileDefaultTransaction(journal, fmt.Errorf("replay the scoped profile-default Leshy reload: %w", err))
	}
	defaults, err := config.ReadProfileDefaults(m.configDir)
	if err != nil {
		return m.blockProfileDefaultTransaction(journal, fmt.Errorf("read profile defaults after startup reload: %w", err))
	}
	if err := m.finishProfileDefaultTransaction(ctx, journal, defaults.Profiles, owner); err != nil {
		return m.blockProfileDefaultTransaction(journal, err)
	}
	m.mu.Lock()
	m.startupProfileDefaultJournalID = ""
	m.mu.Unlock()
	return nil
}

func (m *Manager) reloadLeshyForProfileDefault(
	ctx context.Context,
	journal ProfileSwitchJournal,
	startupRecovery bool,
	rollback bool,
) error {
	if m.reloadHook != nil {
		return m.reloadHook(ctx)
	}
	permit, err := m.prepareProfileDefaultReloadPermit(ctx, journal, startupRecovery, rollback)
	if err != nil {
		return err
	}
	defer m.revokeLeshyReloadPermit(permit.attemptID)
	if startupRecovery {
		if err := platformReloadLeshyForStartupRecoveryObserved(
			ctx, permit, m.bindLeshyReloadPermit, m.startupLeshyObserver(), m.authorizeLeshyStartup,
		); err != nil {
			return err
		}
	} else if err := config.ReloadLeshy(ctx); err != nil {
		return err
	}
	if err := m.verifyLeshyReload(permit); err != nil {
		return err
	}
	return m.validateProfileDefaultReloadPermit(ctx, permit)
}

func (m *Manager) prepareProfileDefaultReloadPermit(
	ctx context.Context,
	journal ProfileSwitchJournal,
	startupRecovery bool,
	rollback bool,
) (*leshyReloadPermit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	snapshot := m.Snapshot()
	if snapshot.StartupReady == startupRecovery || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return nil, fmt.Errorf("a profile-default permit requires managed startup or a live transition with route admission fenced")
	}
	m.mu.Lock()
	stateDir := m.stateDir
	configPath := m.leshyConfigPath
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	selectedRoutes := m.selectedRoutes
	store := m.desiredStore
	composition := m.compositionTransition
	transition := m.bypassTransition
	transitionEpoch := m.bypassTransitionEpoch
	configuredOwner := m.configuredBypassOwner
	effectiveMode := m.effectiveBypassModeLocked()
	handoverPending := len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0
	m.mu.Unlock()
	if stateDir == "" || activationID == "" || modeGeneration == 0 || selectedRoutes == nil || store == nil {
		return nil, fmt.Errorf("the profile-default permit lacks managed state, desired state, or route writer")
	}
	if configPath == "" {
		configPath = config.DefaultLeshyConfigPath()
	}
	if handoverPending {
		return nil, fmt.Errorf("the profile-default permit is blocked by unresolved route recovery")
	}
	current, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || current.ID != journal.ID || current.Phase != journal.Phase ||
		current.Intent != ProfileSwitchIntentSetProfileDefault {
		if err != nil {
			return nil, fmt.Errorf("read profile-default journal for reload permit: %w", err)
		}
		return nil, fmt.Errorf("the profile-default journal changed before Leshy reload")
	}
	kind := leshyReloadPermitProfileDefaultForward
	wantOwner := journal.ToDefault
	wantFrom, wantTo := "", journal.ToDefault
	if rollback {
		kind = leshyReloadPermitProfileDefaultRollback
		wantOwner = journal.FromDefault
		wantFrom, wantTo = journal.ToDefault, journal.FromDefault
		if journal.Phase != ProfileSwitchRollbackPending {
			return nil, fmt.Errorf("rollback permit requires the durable rollback-pending phase")
		}
	} else if journal.Phase != ProfileSwitchBypassInProgress && journal.Phase != ProfileSwitchBypassCommitted {
		return nil, fmt.Errorf("forward permit requires an in-progress or committed target phase")
	}
	if rollback && kind != leshyReloadPermitProfileDefaultRollback || !rollback && kind != leshyReloadPermitProfileDefaultForward {
		return nil, fmt.Errorf("profile-default reload direction does not match its journal phase")
	}
	if activationID != journal.ActivationID || modeGeneration != journal.ModeGeneration ||
		configuredOwner != wantOwner || effectiveMode != wantOwner ||
		!composition.Active || composition.ID != journal.ID || composition.Intent != journal.Intent ||
		composition.Kind != journal.Intent || composition.From != journal.FromProfile || composition.To != journal.ToProfile ||
		composition.FromDefault != journal.FromDefault || composition.ToDefault != journal.ToDefault ||
		!persistedDesiredStatesEqual(composition.PreviousDesired, journal.PreviousDesired) ||
		!persistedDesiredStatesEqual(composition.TargetDesired, journal.TargetDesired) ||
		!transition.Active || transition.OperationID != journal.ID || transition.From != wantFrom || transition.To != wantTo ||
		transition.ActivationID != journal.ActivationID || transitionEpoch == 0 {
		return nil, fmt.Errorf("the in-memory profile-default transition differs from its durable journal")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil || !persistedDesiredStatesEqual(durableDesired, journal.TargetDesired) ||
		!persistedDesiredStatesEqual(durableDesired, journal.PreviousDesired) {
		if err != nil {
			return nil, fmt.Errorf("read desired state for profile-default permit: %w", err)
		}
		return nil, fmt.Errorf("desired state changed during profile-default transaction")
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return nil, fmt.Errorf("read strict configured owner for profile-default permit: %w", err)
	}
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	if strictOwner != wantOwner {
		return nil, fmt.Errorf("strict configured owner %q does not match profile-default phase owner %q", strictOwner, wantOwner)
	}
	if !rollback {
		m.mu.Lock()
		readinessErr := m.alreadyEnabledTargetReadinessLocked(journal.ToDefault)
		m.mu.Unlock()
		if readinessErr != nil {
			return nil, fmt.Errorf("target profile-default owner is not ready: %w", readinessErr)
		}
	}
	if err := m.verifyProfileDefaultBypassAbsence(ctx, journal); err != nil {
		return nil, fmt.Errorf("prove bypass route state before Leshy reload: %w", err)
	}
	committed, err := m.LoadCommittedManagedState()
	if err != nil || !committed.Managed || committed.Marker == nil ||
		committed.Marker.ActivationID != activationID || committed.Marker.ModeGeneration != modeGeneration {
		return nil, fmt.Errorf("the committed managed marker changed during profile-default reload preparation")
	}
	markerSHA256, err := fileSHA256(m.managedMarkerPath())
	if err != nil {
		return nil, fmt.Errorf("hash the managed marker for profile-default permit: %w", err)
	}
	configFileIdentity, err := m.readStartupFileIdentity(configPath)
	if err != nil {
		return nil, fmt.Errorf("identify generated Leshy configuration for profile-default permit: %w", err)
	}
	policyFingerprint, err := m.leshyPolicyFingerprintLocked()
	if err != nil {
		return nil, fmt.Errorf("fingerprint profile-default Leshy policy: %w", err)
	}
	service, err := m.readStartupLeshyServiceIdentity()
	if err != nil {
		return nil, fmt.Errorf("read Leshy service identity for profile-default permit: %w", err)
	}
	if service.BinaryPath == "" || service.ConfigPath != configPath {
		return nil, fmt.Errorf("Leshy service identity does not match the profile-default configuration")
	}
	if err := validateStartupLeshyExecStart(service, nil); err != nil {
		return nil, err
	}
	oldInvocationID := service.InvocationID
	if startupRecovery {
		if observer := m.startupLeshyObserver(); observer != nil {
			_, jobType, jobActive, jobErr := m.readStartupLeshyUnitJob()
			if jobErr != nil {
				return nil, fmt.Errorf("read Leshy unit job before profile-default startup reload: %w", jobErr)
			}
			oldInvocationID, err = startupRecoveryOldInvocation(service, jobType, jobActive)
		} else {
			oldInvocationID, err = platformStartupRecoveryOldInvocation(service)
		}
		if err != nil {
			return nil, fmt.Errorf("classify Leshy startup invocation for profile-default reload: %w", err)
		}
	} else if oldInvocationID == "" {
		return nil, fmt.Errorf("running Leshy service has no invocation identity")
	}
	binaryFileIdentity, err := m.readStartupFileIdentity(service.BinaryPath)
	if err != nil {
		return nil, fmt.Errorf("identify Leshy executable for profile-default permit: %w", err)
	}
	attemptID, err := NewProfileSwitchID()
	if err != nil {
		return nil, err
	}
	permit := &leshyReloadPermit{
		kind: kind, attemptID: attemptID,
		stateDir: stateDir, journalID: journal.ID, journalPhase: journal.Phase,
		compositionTransitionActive: true, compositionTransitionID: journal.ID,
		compositionIdentity:         compositionPermitIdentity(composition),
		bypassTransitionOperationID: transition.OperationID, bypassTransitionEpoch: transitionEpoch,
		sourceRole: journal.FromDefault, targetMode: wantOwner,
		configuredOwner: wantOwner, desired: clonePersistedDesiredState(durableDesired),
		activationID: activationID, modeGeneration: modeGeneration,
		configPath: configPath, configSHA256: configFileIdentity.SHA256,
		policyFingerprint:  policyFingerprint,
		configFileIdentity: configFileIdentity,
		binaryPath:         service.BinaryPath, binarySHA256: binaryFileIdentity.SHA256,
		binaryFileIdentity: binaryFileIdentity, execStartArgs: append([]string(nil), service.ExecStartArgs...),
		oldInvocationID: oldInvocationID, startupRecovery: startupRecovery,
		expiresAt: time.Now().Add(leshyReloadPermitLifetime),
	}
	permit.marker = *committed.Marker
	permit.marker.ManagedZones = append([]string(nil), committed.Marker.ManagedZones...)
	permit.markerSHA256 = markerSHA256
	if err := m.validateProfileDefaultReloadPermit(ctx, permit); err != nil {
		return nil, fmt.Errorf("validate profile-default permit before publication: %w", err)
	}
	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	if m.leshyReloadPermit != nil && time.Now().Before(m.leshyReloadPermit.expiresAt) {
		return nil, fmt.Errorf("another Leshy startup permit is still active")
	}
	m.leshyReloadPermit = permit
	return permit, nil
}

func (m *Manager) validateProfileDefaultReloadPermit(ctx context.Context, permit *leshyReloadPermit) error {
	if permit == nil || (permit.kind != leshyReloadPermitProfileDefaultForward &&
		permit.kind != leshyReloadPermitProfileDefaultRollback) || time.Now().After(permit.expiresAt) {
		return fmt.Errorf("profile-default permit is missing, expired, or has an invalid direction")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rollback := permit.kind == leshyReloadPermitProfileDefaultRollback
	wantPhase := ProfileSwitchBypassInProgress
	wantOwner := permit.journalID
	if rollback {
		wantPhase = ProfileSwitchRollbackPending
	} else if permit.journalPhase == ProfileSwitchBypassCommitted {
		wantPhase = ProfileSwitchBypassCommitted
	}
	if permit.journalPhase != wantPhase {
		return fmt.Errorf("profile-default permit phase does not match its direction")
	}
	snapshot := m.Snapshot()
	if snapshot.StartupReady == permit.startupRecovery || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return fmt.Errorf("profile-default reload is no longer fenced in managed mode")
	}
	journal, exists, err := ReadProfileSwitchJournal(permit.stateDir)
	if err != nil || !exists || journal.ID != permit.journalID || journal.Phase != permit.journalPhase ||
		journal.Intent != ProfileSwitchIntentSetProfileDefault {
		if err != nil {
			return fmt.Errorf("re-read profile-default journal for permit validation: %w", err)
		}
		return fmt.Errorf("profile-default journal changed during Leshy reload")
	}
	if err := m.validateProfileDefaultJournalIdentity(journal); err != nil {
		return err
	}
	if rollback {
		wantOwner = journal.FromDefault
	} else {
		wantOwner = journal.ToDefault
	}
	store := m.desiredStore
	if store == nil {
		return fmt.Errorf("profile-default permit has no durable desired-state reader")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil || !persistedDesiredStatesEqual(durableDesired, journal.TargetDesired) ||
		!persistedDesiredStatesEqual(durableDesired, journal.PreviousDesired) ||
		!persistedDesiredStatesEqual(durableDesired, permit.desired) {
		if err != nil {
			return fmt.Errorf("re-read profile-default desired state: %w", err)
		}
		return fmt.Errorf("profile-default desired state changed during Leshy reload")
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("re-read strict owner for profile-default permit: %w", err)
	}
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	m.mu.Lock()
	composition := m.compositionTransition
	transition := m.bypassTransition
	transitionEpoch := m.bypassTransitionEpoch
	configuredOwner := m.configuredBypassOwner
	effective := m.effectiveBypassModeLocked()
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	profileDefaults := cloneProfileDefaultsMap(m.profileDefaults)
	var readinessErr error
	if !rollback {
		readinessErr = m.alreadyEnabledTargetReadinessLocked(journal.ToDefault)
	}
	m.mu.Unlock()
	wantFrom, wantTo := "", journal.ToDefault
	if rollback {
		wantFrom, wantTo = journal.ToDefault, journal.FromDefault
	}
	if strictOwner != wantOwner || configuredOwner != wantOwner || effective != wantOwner ||
		activationID != permit.activationID || modeGeneration != permit.modeGeneration ||
		composition.ID != journal.ID || composition.Intent != journal.Intent || composition.Kind != journal.Intent ||
		!compositionPermitIdentitiesEqual(compositionPermitIdentity(composition), permit.compositionIdentity) ||
		!transition.Active || transition.OperationID != permit.bypassTransitionOperationID ||
		transitionEpoch != permit.bypassTransitionEpoch || transition.From != wantFrom || transition.To != wantTo ||
		!persistedDesiredStatesEqual(composition.TargetDesired, durableDesired) || readinessErr != nil {
		if readinessErr != nil {
			return fmt.Errorf("profile-default target readiness changed during Leshy reload: %w", readinessErr)
		}
		return fmt.Errorf("profile-default policy or admission fence changed during Leshy reload")
	}
	preference := journal.ToDefault
	if rollback {
		preference = journal.FromDefault
	}
	configuredPreference := profileDefaults[journal.ToProfile]
	if configuredPreference == "" {
		configuredPreference = config.BypassDirect
	}
	if configuredPreference != preference {
		return fmt.Errorf("in-memory profile-default preference changed during Leshy reload")
	}
	if err := m.verifyProfileDefaultBypassAbsence(ctx, journal); err != nil {
		return fmt.Errorf("selected-route proof changed during profile-default reload: %w", err)
	}
	committed, err := m.LoadCommittedManagedState()
	if err != nil || !committed.Managed || committed.Marker == nil ||
		committed.Marker.ActivationID != permit.activationID || committed.Marker.ModeGeneration != permit.modeGeneration {
		return fmt.Errorf("committed managed activation changed during profile-default reload")
	}
	markerSHA256, err := fileSHA256(m.managedMarkerPath())
	if err != nil || validateStartupAllOffMarker(permit.marker, *committed.Marker, permit.markerSHA256, markerSHA256) != nil {
		return fmt.Errorf("managed marker changed during profile-default reload")
	}
	if err := m.validateStartupLeshyExecutionAndFiles(permit); err != nil {
		return err
	}
	return nil
}

func (m *Manager) validateProfileDefaultJournalIdentity(journal ProfileSwitchJournal) error {
	m.mu.Lock()
	profileKnown := journal.ToProfile == "default"
	if _, exists := m.profileToRoles[journal.ToProfile]; exists {
		profileKnown = true
	}
	role, roleExists := m.roles[journal.ToDefault]
	belongs := roleExists && (journal.ToProfile == "default" || slices.Contains(role.cfg.Profiles, journal.ToProfile))
	m.mu.Unlock()
	if !profileKnown || !belongs || journal.FromProfile != journal.ToProfile {
		return fmt.Errorf("profile-default journal no longer matches a known profile and owner role")
	}
	return nil
}
