package control

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
)

type leshyCompositionPermitIdentity struct {
	ID              string
	Kind            string
	Intent          string
	From            string
	To              string
	FromDefault     string
	ToDefault       string
	PreviousDesired PersistedDesiredState
	TargetDesired   PersistedDesiredState
}

type connectAllPromotionProof struct {
	JournalID             string
	Role                  string
	Zone                  string
	Interface             string
	ToadGeneration        uint64
	BypassTransitionID    string
	BypassTransitionEpoch uint64
	ActivationID          string
	ModeGeneration        uint64
	PublicationGeneration uint64
	ConfigSHA256          string
}

type connectAllPromotionPublicationIdentity struct {
	Role                  string
	Zone                  string
	Interface             string
	PublicationGeneration uint64
	ToadGeneration        uint64
}

func (identity connectAllPromotionPublicationIdentity) valid() bool {
	return identity.Role != "" && identity.Zone != "" && identity.Interface != "" &&
		identity.PublicationGeneration != 0 && identity.ToadGeneration != 0
}

func connectAllPromotionPublicationMatches(roleName string, runtime core.RoleRuntime, identity connectAllPromotionPublicationIdentity) bool {
	publication := runtime.Publication
	return identity.valid() && roleName == identity.Role && runtime.ToadGeneration == identity.ToadGeneration &&
		publication.Published && publication.Zone == identity.Zone && publication.Interface == identity.Interface &&
		publication.Generation == identity.PublicationGeneration
}

type bypassTransitionIdentity struct {
	OperationID string
	Epoch       uint64
}

func compositionPermitIdentity(value compositionTransition) leshyCompositionPermitIdentity {
	return leshyCompositionPermitIdentity{
		ID: value.ID, Kind: value.Kind, Intent: value.Intent,
		From: value.From, To: value.To,
		FromDefault: value.FromDefault, ToDefault: value.ToDefault,
		PreviousDesired: clonePersistedDesiredState(value.PreviousDesired),
		TargetDesired:   clonePersistedDesiredState(value.TargetDesired),
	}
}

func compositionPermitIdentitiesEqual(left, right leshyCompositionPermitIdentity) bool {
	return left.ID == right.ID && left.Kind == right.Kind && left.Intent == right.Intent &&
		left.From == right.From && left.To == right.To &&
		left.FromDefault == right.FromDefault && left.ToDefault == right.ToDefault &&
		persistedDesiredStatesEqual(left.PreviousDesired, right.PreviousDesired) &&
		persistedDesiredStatesEqual(left.TargetDesired, right.TargetDesired)
}

// isDirectOwnerConnectRoleJournal accepts the scoped direct-to-owner
// ConnectRole and ConnectAll journals. ConnectAll's exact profile membership
// is checked against the live manager before it can authorize a reload.
func isDirectOwnerConnectRoleJournal(journal ProfileSwitchJournal) bool {
	validIntent := journal.Intent == ProfileSwitchIntentConnectRole || journal.Intent == ProfileSwitchIntentConnectAll
	if journal.Schema < ProfileSwitchJournalSchema ||
		journal.Operation != ProfileSwitchOperation ||
		!validIntent ||
		journal.FromProfile == "" || journal.FromProfile != journal.ToProfile ||
		journal.FromDefault != config.BypassDirect ||
		journal.ToDefault == "" || journal.ToDefault == config.BypassDirect ||
		journal.ConfiguredDefault != journal.ToDefault ||
		journal.BypassHandover != nil || journal.StopRequest != nil || journal.DrainReceipt != nil ||
		!desiredStateAllOff(journal.PreviousDesired) {
		return false
	}
	if !journal.TargetDesired.Roles[journal.ToDefault] {
		return false
	}
	if journal.Intent == ProfileSwitchIntentConnectRole {
		for role, enabled := range journal.TargetDesired.Roles {
			if role != journal.ToDefault && enabled {
				return false
			}
		}
	}
	return journal.TargetDesired.ActiveProfile == journal.FromProfile
}

// directOwnerConnectAllTargetMatches proves that a ConnectAll journal still
// names the exact live membership/default policy for its profile. The journal
// carries the durable target; this comparison prevents it from authorizing
// extra or missing roles after configuration changes.
func (m *Manager) directOwnerConnectAllTargetMatches(journal ProfileSwitchJournal) bool {
	if journal.Intent != ProfileSwitchIntentConnectAll {
		return true
	}
	m.mu.Lock()
	target := m.targetDesiredLocked(journal.ToProfile)
	defaultOwner := m.profileDefaults[journal.ToProfile]
	m.mu.Unlock()
	if defaultOwner == "" {
		defaultOwner = config.BypassDirect
	}
	return defaultOwner == journal.ToDefault && persistedDesiredStatesEqual(target, journal.TargetDesired)
}

// directOwnerConnectRoleFenceMatches applies one encoding to the journal,
// reload permit, and promotion path: the durable journal records "direct",
// while the in-memory fence uses an empty From to mean no VPN owner.
func directOwnerConnectRoleFenceMatches(
	journal ProfileSwitchJournal,
	composition compositionTransition,
	transition bypassTransition,
	transitionEpoch uint64,
	activationID string,
	targetSide bool,
	expected bypassTransitionIdentity,
) bool {
	expectedFrom, expectedTo, ok := directOwnerConnectRoleFenceSides(journal, targetSide)
	if !ok || activationID == "" || transitionEpoch == 0 {
		return false
	}
	if expected.OperationID != "" && transition.OperationID != expected.OperationID {
		return false
	}
	if expected.Epoch != 0 && transitionEpoch != expected.Epoch {
		return false
	}
	return composition.Active && composition.ID == journal.ID && composition.Intent == journal.Intent &&
		composition.Kind == journal.Intent && composition.From == journal.FromProfile && composition.To == journal.ToProfile &&
		composition.FromDefault == journal.FromDefault && composition.ToDefault == journal.ToDefault &&
		persistedDesiredStatesEqual(composition.PreviousDesired, journal.PreviousDesired) &&
		persistedDesiredStatesEqual(composition.TargetDesired, journal.TargetDesired) &&
		transition.Active && transition.OperationID != "" && transition.From == expectedFrom && transition.To == expectedTo &&
		transition.ActivationID == activationID
}

func directOwnerConnectRoleFenceSides(journal ProfileSwitchJournal, targetSide bool) (from, to string, ok bool) {
	if !isDirectOwnerConnectRoleJournal(journal) {
		return "", "", false
	}
	if targetSide {
		return "", journal.ToDefault, true
	}
	return journal.ToDefault, config.BypassDirect, true
}

func directOwnerConnectRoleFenceIdentity(transition bypassTransition, epoch uint64) bypassTransitionIdentity {
	return bypassTransitionIdentity{OperationID: transition.OperationID, Epoch: epoch}
}

// directOwnerConnectRoleTargetMode resolves the recovery side from the exact
// durable desired snapshot. Target intent resumes the owner transition;
// PreviousDesired restores the all-off direct policy.
func directOwnerConnectRoleTargetMode(journal ProfileSwitchJournal, desired PersistedDesiredState) (string, bool, error) {
	if !isDirectOwnerConnectRoleJournal(journal) {
		return "", false, fmt.Errorf("the journal is not a direct-to-owner ConnectRole transaction")
	}
	switch {
	case persistedDesiredStatesEqual(desired, journal.TargetDesired):
		return journal.ToDefault, true, nil
	case persistedDesiredStatesEqual(desired, journal.PreviousDesired):
		return config.BypassDirect, false, nil
	default:
		return "", false, fmt.Errorf("durable desired state matches neither side of the direct-to-owner ConnectRole transaction")
	}
}

func (m *Manager) reloadLeshyForDirectOwnerConnectRole(ctx context.Context, startupRecovery bool) error {
	if m.reloadHook != nil {
		return m.reloadHook(ctx)
	}
	permit, err := m.prepareDirectOwnerConnectRoleReloadPermit(ctx, startupRecovery)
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
	if err := m.validateDirectOwnerConnectRoleReloadPermit(ctx, permit); err != nil {
		return fmt.Errorf("re-prove the direct-to-owner route state after Leshy reload: %w", err)
	}
	return nil
}

