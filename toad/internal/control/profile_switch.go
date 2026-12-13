package control

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
)

// 09G-W4.4: the crash-safe atomic profile switch.
//
// The switch changes three durable things — the target desired composition,
// the per-profile default preference and the EFFECTIVE default-owner handover
// — with no unprotected route interval and no window where the UI sees a
// "direct" profile between the two real ones. The journal
// (profile_switch_journal.go) is the durable record; this file owns the live
// protocol:
//
//	prepare journal -> stage the target default role (warmup, unpublished)
//	-> validate the staged role -> persist TargetDesired
//	-> protected handover (bypass.conf) -> publish the profile commit in memory
//	-> promote the staged role -> settle the composition.
//
// policyMu is released across the target-start wait, so the switch cannot hold
// it for a Toad start. That is safe only because compositionTransition is
// ACTIVE and every other policy transaction rejects while it is set.

// profileSwitchReadinessDeadline bounds the wait for the staged target default
// to become structurally ready. The switch is a user action; a target that is
// not healthy within this window is a failed switch, not a hung core.
const profileSwitchReadinessDeadline = 30 * time.Second

// switchReadinessDeadline resolves the effective deadline: tests may shorten it
// without changing the production contract.
func (m *Manager) switchReadinessDeadline() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.profileSwitchDeadline > 0 {
		return m.profileSwitchDeadline
	}
	return profileSwitchReadinessDeadline
}

// profileSwitchReadinessPoll is how often the switch checks the staged
// target's readiness.
const profileSwitchReadinessPoll = 100 * time.Millisecond

// errProfileSwitchAborted marks a switch that lost its transition token to a
// newer intent. Nothing was committed and nothing must be rolled back.
var errProfileSwitchAborted = errors.New("profile switch was superseded")

// applyProfileSwitchOptions carries the already-validated inputs of one
// switch. Both modes are validated by the caller against the live composition.
type applyProfileSwitchOptions struct {
	fromProfile       string
	toProfile         string
	fromDefault       string
	toDefault         string
	configuredDefault string
	intent            string
	previous          *PersistedDesiredState
	target            *PersistedDesiredState
}

// beginCompositionTransitionLocked claims the policy right for one switch.
// Every other policy mutation checks this token and rejects. Callers hold
// m.mu.
func (m *Manager) beginCompositionTransitionLocked(from, to, stagedRole string) (string, error) {
	if m.compositionTransition.Active {
		return "", fmt.Errorf(
			"the profile switch %s -> %s is already in progress",
			m.compositionTransition.From, m.compositionTransition.To)
	}
	id, err := NewProfileSwitchID()
	if err != nil {
		return "", err
	}
	m.compositionTransition = compositionTransition{
		Active:     true,
		Kind:       "profile-switch",
		ID:         id,
		From:       from,
		To:         to,
		StagedRole: stagedRole,
	}
	m.bumpLocked()
	return id, nil
}

// clearCompositionTransitionLocked clears the token only when id still owns
// it, so a superseded worker never clears a newer switch. Callers hold m.mu.
func (m *Manager) clearCompositionTransitionLocked(id string) bool {
	if !m.compositionTransition.Active || m.compositionTransition.ID != id {
		return false
	}
	m.compositionTransition = compositionTransition{}
	m.bumpLocked()
	return true
}

// transitionMatchesLocked reports whether id still owns the live transition.
// Callers hold m.mu.
func (m *Manager) transitionMatchesLocked(id string) bool {
	return m.compositionTransition.Active && m.compositionTransition.ID == id
}

// beginProfileWarmupLocked stages the target default role: the process may
// start and validate, but its ordinary Leshy zone is never published before
// promotion. Callers hold m.mu.
func (m *Manager) beginProfileWarmupLocked(roleName, transitionID string) error {
	r, ok := m.roles[roleName]
	if !ok {
		return fmt.Errorf("unknown role %q for the profile switch", roleName)
	}
	if r.profileWarmupID != "" {
		return fmt.Errorf("role %q is already prepared for a profile switch", roleName)
	}
	if r.enabled || r.process != nil {
		return fmt.Errorf("role %q must be stopped before it can be staged for a profile switch", roleName)
	}
	r.profileWarmupID = transitionID
	r.profileWarmupReady = false
	r.enabled = true
	r.operation++
	_ = m.product.SetRoleDesired(context.Background(), roleName, true)
	// The temporary Desired=true is deliberately NOT persisted: a crash falls
	// back to the durable profile/desired state through the journal.
	m.roles[roleName] = r
	m.bumpLocked()
	return nil
}

// profileWarmupReadyLocked reports whether the exact staged process of
// roleName reached the unpublished ready state. Callers hold m.mu.
func (m *Manager) profileWarmupReadyLocked(roleName, transitionID string) bool {
	r, ok := m.roles[roleName]
	if !ok || r.profileWarmupID != transitionID {
		return false
	}
	return r.profileWarmupReady
}

// clearProfileWarmupLocked drops the warmup markers of one role identified by
// the owning transition. Callers hold m.mu.
func (m *Manager) clearProfileWarmupLocked(roleName, transitionID string) {
	r, ok := m.roles[roleName]
	if !ok || r.profileWarmupID != transitionID {
		return
	}
	r.profileWarmupID = ""
	r.profileWarmupReady = false
	m.roles[roleName] = r
}

// warmupTargetReadinessLocked verifies the exact readiness contract of a
// staged target: the live process, the healthy validation, a real ifindex and
// an UNPUBLISHED ordinary zone. Callers hold m.mu.
func (m *Manager) warmupTargetReadinessLocked(roleName, transitionID string) error {
	r, ok := m.roles[roleName]
	if !ok {
		return fmt.Errorf("role %q disappeared during the profile switch", roleName)
	}
	if r.profileWarmupID != transitionID || !r.profileWarmupReady {
		return fmt.Errorf("role %q is not warm-ready", roleName)
	}
	if r.process == nil || !r.stateValid {
		return fmt.Errorf("role %q has no live process yet", roleName)
	}
	productRole, productOK := m.product.Role(roleName)
	if !productOK {
		return fmt.Errorf("role %q has no product state", roleName)
	}
	if !productRole.Desired {
		return fmt.Errorf("role %q is not desired", roleName)
	}
	if !productRole.Validation.Healthy {
		return fmt.Errorf("role %q is not healthy: %s", roleName, productRole.Validation.Reason)
	}
	if productRole.ToadGeneration == 0 {
		return fmt.Errorf("role %q has no Toad generation", roleName)
	}
	if productRole.Toad.IfIndex <= 0 {
		return fmt.Errorf("role %q has no live interface", roleName)
	}
	if productRole.Publication.Published {
		return fmt.Errorf("role %q published its ordinary zone during the warmup", roleName)
	}
	return nil
}

// alreadyEnabledTargetReadinessLocked verifies a shared target: the role
// already belongs to the old runtime and may stay published.
func (m *Manager) alreadyEnabledTargetReadinessLocked(roleName string) error {
	productRole, ok := m.product.Role(roleName)
	if !ok {
		return fmt.Errorf("role %q has no product state", roleName)
	}
	if !productRole.Desired {
		return fmt.Errorf("role %q is not desired", roleName)
	}
	if !productRole.Validation.Healthy {
		return fmt.Errorf("role %q is not healthy: %s", roleName, productRole.Validation.Reason)
	}
	if productRole.ToadGeneration == 0 {
		return fmt.Errorf("role %q has no Toad generation", roleName)
	}
	if productRole.Toad.IfIndex <= 0 {
		return fmt.Errorf("role %q has no live interface", roleName)
	}
	return nil
}

