package control

import (
	"context"
	"fmt"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

type disconnectAllReservation struct {
	compositionCancel context.CancelFunc
	compositionDone   <-chan struct{}
	roleUpdateCancel  context.CancelFunc
	roleUpdateDone    <-chan struct{}
	request           *ProfileSwitchStopRequest
}

// reserveDisconnectAllStop records the stop before it cancels any in-flight
// policy worker. The caller holds policyMu; waits and cancellation happen after
// it releases that lock.
func (m *Manager) reserveDisconnectAllStop() (disconnectAllReservation, error) {
	var reservation disconnectAllReservation
	m.mu.Lock()
	stateDir := m.stateDir
	transition := m.compositionTransition
	roleUpdate := m.roleConfigUpdate
	previous := m.previousDesiredLocked()
	profile := m.activeProfile
	if profile == "" {
		profile = "default"
	}
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	fromDefault := m.effectiveBypassModeLocked()
	if fromDefault == "" {
		fromDefault = config.BypassDirect
	}
	reservation.compositionCancel = transition.Cancel
	reservation.compositionDone = transition.Done
	reservation.roleUpdateCancel = roleUpdate.Cancel
	reservation.roleUpdateDone = roleUpdate.Done
	m.mu.Unlock()

	if stateDir == "" {
		m.mu.Lock()
		m.disconnectAllPending = true
		m.pendingStopPrevious = &previous
		if transition.Active {
			reservation.compositionCancel = transition.Cancel
			reservation.compositionDone = transition.Done
		}
		if roleUpdate.Active {
			m.roleConfigUpdate.Revoked = true
		}
		m.bumpLocked()
		m.mu.Unlock()
		return reservation, nil
	}
	configuredDefault, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return disconnectAllReservation{}, fmt.Errorf("read configured default owner before reserving DisconnectAll: %w", err)
	}
	if configuredDefault == "" {
		configuredDefault = config.BypassDirect
	}

	if transition.Active {
		journal, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil {
			return disconnectAllReservation{}, err
		}
		if exists && journal.ID != transition.ID {
			return disconnectAllReservation{}, fmt.Errorf("active profile transition %s does not own journal %s", transition.ID, journal.ID)
		}
		if !exists {
			journal = ProfileSwitchJournal{
				Operation: ProfileSwitchOperation, Intent: transition.Intent,
				Schema: ProfileSwitchJournalSchema, Phase: ProfileSwitchPrepared,
				ID: transition.ID, FromProfile: transition.From, ToProfile: transition.To,
				FromDefault: transition.FromDefault, ToDefault: transition.ToDefault,
				ConfiguredDefault: configuredDefault,
				PreviousDesired:   clonePersistedDesiredState(transition.PreviousDesired),
				TargetDesired:     clonePersistedDesiredState(transition.TargetDesired),
			}
		}
		request := journal.StopRequest
		if request == nil {
			requestID, err := NewProfileSwitchID()
			if err != nil {
				return disconnectAllReservation{}, err
			}
			request = &ProfileSwitchStopRequest{
				ID: requestID, SwitchID: journal.ID, ActivationID: activationID,
				ModeGeneration: modeGeneration, Intent: "all_off",
			}
			journal.StopRequest = request
		}
		if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
			return disconnectAllReservation{}, fmt.Errorf("persist DisconnectAll before cancelling profile transition: %w", err)
		}
		reservation.request = request
		m.mu.Lock()
		copy := *request
		m.pendingStopRequest = &copy
		resolvedPrevious := clonePersistedDesiredState(journal.PreviousDesired)
		m.pendingStopPrevious = &resolvedPrevious
		m.disconnectAllPending = true
		m.bumpLocked()
		m.mu.Unlock()
		return reservation, nil
	}

	if roleUpdate.Active {
		// Serialize against the connected update's commit decision. The update
		// worker uses m.mu before marking its commit and takes the same journal
		// mutex for cleanup, so either its terminal record wins first or this
		// StopRequest is durably linked before the worker can commit or clean up.
		m.mu.Lock()
		if !m.roleConfigUpdate.Active {
			m.disconnectAllPending = true
			m.pendingStopPrevious = &previous
			m.bumpLocked()
			m.mu.Unlock()
			return reservation, nil
		}
		currentUpdate := m.roleConfigUpdate
		if currentUpdate.Token != roleUpdate.Token || currentUpdate.Role != roleUpdate.Role ||
			m.stateDir != stateDir || currentUpdate.JournalID != roleUpdate.JournalID {
			m.mu.Unlock()
			return disconnectAllReservation{}, fmt.Errorf("active role configuration update changed while reserving DisconnectAll")
		}
		m.roleConfigUpdateJournalMu.Lock()
		update, exists, err := readRoleConfigUpdateJournal(stateDir)
		if err != nil {
			m.roleConfigUpdateJournalMu.Unlock()
			m.mu.Unlock()
			return disconnectAllReservation{}, err
		}
		if !exists || update.ID == "" || update.ID != currentUpdate.JournalID || update.Role != currentUpdate.Role || update.Token != currentUpdate.Token {
			m.roleConfigUpdateJournalMu.Unlock()
			m.mu.Unlock()
			return disconnectAllReservation{}, fmt.Errorf("active role configuration update has no matching durable undo journal")
		}
		journalID, err := NewProfileSwitchID()
		if err != nil {
			m.roleConfigUpdateJournalMu.Unlock()
			m.mu.Unlock()
			return disconnectAllReservation{}, err
		}
		requestID, err := NewProfileSwitchID()
		if err != nil {
			m.roleConfigUpdateJournalMu.Unlock()
			m.mu.Unlock()
			return disconnectAllReservation{}, err
		}
		target := clonePersistedDesiredState(previous)
		for role := range target.Roles {
			target.Roles[role] = false
		}
		journal := ProfileSwitchJournal{
			Operation: ProfileSwitchOperation, Intent: ProfileSwitchIntentDisconnectAll,
			Schema: ProfileSwitchJournalSchema, Phase: ProfileSwitchPrepared, ID: journalID,
			FromProfile: profile, ToProfile: profile, FromDefault: fromDefault, ToDefault: config.BypassDirect,
			ConfiguredDefault: configuredDefault,
			PreviousDesired:   clonePersistedDesiredState(previous), TargetDesired: target,
			StopRequest: &ProfileSwitchStopRequest{
				ID: requestID, SwitchID: journalID, ActivationID: update.ActivationID,
				ModeGeneration: update.ModeGeneration, Intent: "all_off",
				InterruptedRoleUpdate: &InterruptedRoleUpdate{
					ID: update.ID, Role: update.Role, Token: update.Token,
					ActivationID: update.ActivationID, ModeGeneration: update.ModeGeneration,
				},
			},
		}
		if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
			m.roleConfigUpdateJournalMu.Unlock()
			m.mu.Unlock()
			return disconnectAllReservation{}, fmt.Errorf("persist DisconnectAll before cancelling role configuration update: %w", err)
		}
		reservation.request = journal.StopRequest
		copy := *journal.StopRequest
		m.pendingStopRequest = &copy
		resolvedPrevious := clonePersistedDesiredState(previous)
		m.pendingStopPrevious = &resolvedPrevious
		m.disconnectAllPending = true
		if m.roleConfigUpdate.Active && m.roleConfigUpdate.Token == roleUpdate.Token {
			m.roleConfigUpdate.Revoked = true
		}
		m.bumpLocked()
		m.roleConfigUpdateJournalMu.Unlock()
		m.mu.Unlock()
		return reservation, nil
	}

	if stateDir != "" {
		// A completed worker can leave its durable journal behind after a crash.
		// Attach the stop to that exact record so startup recovery and the route
		// writer resolve its outcome before a new all-off transaction replaces it.
		journal, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil {
			return disconnectAllReservation{}, err
		}
		if exists {
			if journal.Operation == BypassModeOperation {
				return disconnectAllReservation{}, fmt.Errorf("bypass-mode transaction %s must finish route recovery before DisconnectAll", journal.ID)
			}
			if journal.Operation != "" && journal.Operation != ProfileSwitchOperation {
				return disconnectAllReservation{}, fmt.Errorf("profile-switch journal %s has unsupported operation %q", journal.ID, journal.Operation)
			}
			request := journal.StopRequest
			if request != nil {
				if request.SwitchID != journal.ID {
					return disconnectAllReservation{}, fmt.Errorf("DisconnectAll stop request %s names switch %s but the durable journal is %s", request.ID, request.SwitchID, journal.ID)
				}
				copy := *request
				request = &copy
			} else {
				requestID, err := NewProfileSwitchID()
				if err != nil {
					return disconnectAllReservation{}, err
				}
				request = &ProfileSwitchStopRequest{
					ID: requestID, SwitchID: journal.ID, ActivationID: activationID,
					ModeGeneration: modeGeneration, Intent: "all_off",
				}
				journal.StopRequest = request
				if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
					return disconnectAllReservation{}, fmt.Errorf("persist DisconnectAll against the existing profile transaction: %w", err)
				}
			}
			reservation.request = request
			m.mu.Lock()
			copy := *request
			m.pendingStopRequest = &copy
			resolvedPrevious := clonePersistedDesiredState(journal.PreviousDesired)
			m.pendingStopPrevious = &resolvedPrevious
			m.disconnectAllPending = true
			m.bumpLocked()
			m.mu.Unlock()
			return reservation, nil
		}
	}

	m.mu.Lock()
	if m.pendingStopRequest != nil {
		copy := *m.pendingStopRequest
		reservation.request = &copy
	}
	m.disconnectAllPending = true
	if m.pendingStopPrevious == nil {
		resolvedPrevious := clonePersistedDesiredState(previous)
		m.pendingStopPrevious = &resolvedPrevious
	}
	m.bumpLocked()
	m.mu.Unlock()
	return reservation, nil
}