func (m *Manager) prepareDirectOwnerConnectRoleReloadPermit(ctx context.Context, startupRecovery bool) (*leshyReloadPermit, error) {
	return m.prepareDirectOwnerConnectReloadPermit(ctx, startupRecovery, nil)
}

func (m *Manager) prepareDirectOwnerConnectAllPromotionReloadPermit(
	ctx context.Context,
	startupRecovery bool,
	publication connectAllPromotionPublicationIdentity,
) (*leshyReloadPermit, error) {
	if !publication.valid() {
		return nil, fmt.Errorf("the ConnectAll promotion permit has no exact prepared publication identity")
	}
	return m.prepareDirectOwnerConnectReloadPermit(ctx, startupRecovery, &publication)
}

func (m *Manager) prepareDirectOwnerConnectReloadPermit(
	ctx context.Context,
	startupRecovery bool,
	promotion *connectAllPromotionPublicationIdentity,
) (*leshyReloadPermit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	snapshot := m.Snapshot()
	if snapshot.StartupReady == startupRecovery || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return nil, fmt.Errorf("a direct-to-owner permit requires managed startup or a live transition with route admission fenced")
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
	compositionNeedsRestart := m.profileCompositionNeedsRestart
	handoverPending := len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0
	managedRoles := make([]string, 0, len(m.managedSelectedRoles))
	for role, managed := range m.managedSelectedRoles {
		if managed {
			managedRoles = append(managedRoles, role)
		}
	}
	m.mu.Unlock()
	if stateDir == "" || activationID == "" || modeGeneration == 0 || selectedRoutes == nil || store == nil {
		return nil, fmt.Errorf("the direct-to-owner permit lacks managed state, desired state or a selected-route writer")
	}
	if configPath == "" {
		configPath = config.DefaultLeshyConfigPath()
	}
	if compositionNeedsRestart || handoverPending {
		return nil, fmt.Errorf("the direct-to-owner permit is blocked by unresolved composition or route recovery")
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return nil, fmt.Errorf("read the direct-to-owner ConnectRole journal: %w", err)
	}
	if !exists || !isDirectOwnerConnectRoleJournal(journal) {
		return nil, fmt.Errorf("the direct-to-owner transition has no matching durable ConnectRole/ConnectAll journal")
	}
	if !m.directOwnerConnectAllTargetMatches(journal) {
		return nil, fmt.Errorf("the ConnectAll journal target no longer matches profile membership and default policy")
	}
	if promotion != nil && (journal.Intent != ProfileSwitchIntentConnectAll ||
		journal.Phase != ProfileSwitchBypassCommitted || journal.ToDefault != promotion.Role) {
		return nil, fmt.Errorf("the ConnectAll promotion publication does not match the bypass_committed journal")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("read durable desired state for the direct-to-owner permit: %w", err)
	}
	durableDesired = clonePersistedDesiredState(durableDesired)
	targetMode, targetSide, err := directOwnerConnectRoleTargetMode(journal, durableDesired)
	if err != nil {
		return nil, err
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return nil, fmt.Errorf("read the configured owner for the direct-to-owner permit: %w", err)
	}
	if strictOwner != journal.ConfiguredDefault {
		return nil, fmt.Errorf("configured owner changed during the direct-to-owner transaction")
	}

	if !composition.Active || composition.ID != journal.ID || composition.Intent != journal.Intent ||
		composition.FromDefault != config.BypassDirect || composition.ToDefault != journal.ToDefault ||
		composition.Kind != journal.Intent || composition.From != journal.FromProfile || composition.To != journal.ToProfile ||
		!persistedDesiredStatesEqual(composition.PreviousDesired, journal.PreviousDesired) ||
		!persistedDesiredStatesEqual(composition.TargetDesired, journal.TargetDesired) {
		return nil, fmt.Errorf("the live composition token does not match the direct-to-owner journal")
	}
	if !directOwnerConnectRoleFenceMatches(journal, composition, transition, transitionEpoch, activationID, targetSide, bypassTransitionIdentity{}) {
		return nil, fmt.Errorf("the bypass admission fence does not match the direct-to-owner recovery side")
	}
	if targetSide && !selectedRoutes.authorityReady.Load() {
		return nil, fmt.Errorf("the selected-route authority has no fresh startup proof for the target owner")
	}

	m.mu.Lock()
	currentDesired := clonePersistedDesiredState(m.desiredStateLocked())
	effectiveMode := m.bypassModeLocked()
	configuredOwner := m.configuredBypassOwner
	compositionNeedsRestart = m.profileCompositionNeedsRestart
	handoverPending = len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0
	var readinessErr error
	if targetSide {
		if composition.StagedRole != "" {
			if promotion == nil {
				readinessErr = m.warmupTargetReadinessLocked(journal.ToDefault, journal.ID)
			} else {
				readinessErr = m.connectAllPromotionTargetReadinessLocked(journal.ToDefault, journal.ID, *promotion)
			}
		} else {
			readinessErr = m.alreadyEnabledTargetReadinessLocked(journal.ToDefault)
		}
	}
	m.mu.Unlock()
	if compositionNeedsRestart || handoverPending || !persistedDesiredStatesEqual(currentDesired, durableDesired) ||
		configuredOwner != journal.ConfiguredDefault || effectiveMode != targetMode || readinessErr != nil {
		if readinessErr != nil {
			return nil, fmt.Errorf("target owner %q is not ready for the scoped reload: %w", journal.ToDefault, readinessErr)
		}
		return nil, fmt.Errorf("in-memory desired/default policy changed during the direct-to-owner transaction")
	}

	currentCommitted, err := m.LoadCommittedManagedState()
	if err != nil || !currentCommitted.Managed || currentCommitted.Marker == nil ||
		currentCommitted.Marker.ActivationID != activationID || currentCommitted.Marker.ModeGeneration != modeGeneration {
		return nil, fmt.Errorf("the committed managed marker changed during the direct-to-owner transaction")
	}
	markerPath := m.managedMarkerPath()
	markerSHA256, err := fileSHA256(markerPath)
	if err != nil {
		return nil, fmt.Errorf("hash the managed marker for the direct-to-owner permit: %w", err)
	}
	sort.Strings(managedRoles)
	if err := selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, activationID, modeGeneration); err != nil {
		return nil, fmt.Errorf("prove there are no old or unadmitted bypass route resources: %w", err)
	}

	configFileIdentity, err := m.readStartupFileIdentity(configPath)
	if err != nil {
		return nil, fmt.Errorf("identify the generated Leshy configuration: %w", err)
	}
	policyFingerprint, err := m.leshyPolicyFingerprintLocked()
	if err != nil {
		return nil, fmt.Errorf("fingerprint the direct-to-owner Leshy policy: %w", err)
	}
	service, err := m.readStartupLeshyServiceIdentity()
	if err != nil {
		return nil, fmt.Errorf("read the Leshy service identity before the direct-to-owner reload: %w", err)
	}
	if service.BinaryPath == "" || service.ConfigPath != configPath {
		return nil, fmt.Errorf("the Leshy service identity does not match the generated direct-to-owner configuration")
	}
	if err := validateStartupLeshyExecStart(service, nil); err != nil {
		return nil, err
	}
	oldInvocationID := service.InvocationID
	if startupRecovery {
		if observer := m.startupLeshyObserver(); observer != nil {
			_, jobType, jobActive, jobErr := m.readStartupLeshyUnitJob()
			if jobErr != nil {
				return nil, fmt.Errorf("read the Leshy unit job before the direct-to-owner startup reload: %w", jobErr)
			}
			oldInvocationID, err = startupRecoveryOldInvocation(service, jobType, jobActive)
		} else {
			oldInvocationID, err = platformStartupRecoveryOldInvocation(service)
		}
		if err != nil {
			return nil, fmt.Errorf("classify the Leshy startup invocation: %w", err)
		}
	} else if oldInvocationID == "" {
		return nil, fmt.Errorf("the running Leshy service has no invocation identity")
	}
	binaryFileIdentity, err := m.readStartupFileIdentity(service.BinaryPath)
	if err != nil {
		return nil, fmt.Errorf("identify the Leshy executable: %w", err)
	}
	attemptID, err := NewProfileSwitchID()
	if err != nil {
		return nil, err
	}
	permitKind := leshyReloadPermitDirectOwnerConnectRole
	if promotion != nil {
		permitKind = leshyReloadPermitDirectOwnerConnectAllPromotion
	}
	permit := &leshyReloadPermit{
		kind: permitKind, attemptID: attemptID,
		stateDir: stateDir, journalID: journal.ID, journalPhase: journal.Phase,
		compositionTransitionActive: true, compositionTransitionID: journal.ID,
		compositionIdentity:         compositionPermitIdentity(composition),
		bypassTransitionOperationID: transition.OperationID, bypassTransitionEpoch: transitionEpoch,
		sourceRole: config.BypassDirect, targetMode: targetMode,
		configuredOwner: journal.ConfiguredDefault, desired: durableDesired,
		activationID: activationID, modeGeneration: modeGeneration,
		configPath: configPath, configSHA256: configFileIdentity.SHA256,
		policyFingerprint:  policyFingerprint,
		configFileIdentity: configFileIdentity,
		binaryPath:         service.BinaryPath, binarySHA256: binaryFileIdentity.SHA256,
		binaryFileIdentity: binaryFileIdentity,
		execStartArgs:      append([]string(nil), service.ExecStartArgs...),
		oldInvocationID:    oldInvocationID, startupRecovery: startupRecovery,
		expiresAt: time.Now().Add(leshyReloadPermitLifetime),
	}
	if promotion != nil {
		permit.publicationRole = promotion.Role
		permit.publicationZone = promotion.Zone
		permit.publicationInterface = promotion.Interface
		permit.publicationGeneration = promotion.PublicationGeneration
		permit.publicationToadGeneration = promotion.ToadGeneration
	}
	permit.marker = *currentCommitted.Marker
	permit.marker.ManagedZones = append([]string(nil), currentCommitted.Marker.ManagedZones...)
	permit.markerSHA256 = markerSHA256
	if promotion == nil {
		if err := m.validateDirectOwnerConnectRoleReloadPermit(ctx, permit); err != nil {
			return nil, fmt.Errorf("validate the direct-to-owner permit before publishing it: %w", err)
		}
	} else if err := m.validateConnectAllPromotionReloadPermit(ctx, permit); err != nil {
		return nil, fmt.Errorf("validate the ConnectAll promotion permit before publishing it: %w", err)
	}

	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	if m.leshyReloadPermit != nil && time.Now().Before(m.leshyReloadPermit.expiresAt) {
		return nil, fmt.Errorf("another Leshy startup permit is still active")
	}
	m.leshyReloadPermit = permit
	return permit, nil
}