// waitForTargetReadiness polls one readiness predicate until it holds or the
// deadline expires. The predicate is evaluated under m.mu.
func (m *Manager) waitForTargetReadiness(
	ctx context.Context,
	deadline time.Time,
	check func() error,
) error {
	startedAt := time.Now()
	var lastErr error
	for {
		m.mu.Lock()
		lastErr = check()
		m.mu.Unlock()
		if lastErr == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the target default route was not ready within %s: %w",
				deadline.Sub(startedAt), lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(profileSwitchReadinessPoll):
		}
	}
}

// rollbackProfileWarmup returns the staged target to a stopped, unpublished
// state. It is valid before and after promotion clears the warmup fields, as
// long as the owning compositionTransition still names the staged role.
func (m *Manager) rollbackProfileWarmup(ctx context.Context, roleName, transitionID string) error {
	m.mu.Lock()
	if !m.transitionMatchesLocked(transitionID) || m.compositionTransition.StagedRole != roleName {
		m.mu.Unlock()
		return fmt.Errorf("the profile-switch transition %s no longer names role %q", transitionID, roleName)
	}
	r, ok := m.roles[roleName]
	if !ok {
		m.mu.Unlock()
		return nil
	}
	r.enabled = false
	r.profileWarmupID = ""
	r.profileWarmupReady = false
	r.startPending = false
	r.startReason = ""
	m.roles[roleName] = r
	delete(m.startRetryPending, roleName)
	_ = m.product.SetRoleDesired(ctx, roleName, false)
	_ = m.product.SetRecovery(roleName, core.RecoveryState{}, core.RoleStopped, "profile switch rolled back")
	m.bumpLocked()
	m.mu.Unlock()

	stopErr := m.stopRoleProcess(roleName)
	releaseErr := m.releaseRoleResources(ctx, roleName, false)
	return errors.Join(stopErr, releaseErr)
}

// promoteProfileWarmup publishes the staged target exactly once, after the
// switch committed the new active profile and the effective owner.
func (m *Manager) promoteProfileWarmup(ctx context.Context, roleName, transitionID string) error {
	m.mu.Lock()
	if !m.transitionMatchesLocked(transitionID) || m.compositionTransition.StagedRole != roleName {
		m.mu.Unlock()
		return fmt.Errorf("the profile-switch transition %s no longer names role %q", transitionID, roleName)
	}
	r, ok := m.roles[roleName]
	if !ok || !r.profileWarmupReady {
		m.mu.Unlock()
		return fmt.Errorf("role %q is not warm-ready for promotion", roleName)
	}
	directOwnerConnectAll := m.stateDir != "" && m.selectedRoutes != nil && m.managedActivationID != "" &&
		m.compositionTransition.Intent == ProfileSwitchIntentConnectAll &&
		m.compositionTransition.FromDefault == config.BypassDirect &&
		m.compositionTransition.ToDefault != config.BypassDirect
	if directOwnerConnectAll {
		m.mu.Unlock()
		return m.promoteDirectOwnerConnectAllRole(ctx, transitionID, roleName, false)
	}
	r.profileWarmupID = ""
	r.profileWarmupReady = false
	m.roles[roleName] = r
	m.bumpLocked()
	m.mu.Unlock()

	return m.activateReadyRole(ctx, roleName, nil)
}

// activeProfileSwitchTargets resolves the durable side of one switch under
// m.mu: the current active profile, its preference, the target profile's
// preference, and whether the target role must be staged.
func (m *Manager) activeProfileSwitchTargets(name string) (applyProfileSwitchOptions, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.profileToRoles[name]; !ok {
		return applyProfileSwitchOptions{}, false, fmt.Errorf("unknown profile %q", name)
	}
	if m.compositionTransition.Active {
		return applyProfileSwitchOptions{}, false, fmt.Errorf(
			"the profile switch %s -> %s is already in progress",
			m.compositionTransition.From, m.compositionTransition.To)
	}
	if m.activeProfile == name {
		return applyProfileSwitchOptions{}, false, nil
	}
	fromProfile := m.activeProfile
	fromDefault := m.bypassModeLocked()
	if fromDefault == "" {
		fromDefault = config.BypassDirect
	}
	toDefault := m.profileDefaults[name]
	if toDefault == "" {
		toDefault = config.BypassDirect
	}
	// A non-direct target must name a role of the target profile that exists.
	if toDefault != config.BypassDirect {
		if _, ok := m.roles[toDefault]; !ok {
			return applyProfileSwitchOptions{}, false, fmt.Errorf(
				"the profile %q prefers the unknown default route role %q", name, toDefault)
		}
		if !profileContainsRole(m.profileToRoles[name], toDefault) {
			return applyProfileSwitchOptions{}, false, fmt.Errorf(
				"the profile %q prefers the default route role %q, which does not belong to it", name, toDefault)
		}
	}
	// A non-direct source must not be dropped by the new composition while it
	// is still the effective owner: the protected handover needs it.
	if fromDefault != config.BypassDirect {
		if m.managedSocket != "" {
			if err := m.validateManagedRouteIdentityLocked(fromDefault); err != nil {
				return applyProfileSwitchOptions{}, false, err
			}
		}
	}
	if err := m.rejectRemovalPendingDesiredTargetLocked("switch active profile", m.targetDesiredLocked(name)); err != nil {
		return applyProfileSwitchOptions{}, false, err
	}
	return applyProfileSwitchOptions{
		fromProfile: fromProfile,
		toProfile:   name,
		fromDefault: fromDefault,
		toDefault:   toDefault,
	}, true, nil
}

// profileContainsRole reports whether roles contains name.
func profileContainsRole(roles []string, name string) bool {
	for _, entry := range roles {
		if entry == name {
			return true
		}
	}
	return false
}

// targetDesiredLocked renders the durable desired composition of the target
// profile. Callers hold m.mu.
func (m *Manager) targetDesiredLocked(profile string) PersistedDesiredState {
	members := m.profileToRoles[profile]
	roles := make(map[string]bool, len(m.roles))
	for name := range m.roles {
		roles[name] = false
	}
	for _, name := range members {
		if _, ok := m.roles[name]; ok {
			roles[name] = true
		}
	}
	return PersistedDesiredState{
		Schema:        DesiredStateSchema,
		ActiveProfile: profile,
		Roles:         roles,
	}
}

// previousDesiredLocked renders the CURRENT durable intent exactly as the live
// role flags hold it. It must not be derived from the profile membership: the
// "default" profile contains every role, while an explicit operator disconnect
// legitimately leaves one disabled inside it. Restoring a membership-derived
// map would resurrect a role the operator had turned off. Callers hold m.mu.
func (m *Manager) previousDesiredLocked() PersistedDesiredState {
	roles := make(map[string]bool, len(m.roles))
	for name, r := range m.roles {
		// A staged role's temporary Desired=true is not durable intent.
		if r.profileWarmupID != "" {
			roles[name] = false
			continue
		}
		roles[name] = r.enabled
	}
	return PersistedDesiredState{
		Schema:        DesiredStateSchema,
		ActiveProfile: m.activeProfile,
		Roles:         roles,
	}
}