func (m *Manager) recordDisconnectAllStopRequest(switchID string) (*ProfileSwitchStopRequest, error) {
	m.mu.Lock()
	stateDir := m.stateDir
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	m.mu.Unlock()
	if stateDir == "" || switchID == "" {
		return nil, nil
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return nil, err
	}
	if !exists || journal.ID != switchID {
		return nil, nil
	}
	if journal.StopRequest != nil {
		return journal.StopRequest, nil
	}
	requestID, err := NewProfileSwitchID()
	if err != nil {
		return nil, err
	}
	request := &ProfileSwitchStopRequest{
		ID: requestID, SwitchID: journal.ID, ActivationID: activationID,
		ModeGeneration: modeGeneration, Intent: "all_off",
	}
	journal.StopRequest = request
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		return nil, fmt.Errorf("persist DisconnectAll stop request %s: %w", request.ID, err)
	}
	m.mu.Lock()
	copy := *request
	m.pendingStopRequest = &copy
	previous := clonePersistedDesiredState(journal.PreviousDesired)
	m.pendingStopPrevious = &previous
	m.bumpLocked()
	m.mu.Unlock()
	return request, nil
}

func (m *Manager) resolveAndDrainPendingStop(ctx context.Context) (*ProfileSwitchJournal, error) {
	m.mu.Lock()
	stateDir := m.stateDir
	configDir := m.configDir
	bypassPath := m.bypassPath()
	store := m.desiredStore
	selectedRoutes := m.selectedRoutes
	m.mu.Unlock()
	if stateDir == "" {
		return nil, nil
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return nil, err
	}
	if !exists || journal.StopRequest == nil {
		return nil, nil
	}
	requestID := journal.StopRequest.ID
	if update := journal.StopRequest.InterruptedRoleUpdate; update != nil {
		roleUpdate, found, readErr := readRoleConfigUpdateJournal(stateDir)
		if readErr != nil {
			return nil, readErr
		}
		if !found || roleUpdate.ID != update.ID || roleUpdate.Role != update.Role || roleUpdate.Token != update.Token ||
			roleUpdate.ActivationID != update.ActivationID || roleUpdate.ModeGeneration != update.ModeGeneration {
			return nil, fmt.Errorf("stop request %s has no matching durable role-update undo record", requestID)
		}
		if err := m.prepareRoleUpdateForStop(roleUpdate); err != nil {
			return nil, fmt.Errorf("stop request %s cannot prove the interrupted role configuration: %w", requestID, err)
		}
	}
	if err := RecoverProfileSwitchJournal(ctx, stateDir, configDir, bypassPath, store); err != nil {
		return nil, fmt.Errorf("resolve the profile-switch outcome for stop request %s: %w", requestID, err)
	}
	strictMode, err := config.ReadBypassModeStrict(bypassPath)
	if err != nil {
		return nil, fmt.Errorf("read the resolved effective owner for stop request %s: %w", requestID, err)
	}
	if strictMode == "" {
		strictMode = config.BypassDirect
	}
	m.mu.Lock()
	m.bypassMode = strictMode
	m.bypassModeLoaded = true
	m.mu.Unlock()
	journal, exists, err = ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return nil, err
	}
	if !exists || journal.StopRequest == nil {
		return nil, fmt.Errorf("profile-switch journal disappeared while stop request %s was resolving", requestID)
	}
	if journal.BypassHandover != nil && journal.BypassHandover.Outcome != BypassHandoverOutcomeDrainedAllOff {
		if selectedRoutes == nil {
			return nil, fmt.Errorf("stop request %s has route proofs but no selected-route writer", requestID)
		}
		drained, err := selectedRoutes.DrainBypassHandoverForAllOff(ctx)
		if err != nil {
			return nil, fmt.Errorf("drain the exact old-switch route proofs for stop request %s: %w", requestID, err)
		}
		if !drained {
			return nil, fmt.Errorf("old-switch route proofs disappeared before stop request %s was drained", requestID)
		}
		journal, exists, err = ReadProfileSwitchJournal(stateDir)
		if err != nil {
			return nil, err
		}
		if !exists || journal.StopRequest == nil || journal.BypassHandover == nil ||
			journal.BypassHandover.Outcome != BypassHandoverOutcomeDrainedAllOff {
			return nil, fmt.Errorf("stop request %s has no durable all-off proof for its old route handover", requestID)
		}
	}
	if store == nil {
		return nil, fmt.Errorf("stop request %s has no durable desired-state store", requestID)
	}
	durable, err := store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("read resolved desired side for stop request %s: %w", requestID, err)
	}
	previous := clonePersistedDesiredState(journal.PreviousDesired)
	if journal.Intent != ProfileSwitchIntentDisconnectAll {
		switch {
		case persistedDesiredStatesEqual(durable, journal.PreviousDesired):
			previous = clonePersistedDesiredState(journal.PreviousDesired)
		case persistedDesiredStatesEqual(durable, journal.TargetDesired):
			previous = clonePersistedDesiredState(journal.TargetDesired)
		default:
			return nil, fmt.Errorf("stop request %s has no proven source or target desired side", requestID)
		}
	}
	m.mu.Lock()
	m.pendingStopRequest = journal.StopRequest
	m.pendingStopPrevious = &previous
	m.disconnectAllPending = true
	if previous.ActiveProfile != "" {
		m.activeProfile = previous.ActiveProfile
	}
	m.bumpLocked()
	m.mu.Unlock()
	return &journal, nil
}