func (m *Manager) validateDirectOwnerConnectRoleReloadPermit(ctx context.Context, permit *leshyReloadPermit) error {
	if permit == nil || permit.kind != leshyReloadPermitDirectOwnerConnectRole || time.Now().After(permit.expiresAt) {
		return fmt.Errorf("the direct-to-owner startup permit is missing or expired")
	}
	return m.validateDirectOwnerConnectReloadPermitState(ctx, permit, nil)
}

func (m *Manager) validateDirectOwnerConnectReloadPermitState(
	ctx context.Context,
	permit *leshyReloadPermit,
	promotion *connectAllPromotionPublicationIdentity,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	expectedKind := leshyReloadPermitDirectOwnerConnectRole
	if promotion != nil {
		expectedKind = leshyReloadPermitDirectOwnerConnectAllPromotion
	}
	if permit == nil || permit.kind != expectedKind || time.Now().After(permit.expiresAt) {
		return fmt.Errorf("the direct-to-owner permit is missing, expired, or belongs to another transition phase")
	}
	if promotion != nil && (!promotion.valid() || permit.publicationRole != promotion.Role ||
		permit.publicationZone != promotion.Zone || permit.publicationInterface != promotion.Interface ||
		permit.publicationGeneration != promotion.PublicationGeneration ||
		permit.publicationToadGeneration != promotion.ToadGeneration) {
		return fmt.Errorf("the ConnectAll promotion permit changed its prepared publication identity")
	}
	snapshot := m.Snapshot()
	if snapshot.StartupReady == permit.startupRecovery || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return fmt.Errorf("the direct-to-owner transition is no longer fenced in managed mode")
	}
	journal, exists, err := ReadProfileSwitchJournal(permit.stateDir)
	if err != nil {
		return fmt.Errorf("re-read the direct-to-owner journal: %w", err)
	}
	if !exists || journal.ID != permit.journalID || journal.Phase != permit.journalPhase || !isDirectOwnerConnectRoleJournal(journal) {
		return fmt.Errorf("the direct-to-owner journal changed during Leshy startup")
	}
	if !m.directOwnerConnectAllTargetMatches(journal) {
		return fmt.Errorf("the ConnectAll journal target changed during Leshy startup")
	}
	store := m.desiredStore
	if store == nil {
		return fmt.Errorf("the direct-to-owner permit has no durable desired-state reader")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("re-read durable desired state for the direct-to-owner permit: %w", err)
	}
	durableDesired = clonePersistedDesiredState(durableDesired)
	targetMode, targetSide, err := directOwnerConnectRoleTargetMode(journal, durableDesired)
	if err != nil || targetMode != permit.targetMode || !persistedDesiredStatesEqual(durableDesired, permit.desired) {
		return fmt.Errorf("durable desired state changed during the direct-to-owner transition")
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil || strictOwner != permit.configuredOwner || strictOwner != journal.ConfiguredDefault {
		return fmt.Errorf("configured owner changed during the direct-to-owner transition")
	}

	m.mu.Lock()
	compositionTransition := m.compositionTransition
	composition := compositionPermitIdentity(compositionTransition)
	transition := m.bypassTransition
	transitionEpoch := m.bypassTransitionEpoch
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	stateDir := m.stateDir
	configuredOwner := m.configuredBypassOwner
	effectiveMode := m.bypassModeLocked()
	currentDesired := clonePersistedDesiredState(m.desiredStateLocked())
	compositionNeedsRestart := m.profileCompositionNeedsRestart
	handoverPending := len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0
	var readinessErr error
	if targetSide {
		if m.compositionTransition.StagedRole != "" {
			if promotion == nil {
				readinessErr = m.warmupTargetReadinessLocked(journal.ToDefault, journal.ID)
			} else {
				readinessErr = m.connectAllPromotionTargetReadinessLocked(journal.ToDefault, journal.ID, *promotion)
			}
		} else {
			readinessErr = m.alreadyEnabledTargetReadinessLocked(journal.ToDefault)
		}
	}
	m.mu.Unlock()
	if stateDir != permit.stateDir || !compositionPermitIdentitiesEqual(composition, permit.compositionIdentity) ||
		!directOwnerConnectRoleFenceMatches(journal, compositionTransition, transition, transitionEpoch, activationID, targetSide,
			bypassTransitionIdentity{OperationID: permit.bypassTransitionOperationID, Epoch: permit.bypassTransitionEpoch}) ||
		activationID != permit.activationID ||
		modeGeneration != permit.modeGeneration || configuredOwner != permit.configuredOwner || effectiveMode != permit.targetMode ||
		!persistedDesiredStatesEqual(currentDesired, durableDesired) || compositionNeedsRestart || handoverPending || readinessErr != nil {
		if readinessErr != nil {
			return fmt.Errorf("target owner readiness changed during the direct-to-owner reload: %w", readinessErr)
		}
		return fmt.Errorf("the direct-to-owner composition or bypass fence changed during Leshy startup")
	}

	selectedRoutes := m.selectedRoutes
	if selectedRoutes == nil {
		return fmt.Errorf("the direct-to-owner permit lost its selected-route manager")
	}
	if targetSide && !selectedRoutes.authorityReady.Load() {
		return fmt.Errorf("the selected-route authority lost its fresh proof during the direct-to-owner reload")
	}
	managedRoles := m.managedRoleNames()
	if err := selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, permit.activationID, permit.modeGeneration); err != nil {
		return fmt.Errorf("fresh route proof found old or unadmitted bypass resources: %w", err)
	}
	currentCommitted, err := m.LoadCommittedManagedState()
	if err != nil || !currentCommitted.Managed || currentCommitted.Marker == nil {
		return fmt.Errorf("the committed managed marker is unavailable during the direct-to-owner reload")
	}
	markerSHA256, err := fileSHA256(m.managedMarkerPath())
	if err != nil {
		return fmt.Errorf("re-hash the committed managed marker: %w", err)
	}
	if currentCommitted.Marker.ActivationID != permit.activationID || currentCommitted.Marker.ModeGeneration != permit.modeGeneration ||
		validateStartupAllOffMarker(permit.marker, *currentCommitted.Marker, permit.markerSHA256, markerSHA256) != nil {
		return fmt.Errorf("the managed activation changed during the direct-to-owner reload")
	}
	if err := m.validateStartupLeshyExecutionAndFiles(permit); err != nil {
		return err
	}
	return nil
}