// stagedTargetRoleLocked reports whether the target default must be staged: it
// names a role that is currently disabled and not already the effective owner
// of the running composition. Callers hold m.mu.
func (m *Manager) stagedTargetRoleLocked(mode string) (bool, error) {
	if mode == config.BypassDirect {
		return false, nil
	}
	r, ok := m.roles[mode]
	if !ok {
		return false, fmt.Errorf("unknown role %q for the profile switch", mode)
	}
	if r.enabled && r.process != nil {
		// Already part of the running composition (a shared role): its
		// ordinary publication may stay as it is.
		return false, nil
	}
	return true, nil
}

// SetActiveProfile switches the active profile as one durable operation
// (09G-W4.4). It replaces the old "flip activeProfile, persist, settle"
// implementation: the target profile's configured default is staged and
// validated BEFORE any traffic-owning change, the effective handover runs
// under policyMu after the durable target intent, and the in-memory commit
// happens only after the handover succeeded.
func (m *Manager) SetActiveProfile(name string) error {
	ctx := context.Background()
	m.policyMu.Lock()
	if err := m.rejectPolicyMutationLocked("change the active profile", ""); err != nil {
		m.policyMu.Unlock()
		return err
	}
	options, changedProfile, err := m.activeProfileSwitchTargets(name)
	if err != nil || !changedProfile {
		m.policyMu.Unlock()
		return err
	}
	staged, err := m.planProfileSwitch(ctx, options)
	if err != nil {
		m.policyMu.Unlock()
		return err
	}
	m.policyMu.Unlock()
	return m.runProfileSwitch(ctx, options, staged)
}

// profileSwitchPlan is the prepared, not yet durable part of one switch.
type profileSwitchPlan struct {
	transitionID string
	stagedRole   string
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	previous     PersistedDesiredState
}

// planProfileSwitch claims the transition token and stages the target default
// role. The caller must resolve options from a policyMu-serialized read.
func (m *Manager) planProfileSwitch(ctx context.Context, options applyProfileSwitchOptions) (profileSwitchPlan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	staged, err := m.stagedTargetRoleLocked(options.toDefault)
	if err != nil {
		m.mu.Unlock()
		cancel()
		return profileSwitchPlan{}, err
	}
	stagedRole := ""
	if staged {
		stagedRole = options.toDefault
	}
	id, err := m.beginCompositionTransitionLocked(options.fromProfile, options.toProfile, stagedRole)
	if err != nil {
		m.mu.Unlock()
		cancel()
		return profileSwitchPlan{}, err
	}
	previous := m.previousDesiredLocked()
	if options.previous != nil {
		previous = clonePersistedDesiredState(*options.previous)
	}
	done := make(chan struct{})
	m.compositionTransition.Cancel = cancel
	m.compositionTransition.Done = done
	m.compositionTransition.FromDefault = options.fromDefault
	m.compositionTransition.ToDefault = options.toDefault
	m.compositionTransition.Intent = options.intent
	m.compositionTransition.PreviousDesired = clonePersistedDesiredState(previous)
	m.compositionTransition.TargetDesired = m.switchTargetDesiredLocked(options)
	m.mu.Unlock()
	return profileSwitchPlan{
		transitionID: id,
		stagedRole:   stagedRole,
		ctx:          runCtx,
		cancel:       cancel,
		done:         done,
		previous:     previous,
	}, nil
}