// validateDirectNoHandoverStopRequestForReplacement permits a pending
// DisconnectAll to move to its successor journal without a bypass drain
// receipt only when the original operation has no route handover to prove and
// both its saved and effective default owners are direct. The successor keeps
// the same StopRequest identity (including any interrupted role-update link)
// and still performs the normal role/resource release proof before finalizing.
func (m *Manager) validateDirectNoHandoverStopRequestForReplacement(
	ctx context.Context,
	journal ProfileSwitchJournal,
) error {
	if journal.Operation != ProfileSwitchOperation || journal.Intent != ProfileSwitchIntentDisconnectAll ||
		journal.BypassHandover != nil || journal.DrainReceipt != nil || journal.CheckpointCleanup != nil {
		return fmt.Errorf("journal is not a direct no-handover DisconnectAll")
	}
	switch journal.Phase {
	case ProfileSwitchPrepared, ProfileSwitchBypassInProgress, ProfileSwitchBypassCommitted, ProfileSwitchDesiredCommitted:
	default:
		return fmt.Errorf("direct no-handover DisconnectAll cannot replace phase %q", journal.Phase)
	}
	if journal.FromDefault != config.BypassDirect || journal.ToDefault != config.BypassDirect ||
		journal.ConfiguredDefault != config.BypassDirect || !desiredStateAllOff(journal.TargetDesired) {
		return fmt.Errorf("direct no-handover DisconnectAll does not carry an all-off direct target")
	}
	request := journal.StopRequest
	if request == nil || request.ID == "" || request.SwitchID != journal.ID || request.Intent != "all_off" {
		return fmt.Errorf("direct no-handover DisconnectAll has no matching all-off StopRequest")
	}
	profile := journal.ToProfile
	if profile == "" {
		profile = journal.FromProfile
	}
	if profile == "" {
		profile = "default"
	}
	targetProfile := journal.TargetDesired.ActiveProfile
	if targetProfile == "" {
		targetProfile = "default"
	}
	if profile != targetProfile {
		return fmt.Errorf("direct no-handover DisconnectAll profile %q differs from its target %q", profile, targetProfile)
	}

	m.mu.Lock()
	stateDir := m.stateDir
	configDir := m.configDir
	store := m.desiredStore
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	effectiveOwner := m.effectiveBypassModeLocked()
	pending := m.pendingStopRequest
	defaults := make(map[string]string, len(m.profileDefaults))
	for name, owner := range m.profileDefaults {
		defaults[name] = owner
	}
	m.mu.Unlock()
	if effectiveOwner != config.BypassDirect {
		return fmt.Errorf("the effective default owner is %q, not direct", effectiveOwner)
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("read the strict owner for direct no-handover recovery: %w", err)
	}
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	if strictOwner != config.BypassDirect {
		return fmt.Errorf("the configured default owner is %q, not direct", strictOwner)
	}
	if configDir == "" {
		return fmt.Errorf("direct no-handover recovery has no profile-default directory")
	}
	persistedDefaults, err := config.ReadProfileDefaults(configDir)
	if err != nil {
		return fmt.Errorf("read profile defaults for direct no-handover recovery: %w", err)
	}
	if !sameStringMap(defaults, persistedDefaults.Profiles) {
		return fmt.Errorf("saved profile defaults changed before direct no-handover recovery")
	}
	savedOwner := persistedDefaults.Profiles[profile]
	if savedOwner == "" {
		savedOwner = config.BypassDirect
	}
	if savedOwner != config.BypassDirect {
		return fmt.Errorf("profile %q saves default owner %q, not direct", profile, savedOwner)
	}
	if request.ActivationID != activationID || request.ModeGeneration != modeGeneration {
		return fmt.Errorf("StopRequest activation or mode generation changed before replacement")
	}
	if pending == nil || pending.ID != request.ID || pending.SwitchID != request.SwitchID ||
		pending.ActivationID != request.ActivationID || pending.ModeGeneration != request.ModeGeneration ||
		pending.Intent != request.Intent || !sameInterruptedRoleUpdateReference(pending.InterruptedRoleUpdate, request.InterruptedRoleUpdate) {
		return fmt.Errorf("StopRequest is not the exact request restored by startup")
	}
	if store == nil {
		return fmt.Errorf("direct no-handover recovery has no durable desired-state store")
	}
	durable, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("read the durable direct all-off target: %w", err)
	}
	if !persistedDesiredStatesEqual(durable, journal.TargetDesired) || !desiredStateAllOff(durable) {
		return fmt.Errorf("the direct all-off target is not the exact durable desired state")
	}
	if request.InterruptedRoleUpdate != nil {
		if stateDir == "" {
			return fmt.Errorf("linked interrupted role update has no durable state directory")
		}
		update, exists, err := readRoleConfigUpdateJournal(stateDir)
		if err != nil {
			return err
		}
		if !exists || !interruptedRoleUpdateMatches(*request.InterruptedRoleUpdate, update) ||
			(update.Phase != roleConfigUpdateRollbackUnknown && update.Phase != roleConfigUpdateRollbackStopped) {
			return fmt.Errorf("StopRequest does not own the current interrupted role-update journal")
		}
		if err := validateRoleUpdateOriginalImages(stateDir, update); err != nil {
			return fmt.Errorf("validate the linked interrupted role-update images: %w", err)
		}
	}
	return nil
}