// connectAllPromotionTargetReadinessLocked validates a staged target after its
// fenced publication has been prepared. This is intentionally separate from
// warmupTargetReadinessLocked, which requires the target to remain unpublished
// for the first direct-owner reload.
func (m *Manager) connectAllPromotionTargetReadinessLocked(
	roleName, transitionID string,
	publication connectAllPromotionPublicationIdentity,
) error {
	r, ok := m.roles[roleName]
	if !ok {
		return fmt.Errorf("role %q disappeared during the ConnectAll promotion", roleName)
	}
	if r.profileWarmupID != transitionID || !r.profileWarmupReady {
		return fmt.Errorf("role %q is no longer warm-ready for this ConnectAll promotion", roleName)
	}
	if r.process == nil || !r.stateValid {
		return fmt.Errorf("role %q has no live process during the ConnectAll promotion", roleName)
	}
	productRole, productOK := m.product.Role(roleName)
	if !productOK {
		return fmt.Errorf("role %q has no product state during the ConnectAll promotion", roleName)
	}
	if !productRole.Desired || !productRole.Validation.Healthy || productRole.ToadGeneration == 0 || productRole.Toad.IfIndex <= 0 {
		return fmt.Errorf("role %q lost validated runtime readiness during the ConnectAll promotion", roleName)
	}
	if !connectAllPromotionPublicationMatches(roleName, productRole, publication) {
		return fmt.Errorf("role %q no longer matches the prepared ConnectAll publication identity", roleName)
	}
	return nil
}

func (m *Manager) promoteDirectOwnerConnectAllRole(ctx context.Context, journalID, roleName string, startupRecovery bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	stateDir := m.stateDir
	driver := m.recoveryDriver
	selectedRoutes := m.selectedRoutes
	composition := m.compositionTransition
	transition := m.bypassTransition
	transitionEpoch := m.bypassTransitionEpoch
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	startupJournalID := m.startupConnectRoleJournalID
	role, roleExists := m.roles[roleName]
	m.mu.Unlock()
	if stateDir == "" || driver == nil || selectedRoutes == nil || !roleExists || role == nil || role.cfg == nil {
		return fmt.Errorf("ConnectAll promotion lacks its managed journal, route driver, selected-route writer, or target role")
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return fmt.Errorf("read ConnectAll journal before zone promotion: %w", err)
	}
	if !exists || journal.ID != journalID || journal.Phase != ProfileSwitchBypassCommitted ||
		journal.Intent != ProfileSwitchIntentConnectAll || journal.ToDefault != roleName ||
		!isDirectOwnerConnectRoleJournal(journal) || !m.directOwnerConnectAllTargetMatches(journal) {
		return fmt.Errorf("the ConnectAll journal does not authorize promotion of role %q at bypass_committed", roleName)
	}
	if startupRecovery {
		m.mu.Lock()
		startupFenceMatches := startupJournalID == journalID && m.startupDirectOwnerConnectRoleFenceMatchesLocked(journal)
		m.mu.Unlock()
		if !startupFenceMatches {
			return fmt.Errorf("the startup ConnectAll fence changed before zone promotion")
		}
	} else if !directOwnerConnectRoleFenceMatches(
		journal, composition, transition, transitionEpoch, activationID, true, bypassTransitionIdentity{},
	) || composition.StagedRole != roleName {
		return fmt.Errorf("the live ConnectAll composition token does not own target role %q", roleName)
	}
	promotionFenceIdentity := directOwnerConnectRoleFenceIdentity(transition, transitionEpoch)

	// Close selected-route admission before any ordinary zone file is published.
	// The bypassTransition remains active as a separate fence for the synthetic
	// catch-all zone.
	if _, _, err := selectedRoutes.Freeze(ctx, roleName); err != nil {
		return fmt.Errorf("freeze selected-route admission before ConnectAll promotion: %w", err)
	}
	if err := driver.ObserveRoutes(ctx, roleName); err != nil {
		return fmt.Errorf("observe target route ownership before ConnectAll promotion: %w", err)
	}
	if err := driver.ApplyEndpoint(ctx, roleName); err != nil {
		return fmt.Errorf("apply target endpoint policy before ConnectAll promotion: %w", err)
	}
	_, publicationGeneration, err := selectedRoutes.Freeze(ctx, roleName)
	if err != nil {
		return fmt.Errorf("reconfirm the selected-route fence before ConnectAll publication: %w", err)
	}
	if err := driver.Publish(ctx, roleName); err != nil {
		return fmt.Errorf("publish the target zone under the ConnectAll admission fence: %w", err)
	}
	zone := role.cfg.EffectiveEndpointPolicy().Zone
	productRole, productOK := m.product.Role(roleName)
	publication := connectAllPromotionPublicationIdentity{
		Role: roleName, Zone: zone, Interface: productRole.Publication.Interface,
		PublicationGeneration: publicationGeneration, ToadGeneration: productRole.ToadGeneration,
	}
	if !productOK || !connectAllPromotionPublicationMatches(roleName, productRole, publication) {
		return fmt.Errorf("the ConnectAll target has no exact prepared publication identity")
	}
	if err := m.reloadLeshyForDirectOwnerConnectAllPromotion(
		ctx, journalID, publication, startupRecovery,
	); err != nil {
		return fmt.Errorf("reload Leshy for the scoped ConnectAll zone promotion: %w", err)
	}
	if err := driver.ObserveRestoration(ctx, roleName); err != nil {
		return fmt.Errorf("prove target route restoration after ConnectAll promotion reload: %w", err)
	}
	managedRoles := m.managedRoleNames()
	m.mu.Lock()
	currentActivationID := m.managedActivationID
	currentModeGeneration := m.modeGeneration
	m.mu.Unlock()
	if currentActivationID != activationID || currentModeGeneration != modeGeneration {
		return fmt.Errorf("the ConnectAll activation changed during promotion")
	}
	if err := selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("fresh route proof found bypass resources before ConnectAll admission: %w", err)
	}
	frozen, currentGeneration := selectedRoutes.publicationFence(roleName)
	if !frozen || currentGeneration != publication.PublicationGeneration {
		return fmt.Errorf("the target selected-route admission fence or generation changed during ConnectAll promotion")
	}
	if err := m.validateConnectAllPromotionPublication(journal, publication); err != nil {
		return err
	}
	configSHA256, err := fileSHA256(m.connectAllPromotionConfigPath())
	if err != nil {
		return fmt.Errorf("hash the promoted Leshy configuration for the ConnectAll proof: %w", err)
	}
	proof := &connectAllPromotionProof{
		JournalID: journalID, Role: roleName, Zone: publication.Zone, Interface: publication.Interface,
		ToadGeneration:     publication.ToadGeneration,
		BypassTransitionID: promotionFenceIdentity.OperationID, BypassTransitionEpoch: promotionFenceIdentity.Epoch,
		ActivationID: activationID, ModeGeneration: modeGeneration,
		PublicationGeneration: publication.PublicationGeneration,
		ConfigSHA256:          fmt.Sprintf("%x", configSHA256),
	}

	m.mu.Lock()
	if !directOwnerConnectRoleFenceMatches(
		journal, m.compositionTransition, m.bypassTransition, m.bypassTransitionEpoch, activationID, true, promotionFenceIdentity,
	) ||
		m.managedActivationID != activationID || m.modeGeneration != modeGeneration {
		m.mu.Unlock()
		return fmt.Errorf("the ConnectAll fence changed after zone publication and route proof")
	}
	if !startupRecovery {
		current, ok := m.roles[roleName]
		if !ok || current.profileWarmupID != journalID || !current.profileWarmupReady {
			m.mu.Unlock()
			return fmt.Errorf("the staged ConnectAll target changed before promotion proof commit")
		}
		current.profileWarmupID = ""
		current.profileWarmupReady = false
		m.roles[roleName] = current
	}
	m.connectAllPromotionProof = proof
	m.product.SetRecovery(roleName, core.RecoveryState{}, core.RoleReady, "ConnectAll promotion proven")
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}