// runProfileSwitch executes the switch phases. It releases every lock across
// the readiness wait and re-verifies the transition token after each
// reacquisition.
func (m *Manager) runProfileSwitch(ctx context.Context, options applyProfileSwitchOptions, plan profileSwitchPlan) error {
	if plan.ctx != nil {
		ctx = plan.ctx
	}
	if plan.done != nil {
		defer close(plan.done)
	}
	if plan.cancel != nil {
		defer plan.cancel()
	}
	if err := ctx.Err(); err != nil {
		m.mu.Lock()
		m.clearCompositionTransitionLocked(plan.transitionID)
		m.mu.Unlock()
		return errors.Join(errProfileSwitchAborted, err)
	}
	// Phase A: durable "prepared" journal before any policy mutation. A
	// development core without a state directory has no durable desired state
	// either (saveDesiredSnapshot is a no-op there), so the switch keeps its
	// in-memory atomicity and the journal stays unavailable — exactly like
	// every other state file of that mode.
	m.policyMu.Lock()
	m.mu.Lock()
	stopOwnsAdmission := m.disconnectAllPending && options.intent == ProfileSwitchIntentDisconnectAll &&
		m.compositionTransition.Active && m.compositionTransition.ID == plan.transitionID &&
		m.compositionTransition.Kind == ProfileSwitchIntentDisconnectAll
	blockedByStop := m.disconnectAllPending && !stopOwnsAdmission
	var targetAdmissionErr error
	if !blockedByStop {
		targetAdmissionErr = m.rejectRemovalPendingDesiredTargetLocked(
			"apply the profile transition", m.switchTargetDesiredLocked(options))
	}
	m.mu.Unlock()
	if blockedByStop {
		m.policyMu.Unlock()
		m.mu.Lock()
		m.clearCompositionTransitionLocked(plan.transitionID)
		m.mu.Unlock()
		return errProfileSwitchAborted
	}
	if targetAdmissionErr != nil {
		m.policyMu.Unlock()
		m.mu.Lock()
		m.clearCompositionTransitionLocked(plan.transitionID)
		m.mu.Unlock()
		return targetAdmissionErr
	}
	var previousDrainReceipt *BypassDrainReceipt
	if m.stateDir != "" {
		journal := ProfileSwitchJournal{
			Operation:         ProfileSwitchOperation,
			Intent:            options.intent,
			Schema:            ProfileSwitchJournalSchema,
			Phase:             ProfileSwitchPrepared,
			ID:                plan.transitionID,
			FromProfile:       options.fromProfile,
			ToProfile:         options.toProfile,
			FromDefault:       options.fromDefault,
			ToDefault:         options.toDefault,
			ConfiguredDefault: options.configuredDefault,
			PreviousDesired:   clonePersistedDesiredState(plan.previous),
			TargetDesired:     m.switchTargetDesired(options),
		}
		old, exists, err := ReadProfileSwitchJournal(m.stateDir)
		if err != nil {
			m.policyMu.Unlock()
			m.mu.Lock()
			m.clearCompositionTransitionLocked(plan.transitionID)
			m.mu.Unlock()
			return fmt.Errorf("read the previous profile-switch journal: %w", err)
		}
		if exists && old.StopRequest != nil {
			if options.intent != ProfileSwitchIntentDisconnectAll {
				m.policyMu.Unlock()
				m.mu.Lock()
				m.clearCompositionTransitionLocked(plan.transitionID)
				m.mu.Unlock()
				return fmt.Errorf("DisconnectAll stop request %s must finish before another profile transaction", old.StopRequest.ID)
			}
			if old.BypassHandover != nil && old.BypassHandover.Outcome != BypassHandoverOutcomeDrainedAllOff {
				m.policyMu.Unlock()
				m.mu.Lock()
				m.clearCompositionTransitionLocked(plan.transitionID)
				m.mu.Unlock()
				return fmt.Errorf("profile-switch journal %s still owns undrained route proofs", old.ID)
			}
			if old.DrainReceipt == nil {
				if old.BypassHandover == nil {
					var proofErr error
					if old.Phase == ProfileSwitchPrepared && old.FromDefault != config.BypassDirect {
						proofErr = m.validateFreshPreparedStopRequestForReplacement(ctx, old)
					} else {
						proofErr = m.validateDirectNoHandoverStopRequestForReplacement(ctx, old)
					}
					if proofErr != nil {
						m.policyMu.Unlock()
						m.mu.Lock()
						m.clearCompositionTransitionLocked(plan.transitionID)
						m.mu.Unlock()
						return fmt.Errorf("profile-switch journal %s has no durable all-off drain receipt and is not a proven replaceable stop: %w", old.ID, proofErr)
					}
				} else {
					if m.selectedRoutes == nil {
						m.policyMu.Unlock()
						m.mu.Lock()
						m.clearCompositionTransitionLocked(plan.transitionID)
						m.mu.Unlock()
						return fmt.Errorf("profile-switch journal %s has no selected-route proof owner for its drain receipt", old.ID)
					}
					m.mu.Lock()
					roles := make([]string, 0, len(m.managedSelectedRoles))
					for role, managed := range m.managedSelectedRoles {
						if managed {
							roles = append(roles, role)
						}
					}
					activationID := m.managedActivationID
					modeGeneration := m.modeGeneration
					m.mu.Unlock()
					updated, receiptErr := m.selectedRoutes.persistBypassDrainReceipt(
						ctx, m.stateDir, old.ID, roles, activationID, modeGeneration,
					)
					if receiptErr != nil {
						m.policyMu.Unlock()
						m.mu.Lock()
						m.clearCompositionTransitionLocked(plan.transitionID)
						m.mu.Unlock()
						return fmt.Errorf("prove and preserve the pending DisconnectAll drain before journal replacement: %w", receiptErr)
					}
					old = updated
				}
			}
			if old.DrainReceipt != nil {
				receiptCopy := *old.DrainReceipt
				receiptCopy.Hold.OperationID = plan.transitionID
				journal.DrainReceipt = &receiptCopy
				previousReceipt := *old.DrainReceipt
				previousDrainReceipt = &previousReceipt
			} else if old.BypassHandover != nil {
				m.policyMu.Unlock()
				m.mu.Lock()
				m.clearCompositionTransitionLocked(plan.transitionID)
				m.mu.Unlock()
				return fmt.Errorf("profile-switch journal %s has a bypass handover but no durable all-off drain receipt", old.ID)
			}
			copy := *old.StopRequest
			copy.SwitchID = plan.transitionID
			journal.StopRequest = &copy
		}
		if options.intent == ProfileSwitchIntentDisconnectAll && journal.StopRequest == nil {
			m.mu.Lock()
			var request *ProfileSwitchStopRequest
			if m.pendingStopRequest != nil {
				copy := *m.pendingStopRequest
				request = &copy
			}
			activationID := m.managedActivationID
			modeGeneration := m.modeGeneration
			m.mu.Unlock()
			if request == nil {
				requestID, requestErr := NewProfileSwitchID()
				if requestErr != nil {
					m.policyMu.Unlock()
					m.mu.Lock()
					m.clearCompositionTransitionLocked(plan.transitionID)
					m.mu.Unlock()
					return requestErr
				}
				request = &ProfileSwitchStopRequest{
					ID: requestID, ActivationID: activationID, ModeGeneration: modeGeneration, Intent: "all_off",
				}
			}
			request.SwitchID = plan.transitionID
			journal.StopRequest = request
		}
		if err := WriteProfileSwitchJournal(m.stateDir, journal); err != nil {
			m.policyMu.Unlock()
			m.mu.Lock()
			m.clearCompositionTransitionLocked(plan.transitionID)
			m.mu.Unlock()
			return err
		}
		if previousDrainReceipt != nil {
			if err := m.selectedRoutes.rebindBypassDrainCheckpointGuard(*previousDrainReceipt, *journal.DrainReceipt); err != nil {
				m.policyMu.Unlock()
				return fmt.Errorf("rebind the immutable checkpoint guard to the successor DisconnectAll journal: %w", err)
			}
		}
		if journal.StopRequest != nil {
			m.mu.Lock()
			copy := *journal.StopRequest
			m.pendingStopRequest = &copy
			previous := clonePersistedDesiredState(journal.PreviousDesired)
			m.pendingStopPrevious = &previous
			m.disconnectAllPending = true
			if journal.DrainReceipt != nil {
				hold := journal.DrainReceipt.Hold
				m.bypassTransition = bypassTransition{
					Active: true, From: hold.SourceRole, To: config.BypassDirect,
					OperationID: journal.ID, ActivationID: hold.ActivationID,
				}
			}
			m.bumpLocked()
			m.mu.Unlock()
		}
		if previousDrainReceipt != nil {
			if err := m.selectedRoutes.rebindBypassDrainReceiptHold(ctx, *previousDrainReceipt, *journal.DrainReceipt); err != nil {
				m.policyMu.Unlock()
				return fmt.Errorf("rebind the deny-only route hold to the successor DisconnectAll journal: %w", err)
			}
		}
	}
	if options.intent == ProfileSwitchIntentConnectAll || options.intent == ProfileSwitchIntentConnectRole {
		if err := m.saveDesiredSnapshot(ctx, m.switchTargetDesired(options)); err != nil {
			m.policyMu.Unlock()
			return m.abortProfileSwitch(ctx, plan, fmt.Errorf("persist the prepared connect intent: %w", err))
		}
	}
	m.policyMu.Unlock()
	// Phase B: stage and validate the target default, with no lock held.
	if plan.stagedRole != "" {
		m.mu.Lock()
		if !m.transitionMatchesLocked(plan.transitionID) {
			m.mu.Unlock()
			return errProfileSwitchAborted
		}
		stageErr := m.beginProfileWarmupLocked(plan.stagedRole, plan.transitionID)
		m.mu.Unlock()
		if stageErr != nil {
			return m.abortProfileSwitch(ctx, plan, stageErr)
		}
		if startErr := m.startRoleProcess(ctx, plan.stagedRole); startErr != nil {
			return m.abortProfileSwitch(ctx, plan, fmt.Errorf("start the target default role %q: %w", plan.stagedRole, startErr))
		}
		deadline := time.Now().Add(m.switchReadinessDeadline())
		if err := m.waitForTargetReadiness(ctx, deadline, func() error {
			if !m.transitionMatchesLocked(plan.transitionID) {
				return errProfileSwitchAborted
			}
			return m.warmupTargetReadinessLocked(plan.stagedRole, plan.transitionID)
		}); err != nil {
			if errors.Is(err, errProfileSwitchAborted) {
				return err
			}
			return m.abortProfileSwitch(ctx, plan, err)
		}
	} else if options.toDefault != config.BypassDirect {
		// A shared role that already runs: prove it is actually healthy before
		// the handover, exactly like a staged target.
		deadline := time.Now().Add(m.switchReadinessDeadline())
		if err := m.waitForTargetReadiness(ctx, deadline, func() error {
			if !m.transitionMatchesLocked(plan.transitionID) {
				return errProfileSwitchAborted
			}
			return m.alreadyEnabledTargetReadinessLocked(options.toDefault)
		}); err != nil {
			if errors.Is(err, errProfileSwitchAborted) {
				return err
			}
			return m.abortProfileSwitch(ctx, plan, err)
		}
	}

	// Phase C: persist the target intent, then perform the protected handover.
	m.policyMu.Lock()
	if err := m.rejectPolicyMutationLocked("continue the active profile switch", plan.transitionID); err != nil {
		m.policyMu.Unlock()
		return m.abortProfileSwitch(ctx, plan, err)
	}
	m.mu.Lock()
	phaseCTargetAdmissionErr := m.rejectRemovalPendingDesiredTargetLocked(
		"continue the profile transition", m.switchTargetDesiredLocked(options))
	m.mu.Unlock()
	if phaseCTargetAdmissionErr != nil {
		m.policyMu.Unlock()
		return m.abortProfileSwitch(ctx, plan, phaseCTargetAdmissionErr)
	}
	defer m.policyMu.Unlock()
	if err := m.commitProfileSwitchLocked(ctx, options, plan); err != nil {
		if errors.Is(err, errProfileSwitchAborted) {
			return err
		}
		return err
	}
	return nil
}