// validateFreshPreparedStopRequestForReplacement permits replacing only the
// untouched reservation written before an active connected-role update is
// cancelled. A prepared journal without route proof is safe here because this
// path requires the exact linked undo record, unchanged configured owner and
// profile preference, and either durable side of the all-off intent. The
// successor still performs the ordinary selected-route handover and release
// proof; this validator grants no route-write authority.
func (m *Manager) validateFreshPreparedStopRequestForReplacement(
	ctx context.Context,
	journal ProfileSwitchJournal,
) error {
	if journal.Operation != ProfileSwitchOperation || journal.Intent != ProfileSwitchIntentDisconnectAll ||
		journal.Phase != ProfileSwitchPrepared || journal.RolesReleased ||
		journal.BypassHandover != nil || journal.DrainReceipt != nil || journal.CheckpointCleanup != nil {
		return fmt.Errorf("journal is not an untouched prepared DisconnectAll reservation")
	}
	if journal.FromDefault == "" || journal.FromDefault == config.BypassDirect ||
		journal.ToDefault != config.BypassDirect || journal.ConfiguredDefault != journal.FromDefault ||
		!desiredStateAllOff(journal.TargetDesired) {
		return fmt.Errorf("prepared DisconnectAll does not preserve the current owner and all-off target")
	}
	profile := journal.FromProfile
	if profile == "" || journal.ToProfile != profile ||
		journal.PreviousDesired.ActiveProfile != profile || journal.TargetDesired.ActiveProfile != profile {
		return fmt.Errorf("prepared DisconnectAll profile identity is inconsistent")
	}
	request := journal.StopRequest
	if request == nil || request.ID == "" || request.SwitchID != journal.ID || request.Intent != "all_off" ||
		request.InterruptedRoleUpdate == nil {
		return fmt.Errorf("prepared DisconnectAll has no linked role-update StopRequest")
	}
	ref := request.InterruptedRoleUpdate
	if !journal.PreviousDesired.Roles[ref.Role] {
		return fmt.Errorf("prepared DisconnectAll previous intent did not enable the interrupted role")
	}
	if len(journal.TargetDesired.Roles) != len(journal.PreviousDesired.Roles) {
		return fmt.Errorf("prepared DisconnectAll target changed the role inventory")
	}
	for role := range journal.PreviousDesired.Roles {
		if _, ok := journal.TargetDesired.Roles[role]; !ok {
			return fmt.Errorf("prepared DisconnectAll target changed the role inventory")
		}
	}

	m.mu.Lock()
	stateDir := m.stateDir
	configDir := m.configDir
	store := m.desiredStore
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	activeProfile := m.activeProfile
	effectiveOwner := m.effectiveBypassModeLocked()
	pending := m.pendingStopRequest
	var pendingPrevious *PersistedDesiredState
	if m.pendingStopPrevious != nil {
		previous := clonePersistedDesiredState(*m.pendingStopPrevious)
		pendingPrevious = &previous
	}
	defaults := make(map[string]string, len(m.profileDefaults))
	for name, owner := range m.profileDefaults {
		defaults[name] = owner
	}
	m.mu.Unlock()
	if stateDir == "" || store == nil {
		return fmt.Errorf("prepared DisconnectAll has no durable recovery owners")
	}
	if activeProfile != profile || effectiveOwner != journal.FromDefault {
		return fmt.Errorf("prepared DisconnectAll no longer matches the active profile and effective owner")
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("read the strict owner for prepared DisconnectAll recovery: %w", err)
	}
	if strictOwner == "" {
		strictOwner = config.BypassDirect
	}
	if strictOwner != journal.FromDefault {
		return fmt.Errorf("the configured owner changed before prepared DisconnectAll replacement")
	}
	if configDir == "" {
		return fmt.Errorf("prepared DisconnectAll has no profile-default directory")
	}
	persistedDefaults, err := config.ReadProfileDefaults(configDir)
	if err != nil {
		return fmt.Errorf("read saved profile defaults for prepared DisconnectAll: %w", err)
	}
	if !sameStringMap(defaults, persistedDefaults.Profiles) {
		return fmt.Errorf("saved profile defaults changed before prepared DisconnectAll replacement")
	}
	savedOwner := persistedDefaults.Profiles[profile]
	if savedOwner == "" {
		savedOwner = config.BypassDirect
	}
	if savedOwner != journal.ConfiguredDefault {
		return fmt.Errorf("prepared DisconnectAll owner differs from the saved profile preference")
	}
	if request.ActivationID != activationID || request.ModeGeneration != modeGeneration ||
		ref.ActivationID != activationID || ref.ModeGeneration != modeGeneration ||
		pending == nil || pending.ID != request.ID || pending.SwitchID != request.SwitchID ||
		pending.ActivationID != request.ActivationID || pending.ModeGeneration != request.ModeGeneration ||
		pending.Intent != request.Intent ||
		!sameInterruptedRoleUpdateReference(pending.InterruptedRoleUpdate, ref) || pendingPrevious == nil ||
		!persistedDesiredStatesEqual(*pendingPrevious, journal.PreviousDesired) {
		return fmt.Errorf("prepared DisconnectAll is not the exact stop request restored by startup")
	}
	durable, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("read durable state for prepared DisconnectAll: %w", err)
	}
	if !persistedDesiredStatesEqual(durable, journal.PreviousDesired) &&
		!persistedDesiredStatesEqual(durable, journal.TargetDesired) {
		return fmt.Errorf("prepared DisconnectAll durable state matches neither transaction side")
	}
	update, exists, err := readRoleConfigUpdateJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists || !interruptedRoleUpdateMatches(*ref, update) ||
		(update.Phase != roleConfigUpdateRollbackUnknown && update.Phase != roleConfigUpdateRollbackStopped) {
		return fmt.Errorf("prepared DisconnectAll does not own the current interrupted role update")
	}
	if err := validateRoleUpdateOriginalImages(stateDir, update); err != nil {
		return fmt.Errorf("validate the linked interrupted role-update images: %w", err)
	}
	return nil
}