func (m *Manager) connectAllPromotionConfigPath() string {
	m.mu.Lock()
	path := m.leshyConfigPath
	m.mu.Unlock()
	if path == "" {
		path = config.DefaultLeshyConfigPath()
	}
	return path
}

func (m *Manager) validateConnectAllPromotionPublication(
	journal ProfileSwitchJournal,
	publication connectAllPromotionPublicationIdentity,
) error {
	if journal.Intent != ProfileSwitchIntentConnectAll || journal.Phase != ProfileSwitchBypassCommitted ||
		journal.ToDefault != publication.Role || !publication.valid() {
		return fmt.Errorf("the ConnectAll publication proof has an invalid journal or generation")
	}
	productRole, ok := m.product.Role(publication.Role)
	if !ok || !connectAllPromotionPublicationMatches(publication.Role, productRole, publication) {
		return fmt.Errorf("the target role publication does not match the ConnectAll journal and selected-route generation")
	}
	policy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return fmt.Errorf("capture the committed Leshy routing snapshot for ConnectAll promotion: %w", err)
	}
	if policy.RoleZones[publication.Role] != publication.Zone {
		return fmt.Errorf("the target role's committed Leshy zone changed during ConnectAll promotion")
	}
	expectedConfig, renderedZones, err := m.renderLeshyConfigWithZones(policy)
	if err != nil {
		return fmt.Errorf("render the committed Leshy routing snapshot for ConnectAll promotion: %w", err)
	}
	configPath := m.connectAllPromotionConfigPath()
	actualConfig, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("read generated Leshy config for ConnectAll promotion: %w", err)
	}
	if err := validateConnectAllPromotionConfigSnapshot(
		actualConfig, expectedConfig, renderedZones, publication.Role, publication.Zone, policy.PublicationDir,
	); err != nil {
		return err
	}
	if m.selectedRoutes == nil {
		return fmt.Errorf("the ConnectAll publication proof lost its selected-route manager")
	}
	frozen, currentGeneration := m.selectedRoutes.publicationFence(publication.Role)
	if !frozen || currentGeneration != publication.PublicationGeneration {
		return fmt.Errorf("the target selected-route role is not frozen at its publication generation")
	}
	return nil
}

func validateConnectAllPromotionConfigSnapshot(
	actualConfig, expectedConfig []byte,
	renderedZones []config.LeshyZoneSpec,
	roleName, roleZone, publicationDir string,
) error {
	if !bytes.Equal(actualConfig, expectedConfig) {
		return fmt.Errorf("generated Leshy config does not match the current committed routing render")
	}
	if roleName == "" || roleZone == "" || roleZone == config.BypassList || publicationDir == "" {
		return fmt.Errorf("the ConnectAll routing snapshot has an invalid role, zone, or publication directory")
	}
	wantTarget := config.RoleZoneTarget(publicationDir, roleName)
	bypassCount := 0
	roleZoneCount := 0
	for _, candidate := range renderedZones {
		if candidate.Name == config.BypassList {
			bypassCount++
			if candidate.RouteTarget != wantTarget {
				return fmt.Errorf("the generated bypass zone targets %q, want the ConnectAll role publication %q", candidate.RouteTarget, wantTarget)
			}
			hasCatchAll := false
			for _, pattern := range candidate.Patterns {
				if pattern == ".*" {
					hasCatchAll = true
					break
				}
			}
			if !hasCatchAll {
				return fmt.Errorf("the generated bypass zone does not contain the catch-all pattern")
			}
		}
		if candidate.Name != roleZone {
			continue
		}
		// BuildLeshyZonesForRoles retains an empty role spec in its intermediate
		// list, but RenderLeshyConfig omits it because Leshy rejects empty zones.
		// Such a spec does not represent a zone in the checked generated bytes.
		if len(candidate.Domains)+len(candidate.Patterns)+len(candidate.StaticRoutes) == 0 {
			continue
		}
		roleZoneCount++
		if candidate.RouteTarget != wantTarget {
			return fmt.Errorf("the generated role zone targets %q, want the ConnectAll role publication %q", candidate.RouteTarget, wantTarget)
		}
	}
	if bypassCount != 1 {
		return fmt.Errorf("the checked ConnectAll render contains %d bypass zones, want exactly one", bypassCount)
	}
	if roleZoneCount > 1 {
		return fmt.Errorf("the checked ConnectAll render contains %d target role zones, want at most one", roleZoneCount)
	}
	return nil
}

func (m *Manager) verifyConnectAllPromotionProof(ctx context.Context, journal ProfileSwitchJournal) error {
	m.mu.Lock()
	proof := m.connectAllPromotionProof
	driver := m.recoveryDriver
	selectedRoutes := m.selectedRoutes
	m.mu.Unlock()
	if proof == nil || proof.JournalID != journal.ID || proof.Role != journal.ToDefault ||
		proof.Zone == "" || proof.Interface == "" || proof.BypassTransitionID == "" || proof.BypassTransitionEpoch == 0 ||
		proof.ToadGeneration == 0 || proof.ActivationID == "" || proof.ModeGeneration == 0 || proof.PublicationGeneration == 0 {
		return fmt.Errorf("the direct-owner ConnectAll journal has no exact promotion proof")
	}
	if journal.Intent != ProfileSwitchIntentConnectAll || journal.ToDefault != proof.Role ||
		(journal.Phase != ProfileSwitchBypassCommitted && journal.Phase != ProfileSwitchDesiredCommitted) ||
		driver == nil || selectedRoutes == nil {
		return fmt.Errorf("the ConnectAll promotion proof no longer matches the durable operation")
	}
	if err := driver.ObserveRestoration(ctx, proof.Role); err != nil {
		return fmt.Errorf("fresh route observation before ConnectAll journal removal: %w", err)
	}
	managedRoles := m.managedRoleNames()
	if err := selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, proof.ActivationID, proof.ModeGeneration); err != nil {
		return fmt.Errorf("fresh bypass route proof before ConnectAll journal removal: %w", err)
	}
	if err := m.validateConnectAllPromotionPublication(journal, connectAllPromotionPublicationIdentity{
		Role: proof.Role, Zone: proof.Zone, Interface: proof.Interface,
		PublicationGeneration: proof.PublicationGeneration, ToadGeneration: proof.ToadGeneration,
	}); err != nil {
		return err
	}
	configSHA256, err := fileSHA256(m.connectAllPromotionConfigPath())
	if err != nil || fmt.Sprintf("%x", configSHA256) != proof.ConfigSHA256 {
		return fmt.Errorf("the generated Leshy config changed after ConnectAll promotion proof")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.managedActivationID != proof.ActivationID || m.modeGeneration != proof.ModeGeneration ||
		!directOwnerConnectRoleFenceMatches(
			journal, m.compositionTransition, m.bypassTransition, m.bypassTransitionEpoch, proof.ActivationID, true,
			bypassTransitionIdentity{OperationID: proof.BypassTransitionID, Epoch: proof.BypassTransitionEpoch},
		) {
		return fmt.Errorf("the ConnectAll proof lost its activation, composition, or bypass fence")
	}
	return nil
}