// previousDesired renders the current durable composition with no lock held by
// the caller.
func (m *Manager) previousDesired() PersistedDesiredState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.previousDesiredLocked()
}

// targetDesired renders the target durable composition with no lock held by
// the caller.
func (m *Manager) targetDesired(profile string) PersistedDesiredState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.targetDesiredLocked(profile)
}

func (m *Manager) switchTargetDesired(options applyProfileSwitchOptions) PersistedDesiredState {
	if options.target == nil {
		return m.targetDesired(options.toProfile)
	}
	return clonePersistedDesiredState(*options.target)
}

func (m *Manager) switchTargetDesiredLocked(options applyProfileSwitchOptions) PersistedDesiredState {
	if options.target == nil {
		return m.targetDesiredLocked(options.toProfile)
	}
	return clonePersistedDesiredState(*options.target)
}

func clonePersistedDesiredState(state PersistedDesiredState) PersistedDesiredState {
	state.Schema = DesiredStateSchema
	roles := state.Roles
	state.Roles = make(map[string]bool, len(roles))
	for role, enabled := range roles {
		state.Roles[role] = enabled
	}
	if state.ActiveProfile == "" {
		state.ActiveProfile = "default"
	}
	return state
}

// abortProfileSwitch rolls a failed switch all the way back to the previous
// composition. It is the single rollback path of phases A and B.
func (m *Manager) abortProfileSwitch(ctx context.Context, plan profileSwitchPlan, cause error) error {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var errs []error
	if plan.stagedRole != "" {
		if err := m.rollbackProfileWarmup(cleanupCtx, plan.stagedRole, plan.transitionID); err != nil {
			errs = append(errs, err)
		}
	}
	// Restore the previous desired composition: phase C may already have
	// written the target intent.
	m.mu.Lock()
	previous := clonePersistedDesiredState(plan.previous)
	m.mu.Unlock()
	if err := m.saveDesiredSnapshot(cleanupCtx, previous); err != nil {
		errs = append(errs, fmt.Errorf("restore the previous desired state: %w", err))
	}
	if m.stateDir != "" {
		journal, exists, err := ReadProfileSwitchJournal(m.stateDir)
		if err != nil {
			errs = append(errs, fmt.Errorf("read the profile-switch journal before rollback cleanup: %w", err))
		} else if !exists {
			errs = append(errs, fmt.Errorf("profile-switch journal is missing before rollback cleanup"))
		} else {
			if journal.Operation == "" {
				journal.Operation = ProfileSwitchOperation
			}
			if journal.ID != plan.transitionID || journal.Operation != ProfileSwitchOperation {
				errs = append(errs, fmt.Errorf("profile-switch journal changed before rollback cleanup"))
			} else {
				strictMode, strictErr := config.ReadBypassModeStrict(m.bypassPath())
				if strictErr != nil {
					errs = append(errs, fmt.Errorf("read the committed owner before rollback cleanup: %w", strictErr))
				} else {
					if strictMode == "" {
						strictMode = config.BypassDirect
					}
					expectedStrictMode := journal.FromDefault
					if journal.Schema >= ProfileSwitchJournalSchema && journal.Intent != "" {
						expectedStrictMode = journal.ConfiguredDefault
					}
					if strictMode != expectedStrictMode {
						errs = append(errs, fmt.Errorf("rollback cleanup expects configured owner %q, found %q", expectedStrictMode, strictMode))
					}
				}
				m.mu.Lock()
				store := m.desiredStore
				m.mu.Unlock()
				if store != nil {
					persisted, loadErr := store.Load(cleanupCtx)
					if loadErr != nil {
						errs = append(errs, fmt.Errorf("read restored desired state before rollback cleanup: %w", loadErr))
					} else if !persistedDesiredStatesEqual(persisted, journal.PreviousDesired) {
						errs = append(errs, fmt.Errorf("rollback cleanup has not durably restored the previous desired state"))
					}
				}
				if journal.BypassHandover != nil && !journal.BypassHandover.SourceRestored() {
					errs = append(errs, fmt.Errorf("route rollback for profile-switch %s has no complete source-restored proof", plan.transitionID))
				}
				if len(errs) == 0 && journal.BypassHandover != nil {
					if m.selectedRoutes == nil {
						errs = append(errs, fmt.Errorf("profile-switch rollback has no selected-route final proof reader"))
					} else if err := m.selectedRoutes.VerifyBypassHandoverFinalProof(cleanupCtx); err != nil {
						errs = append(errs, fmt.Errorf("fresh route proof before profile-switch rollback cleanup: %w", err))
					}
				}
				if len(errs) == 0 && journal.StopRequest == nil {
					if err := RemoveProfileSwitchJournal(m.stateDir); err != nil {
						errs = append(errs, fmt.Errorf("remove the proven profile-switch journal: %w", err))
					} else if m.selectedRoutes != nil {
						if err := m.selectedRoutes.ReleaseBypassHandoverFences(plan.transitionID); err != nil {
							errs = append(errs, fmt.Errorf("release the proven profile-switch route fences: %w", err))
						}
					}
				}
			}
		}
	}
	if joined := errors.Join(errs...); joined != nil {
		m.mu.Lock()
		m.quarantinePolicyAuthorityLocked(policyAuthorityProfileSwitch, plan.transitionID, fmt.Sprintf(
			"the profile-switch rollback is unproved: %v", joined))
		m.mu.Unlock()
		return fmt.Errorf("%w (rollback unproved: %v)", cause, joined)
	}
	m.mu.Lock()
	m.clearCompositionTransitionLocked(plan.transitionID)
	m.mu.Unlock()
	return cause
}