func sameInterruptedRoleUpdateReference(left, right *InterruptedRoleUpdate) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.ID == right.ID && left.Role == right.Role && left.Token == right.Token &&
		left.ActivationID == right.ActivationID && left.ModeGeneration == right.ModeGeneration
}

// LoadPendingStopRequest restores an acknowledged DisconnectAll before any
// persisted desired state can launch a role. Call it after startup authority
// has loaded the committed activation and before RestoreDesiredState.
func (m *Manager) LoadPendingStopRequest() error {
	m.mu.Lock()
	stateDir := m.stateDir
	store := m.desiredStore
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	m.mu.Unlock()
	if stateDir == "" {
		return nil
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists || journal.StopRequest == nil {
		return nil
	}
	request := *journal.StopRequest
	if request.SwitchID != journal.ID {
		return fmt.Errorf("DisconnectAll stop request %s names switch %s but the durable journal is %s", request.ID, request.SwitchID, journal.ID)
	}
	if request.ActivationID != activationID || request.ModeGeneration != modeGeneration {
		return fmt.Errorf("DisconnectAll stop request %s belongs to activation %s generation %d, current activation is %s generation %d",
			request.ID, request.ActivationID, request.ModeGeneration, activationID, modeGeneration)
	}
	if store == nil {
		return fmt.Errorf("DisconnectAll stop request %s cannot resolve durable desired state", request.ID)
	}
	durable, err := store.Load(context.Background())
	if err != nil {
		return fmt.Errorf("load desired state for DisconnectAll stop request %s: %w", request.ID, err)
	}
	previous := clonePersistedDesiredState(journal.PreviousDesired)
	if journal.Intent != ProfileSwitchIntentDisconnectAll {
		switch {
		case persistedDesiredStatesEqual(durable, journal.PreviousDesired):
			previous = clonePersistedDesiredState(journal.PreviousDesired)
		case persistedDesiredStatesEqual(durable, journal.TargetDesired):
			previous = clonePersistedDesiredState(journal.TargetDesired)
		default:
			return fmt.Errorf("DisconnectAll stop request %s cannot prove either side of profile switch %s",
				request.ID, journal.ID)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.managedActivationID != activationID || m.modeGeneration != modeGeneration {
		return fmt.Errorf("managed activation changed while restoring DisconnectAll stop request %s", request.ID)
	}
	m.pendingStopRequest = &request
	m.pendingStopPrevious = &previous
	m.disconnectAllPending = true
	m.bumpLocked()
	return nil
}

// DesiredForStartup preserves the resolved profile identity but suppresses all
// role starts while an acknowledged stop is pending. The durable source/target
// intent remains in the journal until the route writer proves the drain.
func (m *Manager) DesiredForStartup(desired PersistedDesiredState) PersistedDesiredState {
	m.mu.Lock()
	var previous *PersistedDesiredState
	if m.pendingStopPrevious != nil {
		copy := clonePersistedDesiredState(*m.pendingStopPrevious)
		previous = &copy
	}
	m.mu.Unlock()
	if previous == nil {
		return desired
	}
	for role := range previous.Roles {
		previous.Roles[role] = false
	}
	for role := range desired.Roles {
		if _, exists := previous.Roles[role]; !exists {
			previous.Roles[role] = false
		}
	}
	return *previous
}

// PendingStopRequestSnapshot returns a copy of the pending stop identity and
// its saved desired state for startup orchestration in the core command.
func (m *Manager) PendingStopRequestSnapshot() (*ProfileSwitchStopRequest, *PersistedDesiredState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var request *ProfileSwitchStopRequest
	if m.pendingStopRequest != nil {
		copy := *m.pendingStopRequest
		request = &copy
	}
	var previous *PersistedDesiredState
	if m.pendingStopPrevious != nil {
		copy := clonePersistedDesiredState(*m.pendingStopPrevious)
		previous = &copy
	}
	return request, previous
}

func (m *Manager) clearPendingStopRequestLocked() {
	m.pendingStopRequest = nil
	m.pendingStopPrevious = nil
	m.disconnectAllPending = false
	m.bumpLocked()
}