func (m *Manager) reloadLeshyForDirectOwnerConnectAllPromotion(
	ctx context.Context,
	journalID string,
	publication connectAllPromotionPublicationIdentity,
	startupRecovery bool,
) error {
	if m.reloadHook != nil {
		return m.reloadHook(ctx)
	}
	permit, err := m.prepareDirectOwnerConnectAllPromotionReloadPermit(ctx, startupRecovery, publication)
	if err != nil {
		return err
	}
	defer m.revokeLeshyReloadPermit(permit.attemptID)
	if permit.journalID != journalID || permit.journalPhase != ProfileSwitchBypassCommitted ||
		permit.publicationRole != publication.Role || permit.publicationZone != publication.Zone ||
		permit.publicationInterface != publication.Interface ||
		permit.publicationGeneration != publication.PublicationGeneration ||
		permit.publicationToadGeneration != publication.ToadGeneration {
		return fmt.Errorf("the promotion permit is not bound to the committed ConnectAll journal and publication")
	}
	if err := m.validateConnectAllPromotionReloadPermit(ctx, permit); err != nil {
		return fmt.Errorf("validate the scoped ConnectAll promotion permit before reload: %w", err)
	}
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
	if err := m.validateConnectAllPromotionReloadPermit(ctx, permit); err != nil {
		return fmt.Errorf("re-prove the ConnectAll promotion permit after Leshy reload: %w", err)
	}
	return nil
}

func (m *Manager) validateConnectAllPromotionReloadPermit(ctx context.Context, permit *leshyReloadPermit) error {
	if permit == nil || permit.kind != leshyReloadPermitDirectOwnerConnectAllPromotion ||
		permit.journalPhase != ProfileSwitchBypassCommitted {
		return fmt.Errorf("the ConnectAll promotion permit is missing or malformed")
	}
	publication := connectAllPromotionPublicationIdentity{
		Role: permit.publicationRole, Zone: permit.publicationZone, Interface: permit.publicationInterface,
		PublicationGeneration: permit.publicationGeneration, ToadGeneration: permit.publicationToadGeneration,
	}
	if !publication.valid() {
		return fmt.Errorf("the ConnectAll promotion permit has no exact prepared publication identity")
	}
	if err := m.validateDirectOwnerConnectReloadPermitState(ctx, permit, &publication); err != nil {
		return err
	}
	journal, exists, err := ReadProfileSwitchJournal(permit.stateDir)
	if err != nil || !exists || journal.ID != permit.journalID ||
		journal.Phase != ProfileSwitchBypassCommitted || journal.Intent != ProfileSwitchIntentConnectAll ||
		journal.ToDefault != publication.Role {
		if err != nil {
			return fmt.Errorf("re-read the ConnectAll promotion journal: %w", err)
		}
		return fmt.Errorf("the ConnectAll promotion journal changed or advanced during Leshy reload")
	}
	if !m.directOwnerConnectAllTargetMatches(journal) {
		return fmt.Errorf("the ConnectAll target changed during Leshy promotion reload")
	}
	return m.validateConnectAllPromotionPublication(journal, publication)
}

func (m *Manager) failPendingDirectOwnerConnectTransition(cause error) error {
	if cause == nil {
		cause = fmt.Errorf("the scoped Leshy reload did not complete")
	}
	m.mu.Lock()
	operationID := m.compositionTransition.ID
	m.quarantinePolicyAuthorityLocked(policyAuthorityProfileSwitch, operationID,
		"the direct-to-owner ConnectRole/ConnectAll remains fenced after an unproved Leshy reload: "+cause.Error())
	m.bumpLocked()
	m.mu.Unlock()
	return fmt.Errorf("direct-to-owner ConnectRole/ConnectAll %s remains pending under its admission fence: %w", operationID, cause)
}