// commitProfileSwitchLocked performs phase C and D. The caller holds policyMu.
func (m *Manager) commitProfileSwitchLocked(
	ctx context.Context,
	options applyProfileSwitchOptions,
	plan profileSwitchPlan,
) error {
	m.mu.Lock()
	if !m.transitionMatchesLocked(plan.transitionID) {
		m.mu.Unlock()
		return errProfileSwitchAborted
	}
	target := m.switchTargetDesiredLocked(options)
	m.mu.Unlock()

	// Durable desired intent is the replay authority. Once committed, startup
	// completes the corresponding effective-owner policy even when bypass.conf
	// continues to hold the configured owner for an all-off transition.
	if err := m.saveDesiredSnapshot(ctx, target); err != nil {
		return m.abortProfileSwitch(ctx, plan, err)
	}
	if options.intent != "" {
		m.mu.Lock()
		m.configuredBypassOwner = options.configuredDefault
		m.mu.Unlock()
	}
	if m.stateDir != "" {
		if err := MarkProfileSwitchPhase(m.stateDir, plan.transitionID, ProfileSwitchBypassInProgress); err != nil {
			return m.abortProfileSwitch(ctx, plan, err)
		}
	}

	// No effective-owner change means no protected handover: both profiles
	// already agree on the default route, so the switch is a pure composition
	// change and bypass.conf must not be rewritten (a rewrite would be an
	// unprotected no-op mutation of live policy).
	var handoverErr error
	if options.fromDefault != options.toDefault {
		if options.intent != "" {
			handoverErr = m.setEffectiveBypassModeForProfilePolicyLocked(ctx, options.toProfile, options.toDefault)
		} else {
			handoverErr = m.setBypassModeForProfilePolicyLocked(ctx, options.toProfile, options.toDefault)
		}
	}
	if handoverErr != nil {
		committedMode := ""
		if options.intent != "" {
			m.mu.Lock()
			committedMode = m.effectiveBypassModeLocked()
			m.mu.Unlock()
			strictMode, strictErr := config.ReadBypassModeStrict(m.bypassPath())
			if strictErr != nil {
				m.mu.Lock()
				m.quarantinePolicyAuthorityLocked(policyAuthorityProfileSwitch, plan.transitionID,
					"the configured owner after the failed runtime handover is unproved: "+strictErr.Error())
				m.mu.Unlock()
				return errors.Join(handoverErr, strictErr)
			}
			if strictMode == "" {
				strictMode = config.BypassDirect
			}
			if strictMode != options.configuredDefault {
				return errors.Join(handoverErr, fmt.Errorf("configured owner changed during the runtime-only handover: expected %q, found %q", options.configuredDefault, strictMode))
			}
			if options.intent == ProfileSwitchIntentConnectRole &&
				options.fromDefault == config.BypassDirect && options.toDefault != config.BypassDirect {
				// Direct-to-owner has no old selected-route handover journal. If
				// the scoped Leshy reload or its route proof fails, retain the exact
				// ConnectRole journal and both admission fences for startup recovery.
				return fmt.Errorf("direct-to-owner ConnectRole %s remains pending: %w", plan.transitionID, handoverErr)
			}
		} else {
			strictMode, strictErr := config.ReadBypassModeStrict(m.bypassPath())
			if strictErr != nil {
				m.mu.Lock()
				m.quarantinePolicyAuthorityLocked(policyAuthorityProfileSwitch, plan.transitionID,
					"the effective owner after the failed handover is unproved: "+strictErr.Error())
				m.mu.Unlock()
				return errors.Join(handoverErr, strictErr)
			}
			if strictMode == "" {
				strictMode = config.BypassDirect
			}
			committedMode = strictMode
		}
		if committedMode != options.toDefault {
			if options.intent != "" {
				m.mu.Lock()
				m.quarantinePolicyAuthorityLocked(policyAuthorityProfileSwitch, plan.transitionID,
					"durable desired intent is committed but its effective-owner handover remains pending")
				m.mu.Unlock()
				return errors.Join(handoverErr, fmt.Errorf("profile transition %s keeps its committed desired intent while the effective-owner handover is pending", plan.transitionID))
			}
			// The source owner remains committed: restore the previous durable
			// intent and let the existing abort path remove the prepared operation.
			m.mu.Lock()
			previous := m.previousDesiredLocked()
			m.mu.Unlock()
			if restoreErr := m.saveDesiredSnapshot(ctx, previous); restoreErr != nil {
				m.mu.Lock()
				m.quarantinePolicyAuthorityLocked(policyAuthorityProfileSwitch, plan.transitionID, fmt.Sprintf(
					"the profile-switch desired restore after the failed handover is unproved: %v", restoreErr))
				m.mu.Unlock()
				return fmt.Errorf("%w (desired restore failed: %v)", handoverErr, restoreErr)
			}
			return m.abortProfileSwitch(ctx, plan, handoverErr)
		}
		Debugf("profile switch %s: route handover remains pending after owner commit: %v", plan.transitionID, handoverErr)
	}
	// The target profile's configured preference now matches the committed
	// effective owner; the source profile's preference keeps whatever it
	// configured (an inactive profile is pure metadata).
	if options.intent == "" {
		if err := m.profileSwitchOwnsTarget(ctx, options.toProfile, options.toDefault); err != nil {
			// The bypass and desired commit already happened, so this is a
			// preference-write warning, not a traffic rollback. Startup
			// reconciliation re-derives the active profile's preference from
			// strict bypass.conf.
			Debugf("profile switch %s: writing the target preference failed: %v", plan.transitionID, err)
		}
	}
	// A failed phase-mark write is not a rollback condition: target desired state
	// is durable and startup recovery resolves the runtime policy from that
	// committed intent.
	if m.stateDir != "" {
		if err := MarkProfileSwitchPhase(m.stateDir, plan.transitionID, ProfileSwitchBypassCommitted); err != nil {
			if options.intent == ProfileSwitchIntentConnectAll && options.fromDefault == config.BypassDirect && options.toDefault != config.BypassDirect {
				return m.failPendingDirectOwnerConnectTransition(fmt.Errorf("persist the bypass_committed phase before zone promotion: %w", err))
			}
			Debugf("profile switch %s: bypass_committed phase mark failed: %v", plan.transitionID, err)
		}
		if options.intent == ProfileSwitchIntentConnectAll && options.fromDefault == config.BypassDirect && options.toDefault != config.BypassDirect {
			journal, exists, err := ReadProfileSwitchJournal(m.stateDir)
			if err != nil || !exists || journal.ID != plan.transitionID || journal.Phase != ProfileSwitchBypassCommitted {
				if err != nil {
					return m.failPendingDirectOwnerConnectTransition(fmt.Errorf("verify bypass_committed before zone promotion: %w", err))
				}
				return m.failPendingDirectOwnerConnectTransition(fmt.Errorf("the ConnectAll journal is not durably at bypass_committed"))
			}
		}
	}

	// Phase D: publish the already-durable commit in memory.
	m.mu.Lock()
	if !m.transitionMatchesLocked(plan.transitionID) {
		m.mu.Unlock()
		return errProfileSwitchAborted
	}
	m.activeProfile = options.toProfile
	var changed []string
	want := make(map[string]bool, len(target.Roles))
	for roleName, desired := range target.Roles {
		want[roleName] = desired
		r, ok := m.roles[roleName]
		if !ok {
			continue
		}
		if r.enabled != desired {
			changed = append(changed, roleName)
		}
		r.enabled = desired
		if r.profileWarmupID != plan.transitionID {
			_ = m.product.SetRoleDesired(ctx, roleName, desired)
		}
	}
	m.profileSwitchEpoch++
	epoch := m.profileSwitchEpoch
	m.bumpLocked()
	m.mu.Unlock()

	// Promotion is post-commit convergence: it never rolls the traffic
	// decision back to A.
	if plan.stagedRole != "" {
		if err := m.promoteProfileWarmup(ctx, plan.stagedRole, plan.transitionID); err != nil {
			m.mu.Lock()
			m.product.MarkRecovering(plan.stagedRole, err.Error())
			m.mu.Unlock()
			Debugf("profile switch %s: promoting the target default %q failed: %v",
				plan.transitionID, plan.stagedRole, err)
			if options.intent == ProfileSwitchIntentConnectAll && options.fromDefault == config.BypassDirect && options.toDefault != config.BypassDirect {
				return m.failPendingDirectOwnerConnectTransition(err)
			}
		}
	}

	if options.intent != ProfileSwitchIntentDisconnectAll && options.intent != ProfileSwitchIntentConnectAll {
		// ConnectAll performs role startup synchronously after this transaction
		// releases policyMu. A concurrent settlement can claim startInFlight and
		// make ConnectAll return before the launcher has actually started the role.
		m.scheduleProfileSettlement(epoch, changed, want)
	}
	m.mu.Lock()
	managedDirectOwnerConnectAll := m.selectedRoutes != nil && m.managedActivationID != ""
	m.mu.Unlock()
	directOwnerConnectAll := managedDirectOwnerConnectAll && options.intent == ProfileSwitchIntentConnectAll &&
		options.fromDefault == config.BypassDirect && options.toDefault != config.BypassDirect
	if m.stateDir != "" && !directOwnerConnectAll {
		if err := MarkProfileSwitchPhase(m.stateDir, plan.transitionID, ProfileSwitchDesiredCommitted); err != nil {
			return fmt.Errorf("mark the desired profile state committed: %w", err)
		}
	}
	if options.intent == ProfileSwitchIntentDisconnectAll {
		// DisconnectAll stops/releases roles without policyMu held; its caller
		// finalizes this journal only after that cleanup succeeds.
		return nil
	}
	finalized, err := m.finalizeProfileSwitchLocked(ctx, plan.transitionID)
	if err != nil {
		return err
	}
	if !finalized {
		return fmt.Errorf("profile switch %s is committed but its route handover is still fenced", plan.transitionID)
	}
	return nil
}