func (m *Manager) restorePendingDirectOwnerConnectRole(state committedManagedState) error {
	m.mu.Lock()
	stateDir := m.stateDir
	store := m.desiredStore
	m.mu.Unlock()
	if stateDir == "" {
		return nil
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return fmt.Errorf("read a pending direct-to-owner ConnectRole during startup: %w", err)
	}
	if !exists || !isDirectOwnerConnectRoleJournal(journal) {
		return nil
	}
	if !m.directOwnerConnectAllTargetMatches(journal) {
		return fmt.Errorf("the pending ConnectAll target no longer matches profile membership and default policy")
	}
	if !state.Managed || state.Marker == nil || store == nil {
		return fmt.Errorf("the pending direct-to-owner ConnectRole has no committed managed state or desired-state store")
	}
	strictOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil || strictOwner != journal.ConfiguredDefault {
		return fmt.Errorf("the pending direct-to-owner ConnectRole configured owner is not proven")
	}
	durableDesired, err := store.Load(context.Background())
	if err != nil {
		return fmt.Errorf("load the pending direct-to-owner desired side: %w", err)
	}
	_, targetSide, err := directOwnerConnectRoleTargetMode(journal, durableDesired)
	if err != nil {
		return err
	}
	expectedFrom, expectedTo, validFenceSide := directOwnerConnectRoleFenceSides(journal, targetSide)
	if !validFenceSide {
		return fmt.Errorf("the pending direct-to-owner journal has an invalid bypass transition side")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.compositionTransition.Active || m.bypassTransition.Active {
		return fmt.Errorf("another composition or bypass transition already owns startup recovery")
	}
	if m.managedActivationID != "" && m.managedActivationID != state.Marker.ActivationID {
		return fmt.Errorf("the pending direct-to-owner journal belongs to another managed activation")
	}
	m.bypassTransitionEpoch++
	if m.bypassTransitionEpoch == 0 {
		m.bypassTransitionEpoch++
	}
	m.bypassTransition = bypassTransition{
		Active: true, From: expectedFrom, To: expectedTo,
		OperationID: journal.ID, ActivationID: state.Marker.ActivationID,
	}
	m.compositionTransition = compositionTransition{
		Active: true, Kind: journal.Intent, ID: journal.ID,
		From: journal.FromProfile, To: journal.ToProfile,
		FromDefault: journal.FromDefault, ToDefault: journal.ToDefault,
		Intent:          journal.Intent,
		PreviousDesired: clonePersistedDesiredState(journal.PreviousDesired),
		TargetDesired:   clonePersistedDesiredState(journal.TargetDesired),
	}
	m.configuredBypassOwner = journal.ConfiguredDefault
	m.startupConnectRoleJournalID = journal.ID
	m.bumpLocked()
	return nil
}

func (m *Manager) CompleteStartupDirectOwnerConnectRole(ctx context.Context) ([]string, error) {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()

	m.mu.Lock()
	stateDir := m.stateDir
	startupJournalID := m.startupConnectRoleJournalID
	selectedRoutes := m.selectedRoutes
	managedActivationID := m.managedActivationID
	m.mu.Unlock()
	if stateDir == "" || startupJournalID == "" {
		return nil, nil
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return nil, fmt.Errorf("read the pending direct-to-owner journal after target readiness: %w", err)
	}
	if !exists || journal.ID != startupJournalID || !isDirectOwnerConnectRoleJournal(journal) {
		return nil, fmt.Errorf("the pending direct-to-owner journal changed before startup completion")
	}
	managedConnectAll := journal.Intent == ProfileSwitchIntentConnectAll && selectedRoutes != nil && managedActivationID != ""
	store := m.desiredStore
	if store == nil {
		return nil, fmt.Errorf("the pending direct-to-owner startup has no desired-state reader")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return nil, err
	}
	targetMode, targetSide, err := directOwnerConnectRoleTargetMode(journal, durableDesired)
	if err != nil {
		return nil, err
	}
	if !m.directOwnerConnectAllTargetMatches(journal) {
		return nil, fmt.Errorf("the ConnectAll target no longer matches profile membership and default policy")
	}
	if !targetSide || targetMode != journal.ToDefault {
		return nil, fmt.Errorf("the rollback side of the pending direct-to-owner journal was not completed by startup drain")
	}
	readinessDeadline := time.Now().Add(m.switchReadinessDeadline())
	if err := m.waitForTargetReadiness(ctx, readinessDeadline, func() error {
		if !m.startupDirectOwnerConnectRoleFenceMatchesLocked(journal) {
			return fmt.Errorf("the direct-to-owner startup fence changed before target readiness")
		}
		role, ok := m.roles[journal.ToDefault]
		if !ok || !role.enabled || role.process == nil || !role.stateValid {
			return fmt.Errorf("the target owner has no live ready Toad process")
		}
		return m.alreadyEnabledTargetReadinessLocked(journal.ToDefault)
	}); err != nil {
		return nil, m.failPendingDirectOwnerConnectTransition(fmt.Errorf("wait for the target owner readiness: %w", err))
	}
	if managedConnectAll {
		switch journal.Phase {
		case ProfileSwitchBypassInProgress:
			if err := m.reloadLeshyForDirectOwnerConnectRole(ctx, true); err != nil {
				return nil, m.failPendingDirectOwnerConnectTransition(err)
			}
			if err := MarkProfileSwitchPhase(stateDir, journal.ID, ProfileSwitchBypassCommitted); err != nil {
				return nil, m.failPendingDirectOwnerConnectTransition(fmt.Errorf("persist the completed owner reload before ConnectAll promotion: %w", err))
			}
			journal.Phase = ProfileSwitchBypassCommitted
			current, currentExists, readErr := ReadProfileSwitchJournal(stateDir)
			if readErr != nil || !currentExists || current.ID != journal.ID || current.Phase != ProfileSwitchBypassCommitted ||
				current.Intent != ProfileSwitchIntentConnectAll || current.ToDefault != journal.ToDefault {
				if readErr != nil {
					return nil, m.failPendingDirectOwnerConnectTransition(fmt.Errorf("re-read the committed ConnectAll journal before promotion: %w", readErr))
				}
				return nil, m.failPendingDirectOwnerConnectTransition(fmt.Errorf("the ConnectAll journal changed after the owner reload"))
			}
			journal = current
		case ProfileSwitchBypassCommitted:
			// Crash replay starts at the durable owner-committed phase. Repeating
			// the first reload would consume the promotion's separate permit.
		default:
			return nil, m.failPendingDirectOwnerConnectTransition(fmt.Errorf("startup ConnectAll has unsupported journal phase %q", journal.Phase))
		}
	} else if err := m.reloadLeshyForDirectOwnerConnectRole(ctx, true); err != nil {
		return nil, m.failPendingDirectOwnerConnectTransition(err)
	}
	m.mu.Lock()
	validatedPolicy := m.desiredDefaultPolicyProofStateLocked()
	m.mu.Unlock()
	if err := m.validateDesiredDefaultPolicyDuringStartupConnectRoleLocked(ctx, journal.ID); err != nil {
		return nil, fmt.Errorf("validate desired/default policy under the direct-to-owner startup fence: %w", err)
	}
	if !m.directOwnerConnectAllTargetMatches(journal) {
		return nil, fmt.Errorf("the ConnectAll target changed before journal completion")
	}
	if managedConnectAll {
		if err := m.promoteDirectOwnerConnectAllRole(ctx, journal.ID, journal.ToDefault, true); err != nil {
			return nil, m.failPendingDirectOwnerConnectTransition(err)
		}
		if err := m.verifyConnectAllPromotionProof(ctx, journal); err != nil {
			return nil, m.failPendingDirectOwnerConnectTransition(err)
		}
	}
	m.mu.Lock()
	composition := m.compositionTransition
	transition := m.bypassTransition
	if !m.startupDirectOwnerConnectRoleFenceMatchesLocked(journal) ||
		m.desiredDefaultPolicyProofStateLocked() != validatedPolicy ||
		!composition.Active || !transition.Active {
		m.mu.Unlock()
		return nil, fmt.Errorf("the direct-to-owner startup fence changed after Leshy verification")
	}
	currentJournal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || currentJournal.ID != journal.ID || currentJournal.Phase != journal.Phase ||
		!isDirectOwnerConnectRoleJournal(currentJournal) ||
		!persistedDesiredStatesEqual(currentJournal.PreviousDesired, journal.PreviousDesired) ||
		!persistedDesiredStatesEqual(currentJournal.TargetDesired, journal.TargetDesired) {
		m.mu.Unlock()
		if err != nil {
			return nil, fmt.Errorf("re-read the proven direct-to-owner startup journal: %w", err)
		}
		return nil, fmt.Errorf("the direct-to-owner startup journal changed after Leshy verification")
	}
	if err := RemoveProfileSwitchJournal(stateDir); err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("remove the proven direct-to-owner startup journal: %w", err)
	}
	var deferredRoles []string
	if journal.Intent == ProfileSwitchIntentConnectAll {
		for role, enabled := range journal.TargetDesired.Roles {
			if enabled && role != journal.ToDefault {
				deferredRoles = append(deferredRoles, role)
			}
		}
		sort.Strings(deferredRoles)
	}
	m.startupConnectRoleJournalID = ""
	m.compositionTransition = compositionTransition{}
	m.clearBypassTransitionLocked()
	m.desiredDefaultPolicyRequired = true
	m.desiredDefaultPolicyProven = true
	m.desiredDefaultPolicyProofState = validatedPolicy
	m.connectAllPromotionProof = nil
	m.bumpLocked()
	m.mu.Unlock()
	if managedConnectAll {
		selectedRoutes.OpenPublication(journal.ToDefault)
	}
	return deferredRoles, nil
}

func (m *Manager) startupDirectOwnerConnectRoleFenceMatchesLocked(journal ProfileSwitchJournal) bool {
	return m.startupConnectRoleJournalID == journal.ID &&
		directOwnerConnectRoleFenceMatches(
			journal, m.compositionTransition, m.bypassTransition, m.bypassTransitionEpoch, m.managedActivationID, true,
			bypassTransitionIdentity{OperationID: journal.ID},
		) &&
		m.bypassTransitionEpoch != 0 && !m.profileCompositionNeedsRestart &&
		m.configuredBypassOwner == journal.ConfiguredDefault && m.effectiveBypassModeLocked() == journal.ToDefault
}

// pendingStartupDirectOwnerConnectRoleTarget recognizes only the exact target
// side restored by StartupManagedAuthority. It is called under policyMu before
// RestoreDesiredState mutates the manager, so a stale journal, desired snapshot,
// managed marker, or bypass fence cannot authorize target startup.
func (m *Manager) pendingStartupDirectOwnerConnectRoleTarget(ctx context.Context, desired PersistedDesiredState) (ProfileSwitchJournal, bool, error) {
	m.mu.Lock()
	stateDir := m.stateDir
	journalID := m.startupConnectRoleJournalID
	store := m.desiredStore
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	selectedRoutes := m.selectedRoutes
	managedRoles := make([]string, 0, len(m.managedSelectedRoles))
	for role, managed := range m.managedSelectedRoles {
		if managed {
			managedRoles = append(managedRoles, role)
		}
	}
	m.mu.Unlock()
	if journalID == "" {
		return ProfileSwitchJournal{}, false, nil
	}
	if stateDir == "" || store == nil || activationID == "" || modeGeneration == 0 || selectedRoutes == nil {
		return ProfileSwitchJournal{}, false, fmt.Errorf("the pending direct-to-owner startup lacks committed managed state")
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return ProfileSwitchJournal{}, false, fmt.Errorf("read the pending direct-to-owner startup journal: %w", err)
	}
	if !exists || journal.ID != journalID || !isDirectOwnerConnectRoleJournal(journal) {
		return ProfileSwitchJournal{}, false, fmt.Errorf("the pending direct-to-owner startup journal changed before target restore")
	}
	if !m.directOwnerConnectAllTargetMatches(journal) {
		return ProfileSwitchJournal{}, false, fmt.Errorf("the pending ConnectAll target no longer matches profile membership and default policy")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return ProfileSwitchJournal{}, false, fmt.Errorf("read the direct-to-owner target desired state: %w", err)
	}
	targetMode, targetSide, err := directOwnerConnectRoleTargetMode(journal, durableDesired)
	if err != nil {
		return ProfileSwitchJournal{}, false, err
	}
	if !targetSide {
		return ProfileSwitchJournal{}, false, nil
	}
	if targetMode != journal.ToDefault || !persistedDesiredStatesEqual(desired, journal.TargetDesired) ||
		!persistedDesiredStatesEqual(durableDesired, journal.TargetDesired) {
		return ProfileSwitchJournal{}, false, fmt.Errorf("the pending direct-to-owner startup does not match the exact TargetDesired snapshot")
	}
	configuredOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return ProfileSwitchJournal{}, false, fmt.Errorf("read the durable configured owner for direct-to-owner startup: %w", err)
	}
	if configuredOwner != journal.ConfiguredDefault {
		return ProfileSwitchJournal{}, false, fmt.Errorf("the configured owner changed before direct-to-owner target restore")
	}
	committed, err := m.LoadCommittedManagedState()
	if err != nil || !committed.Managed || committed.Marker == nil ||
		committed.Marker.ActivationID != activationID || committed.Marker.ModeGeneration != modeGeneration {
		if err != nil {
			return ProfileSwitchJournal{}, false, fmt.Errorf("reload the committed marker before direct-to-owner target restore: %w", err)
		}
		return ProfileSwitchJournal{}, false, fmt.Errorf("the committed marker or generation changed before direct-to-owner target restore")
	}
	m.mu.Lock()
	fenceMatches := m.startupDirectOwnerConnectRoleFenceMatchesLocked(journal)
	m.mu.Unlock()
	if !fenceMatches {
		return ProfileSwitchJournal{}, false, fmt.Errorf("the direct-to-owner composition token or bypass fence changed before target restore")
	}
	if !selectedRoutes.authorityReady.Load() {
		return ProfileSwitchJournal{}, false, fmt.Errorf("the selected-route authority has no fresh startup proof for the target owner")
	}
	sort.Strings(managedRoles)
	if err := selectedRoutes.ensureStartupAllOffCheckpointInventory(ctx, managedRoles, activationID, modeGeneration); err != nil {
		return ProfileSwitchJournal{}, false, fmt.Errorf("establish the direct-to-owner startup checkpoint inventory: %w", err)
	}
	currentJournal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil || !exists || currentJournal.ID != journal.ID || currentJournal.Phase != journal.Phase ||
		!persistedDesiredStatesEqual(currentJournal.PreviousDesired, journal.PreviousDesired) ||
		!persistedDesiredStatesEqual(currentJournal.TargetDesired, journal.TargetDesired) {
		if err != nil {
			return ProfileSwitchJournal{}, false, fmt.Errorf("re-read the direct-to-owner journal after checkpoint inventory proof: %w", err)
		}
		return ProfileSwitchJournal{}, false, fmt.Errorf("the direct-to-owner journal changed during checkpoint inventory proof")
	}
	latestDesired, err := store.Load(ctx)
	if err != nil || !persistedDesiredStatesEqual(latestDesired, journal.TargetDesired) {
		if err != nil {
			return ProfileSwitchJournal{}, false, fmt.Errorf("re-read the direct-to-owner desired state after checkpoint inventory proof: %w", err)
		}
		return ProfileSwitchJournal{}, false, fmt.Errorf("the direct-to-owner desired state changed during checkpoint inventory proof")
	}
	m.mu.Lock()
	fenceMatches = m.startupDirectOwnerConnectRoleFenceMatchesLocked(journal)
	m.mu.Unlock()
	if !fenceMatches || !selectedRoutes.authorityReady.Load() {
		return ProfileSwitchJournal{}, false, fmt.Errorf("the direct-to-owner startup fence or selected-route proof changed during checkpoint inventory proof")
	}
	return journal, true, nil
}

func (m *Manager) completeStartupDirectOwnerConnectRoleRollback(
	ctx context.Context,
	journal ProfileSwitchJournal,
	managed []string,
	owner string,
	activationID string,
	modeGeneration uint64,
) error {
	if !isDirectOwnerConnectRoleJournal(journal) || owner != journal.ToDefault {
		return fmt.Errorf("the direct-to-owner rollback does not match the dormant configured owner")
	}
	store := m.desiredStore
	if store == nil {
		return fmt.Errorf("the direct-to-owner rollback has no desired-state reader")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return err
	}
	targetMode, targetSide, err := directOwnerConnectRoleTargetMode(journal, durableDesired)
	if err != nil || targetSide || targetMode != config.BypassDirect || !desiredStateAllOff(durableDesired) {
		return fmt.Errorf("the direct-to-owner rollback has no exact all-off PreviousDesired proof")
	}
	m.mu.Lock()
	transition := m.bypassTransition
	composition := m.compositionTransition
	configuredOwner := m.configuredBypassOwner
	mode := m.effectiveBypassModeLocked()
	m.mu.Unlock()
	if !transition.Active || transition.OperationID != journal.ID || transition.From != owner ||
		transition.To != config.BypassDirect || transition.ActivationID != activationID ||
		!composition.Active || composition.ID != journal.ID || configuredOwner != owner || mode != config.BypassDirect {
		return fmt.Errorf("the all-off direct-to-owner rollback fence changed before route drain")
	}
	if err := m.selectedRoutes.ensureStartupAllOffCheckpointInventory(ctx, managed, activationID, modeGeneration); err != nil {
		return fmt.Errorf("establish the rollback route checkpoint inventory: %w", err)
	}
	if err := m.selectedRoutes.FlushBypassOwner(ctx, owner); err != nil {
		return fmt.Errorf("drain the exact target owner's bypass resources: %w", err)
	}
	if err := m.selectedRoutes.ensureStartupAllOffCheckpointInventory(ctx, managed, activationID, modeGeneration); err != nil {
		return fmt.Errorf("re-establish the rollback route checkpoint inventory: %w", err)
	}
	if err := m.selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managed, activationID, modeGeneration); err != nil {
		return fmt.Errorf("prove target bypass resources absent before restoring direct policy: %w", err)
	}
	if err := m.CompleteStartupModeTransition(); err != nil {
		return fmt.Errorf("render and verify the original direct policy: %w", err)
	}
	if err := m.reloadLeshyForDirectOwnerConnectRole(ctx, true); err != nil {
		return m.failPendingDirectOwnerConnectTransition(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	composition = m.compositionTransition
	transition = m.bypassTransition
	if m.startupConnectRoleJournalID != journal.ID ||
		!composition.Active || composition.ID != journal.ID || composition.Kind != journal.Intent ||
		composition.Intent != journal.Intent || composition.From != journal.FromProfile || composition.To != journal.ToProfile ||
		composition.FromDefault != journal.FromDefault || composition.ToDefault != journal.ToDefault ||
		!persistedDesiredStatesEqual(composition.PreviousDesired, journal.PreviousDesired) ||
		!persistedDesiredStatesEqual(composition.TargetDesired, journal.TargetDesired) ||
		!transition.Active || transition.OperationID != journal.ID || transition.From != owner ||
		transition.To != config.BypassDirect || transition.ActivationID != activationID ||
		m.managedActivationID != activationID || m.modeGeneration != modeGeneration ||
		m.configuredBypassOwner != owner || m.effectiveBypassModeLocked() != config.BypassDirect {
		return fmt.Errorf("the direct-owner rollback fence changed after Leshy verification")
	}
	currentJournal, exists, err := ReadProfileSwitchJournal(m.stateDir)
	if err != nil || !exists || currentJournal.ID != journal.ID || currentJournal.Phase != journal.Phase ||
		!isDirectOwnerConnectRoleJournal(currentJournal) ||
		!persistedDesiredStatesEqual(currentJournal.PreviousDesired, journal.PreviousDesired) ||
		!persistedDesiredStatesEqual(currentJournal.TargetDesired, journal.TargetDesired) {
		if err != nil {
			return fmt.Errorf("re-read the direct-owner rollback journal: %w", err)
		}
		return fmt.Errorf("the direct-owner rollback journal changed after Leshy verification")
	}
	if err := RemoveProfileSwitchJournal(m.stateDir); err != nil {
		return fmt.Errorf("remove the proven direct-owner rollback journal: %w", err)
	}
	m.startupConnectRoleJournalID = ""
	m.compositionTransition = compositionTransition{}
	m.clearBypassTransitionLocked()
	m.bypassRecoveryOwners = nil
	m.startupBypassDrainOwner = ""
	m.bumpLocked()
	return nil
}