// finalizeProfileSwitchLocked closes the outer policy transaction only after
// both its effective owner and durable desired state agree and any nested route
// handover has a complete proof. The caller holds policyMu.
func (m *Manager) finalizeProfileSwitchLocked(ctx context.Context, id string) (bool, error) {
	if m.stateDir == "" {
		m.mu.Lock()
		m.clearCompositionTransitionLocked(id)
		if m.disconnectAllPending {
			m.clearPendingStopRequestLocked()
		}
		m.mu.Unlock()
		return true, m.publishDesiredDefaultPolicyProofLocked(ctx)
	}
	journal, exists, err := ReadProfileSwitchJournal(m.stateDir)
	if err != nil {
		return false, fmt.Errorf("read the profile-switch transaction before finalization: %w", err)
	}
	if !exists || journal.ID != id {
		return false, fmt.Errorf("profile-switch transaction %s is missing or has been replaced", id)
	}
	if journal.StopRequest != nil && journal.StopRequest.SwitchID != journal.ID {
		return false, nil
	}
	if journal.Operation == "" {
		journal.Operation = ProfileSwitchOperation
	}
	m.mu.Lock()
	managedDirectOwnerConnectAll := m.selectedRoutes != nil && m.managedActivationID != ""
	m.mu.Unlock()
	directOwnerConnectAll := managedDirectOwnerConnectAll && journal.Intent == ProfileSwitchIntentConnectAll &&
		journal.FromDefault == config.BypassDirect && journal.ToDefault != config.BypassDirect
	if journal.Operation != ProfileSwitchOperation ||
		(journal.Phase != ProfileSwitchDesiredCommitted && journal.Phase != ProfileSwitchCheckpointCleanupPending &&
			!(directOwnerConnectAll && journal.Phase == ProfileSwitchBypassCommitted)) {
		return false, fmt.Errorf("profile-switch transaction %s is not ready for finalization", id)
	}
	if journal.Intent == ProfileSwitchIntentDisconnectAll && !journal.RolesReleased {
		return false, nil
	}
	dormantOwner := ""
	if journal.Intent == ProfileSwitchIntentDisconnectAll {
		profile := journal.ToProfile
		if profile == "" {
			profile = journal.FromProfile
		}
		if profile == "" {
			profile = "default"
		}
		m.mu.Lock()
		configDir := m.configDir
		defaults := make(map[string]string, len(m.profileDefaults))
		for name, mode := range m.profileDefaults {
			defaults[name] = mode
		}
		m.mu.Unlock()
		if configDir != "" {
			persisted, err := config.ReadProfileDefaults(configDir)
			if err != nil {
				return false, fmt.Errorf("read the saved profile default before disconnect-all finalization: %w", err)
			}
			if !sameStringMap(defaults, persisted.Profiles) {
				return false, fmt.Errorf("saved profile defaults differ from the committed manager state before disconnect-all finalization")
			}
			defaults = persisted.Profiles
		}
		dormantOwner = defaults[profile]
		if dormantOwner == "" {
			dormantOwner = config.BypassDirect
		}
		if journal.Schema >= ProfileSwitchJournalSchema && dormantOwner != journal.ConfiguredDefault {
			return false, fmt.Errorf("disconnect-all configured owner %q differs from saved profile preference %q", journal.ConfiguredDefault, dormantOwner)
		}
	}
	strictMode, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return false, fmt.Errorf("read the committed owner before profile-switch finalization: %w", err)
	}
	if strictMode == "" {
		strictMode = config.BypassDirect
	}
	expectedStrictMode := journal.ToDefault
	if journal.Schema >= ProfileSwitchJournalSchema && journal.Intent != "" {
		expectedStrictMode = journal.ConfiguredDefault
	}
	if strictMode != expectedStrictMode {
		return false, fmt.Errorf("profile-switch transaction %s expects configured owner %q, found %q", id, expectedStrictMode, strictMode)
	}
	if journal.Schema >= ProfileSwitchJournalSchema && journal.Intent != "" {
		m.mu.Lock()
		effectiveMode := m.effectiveBypassModeLocked()
		m.mu.Unlock()
		if effectiveMode != journal.ToDefault {
			return false, fmt.Errorf("profile-switch transaction %s expects effective owner %q, found %q", id, journal.ToDefault, effectiveMode)
		}
	}
	m.mu.Lock()
	store := m.desiredStore
	m.mu.Unlock()
	if store != nil {
		persisted, err := store.Load(ctx)
		if err != nil {
			return false, fmt.Errorf("read durable desired state before profile-switch finalization: %w", err)
		}
		if !persistedDesiredStatesEqual(persisted, journal.TargetDesired) {
			return false, fmt.Errorf("profile-switch transaction %s has not durably committed its target desired state", id)
		}
	}
	if journal.BypassHandover != nil && !journal.BypassHandover.Complete() {
		return false, nil
	}
	if directOwnerConnectAll {
		if err := m.verifyConnectAllPromotionProof(ctx, journal); err != nil {
			return false, fmt.Errorf("fresh ConnectAll promotion proof before journal removal: %w", err)
		}
	}
	if journal.BypassHandover != nil {
		if m.selectedRoutes == nil {
			return false, fmt.Errorf("profile-switch finalization has no selected-route proof reader")
		}
		if err := m.selectedRoutes.VerifyBypassHandoverFinalProof(ctx); err != nil {
			return false, fmt.Errorf("fresh route proof before profile-switch finalization: %w", err)
		}
	}
	if journal.DrainReceipt != nil {
		if m.selectedRoutes == nil {
			return false, fmt.Errorf("profile-switch finalization has no drain-receipt proof reader")
		}
		m.mu.Lock()
		managedRoles := make([]string, 0, len(m.managedSelectedRoles))
		for role, managed := range m.managedSelectedRoles {
			if managed {
				managedRoles = append(managedRoles, role)
			}
		}
		m.mu.Unlock()
		sort.Strings(managedRoles)
		hold := journal.DrainReceipt.Hold
		if journal.Phase == ProfileSwitchCheckpointCleanupPending {
			if err := m.selectedRoutes.restoreBypassDrainCheckpointCleanupPlan(
				ctx, journal, managedRoles, hold.ActivationID, hold.ModeGeneration, false,
			); err != nil {
				return false, fmt.Errorf("replay the receipt-bound checkpoint cleanup plan: %w", err)
			}
			if err := m.selectedRoutes.verifyBypassDrainCheckpointCleanup(ctx, journal, managedRoles, hold.ActivationID, hold.ModeGeneration); err != nil {
				return false, fmt.Errorf("fresh route and checkpoint proof before disconnect-all finalization: %w", err)
			}
		} else {
			if err := m.selectedRoutes.verifyBypassDrainReceipt(ctx, journal, managedRoles, hold.ActivationID, hold.ModeGeneration); err != nil {
				return false, fmt.Errorf("fresh route and checkpoint proof before disconnect-all finalization: %w", err)
			}
			if journal.StopRequest != nil {
				plan, err := m.selectedRoutes.prepareBypassDrainCheckpointCleanupPlan(journal, managedRoles, hold.ActivationID, hold.ModeGeneration)
				if err != nil {
					return false, fmt.Errorf("prepare the receipt-bound checkpoint cleanup plan: %w", err)
				}
				journal.Schema = ProfileSwitchJournalCheckpointCleanupSchema
				journal.Phase = ProfileSwitchCheckpointCleanupPending
				journal.CheckpointCleanup = &plan
				if err := WriteProfileSwitchJournal(m.stateDir, journal); err != nil {
					return false, fmt.Errorf("durably record the receipt-bound checkpoint cleanup plan: %w", err)
				}
				if err := m.selectedRoutes.restoreBypassDrainCheckpointCleanupPlan(
					ctx, journal, managedRoles, hold.ActivationID, hold.ModeGeneration, false,
				); err != nil {
					return false, fmt.Errorf("apply the receipt-bound checkpoint cleanup plan: %w", err)
				}
				if err := m.selectedRoutes.verifyBypassDrainCheckpointCleanup(ctx, journal, managedRoles, hold.ActivationID, hold.ModeGeneration); err != nil {
					return false, fmt.Errorf("fresh route and checkpoint proof after cleanup: %w", err)
				}
			}
		}
	}
	interruptedUpdateID := ""
	if journal.StopRequest != nil && journal.StopRequest.InterruptedRoleUpdate != nil {
		interruptedUpdateID = journal.StopRequest.InterruptedRoleUpdate.ID
		if err := m.proveInterruptedRoleUpdateStopped(ctx, journal); err != nil {
			return false, fmt.Errorf("prove the interrupted role update stopped before all-off journal removal: %w", err)
		}
	}
	if err := RemoveProfileSwitchJournal(m.stateDir); err != nil {
		return false, fmt.Errorf("remove the completed profile-switch transaction: %w", err)
	}
	if journal.DrainReceipt != nil && m.selectedRoutes != nil {
		if err := m.selectedRoutes.releaseBypassDrainReceiptHold(ctx, *journal.DrainReceipt); err != nil {
			return false, fmt.Errorf("release the finalized all-off deny-only route hold: %w", err)
		}
		if journal.Phase == ProfileSwitchCheckpointCleanupPending {
			if err := m.selectedRoutes.releaseBypassDrainCheckpointCleanupGuard(journal); err != nil {
				return false, fmt.Errorf("release the finalized checkpoint cleanup guard: %w", err)
			}
		} else if err := m.selectedRoutes.releaseBypassDrainCheckpointGuard(*journal.DrainReceipt); err != nil {
			return false, fmt.Errorf("consume the finalized all-off checkpoint guard: %w", err)
		}
	} else if m.selectedRoutes != nil {
		if err := m.selectedRoutes.ReleaseBypassHandoverFences(id); err != nil {
			return false, fmt.Errorf("release the completed profile-switch route fences: %w", err)
		}
	}
	if journal.BypassHandover != nil {
		m.finishBypassHandover(journal.BypassHandover.SourceRole)
	} else if journal.DrainReceipt != nil {
		m.finishBypassHandover(journal.DrainReceipt.Hold.SourceRole)
	}
	m.mu.Lock()
	if journal.Intent == ProfileSwitchIntentDisconnectAll {
		m.configuredBypassOwner = dormantOwner
	}
	m.clearCompositionTransitionLocked(id)
	if directOwnerConnectAll {
		m.clearBypassTransitionLocked()
		m.connectAllPromotionProof = nil
	}
	if journal.StopRequest != nil {
		m.clearPendingStopRequestLocked()
	}
	m.mu.Unlock()
	if interruptedUpdateID != "" {
		if err := m.cleanupRoleConfigUpdateJournalIfProven(interruptedUpdateID); err != nil {
			return true, fmt.Errorf("clean the resolved interrupted role update: %w", err)
		}
	}
	if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
		return true, fmt.Errorf("prove the committed desired/default policy: %w", err)
	}
	if directOwnerConnectAll && m.selectedRoutes != nil {
		// The durable journal and synthetic-bypass fence have been consumed only
		// after the exact publication and route proof. Open ordinary DNS admission
		// last so no intent can race promotion or finalization.
		m.selectedRoutes.OpenPublication(journal.ToDefault)
	}
	return true, nil
}

func (m *Manager) markDisconnectAllRolesReleased(id string) error {
	if m.stateDir == "" {
		return nil
	}
	journal, exists, err := ReadProfileSwitchJournal(m.stateDir)
	if err != nil {
		return fmt.Errorf("read disconnect-all transaction after role cleanup: %w", err)
	}
	if !exists || journal.ID != id || journal.Operation != ProfileSwitchOperation ||
		journal.Intent != ProfileSwitchIntentDisconnectAll || journal.Phase != ProfileSwitchDesiredCommitted {
		return fmt.Errorf("disconnect-all transaction %s changed before role cleanup was recorded", id)
	}
	journal.RolesReleased = true
	return WriteProfileSwitchJournal(m.stateDir, journal)
}

// profileSwitchOwnsTarget durably publishes a profile's configured default
// preference and updates the manager's committed preference cache.
func (m *Manager) profileSwitchOwnsTarget(ctx context.Context, profile, mode string) error {
	m.mu.Lock()
	clone := make(map[string]string, len(m.profileDefaults)+1)
	for entry, value := range m.profileDefaults {
		clone[entry] = value
	}
	clone[profile] = mode
	m.mu.Unlock()
	if m.configDir == "" {
		return fmt.Errorf("the core has no configuration directory")
	}
	if err := config.WriteProfileDefaults(m.configDir, config.ProfileDefaults{
		Schema:   config.ProfileDefaultsSchema,
		Profiles: clone,
	}); err != nil {
		return err
	}
	m.mu.Lock()
	m.profileDefaults = clone
	m.configuredBypassOwner = mode
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}

// profileWarmupPublicationSuppressed reports whether the role must not publish
// its ordinary zone right now. Exposed for the recovery driver hand-off.
func (m *Manager) profileWarmupPublicationSuppressed(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.roles[name]
	return ok && r.profileWarmupID != ""
}
