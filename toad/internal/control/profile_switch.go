package control

import (
	"context"
	"errors"
	"fmt"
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
	fromProfile string
	toProfile   string
	fromDefault string
	toDefault   string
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
	r.profileWarmupID = ""
	r.profileWarmupReady = false
	m.roles[roleName] = r
	m.bumpLocked()
	m.mu.Unlock()

	return m.activateReadyRole(ctx, roleName)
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
	options, changedProfile, err := m.activeProfileSwitchTargets(name)
	if err != nil || !changedProfile {
		return err
	}
	staged, err := m.planProfileSwitch(options)
	if err != nil {
		return err
	}
	return m.runProfileSwitch(ctx, options, staged)
}

// profileSwitchPlan is the prepared, not yet durable part of one switch.
type profileSwitchPlan struct {
	transitionID string
	stagedRole   string
}

// planProfileSwitch claims the transition token and stages the target default
// role. The caller must resolve options from a policyMu-serialized read.
func (m *Manager) planProfileSwitch(options applyProfileSwitchOptions) (profileSwitchPlan, error) {
	m.mu.Lock()
	staged, err := m.stagedTargetRoleLocked(options.toDefault)
	if err != nil {
		m.mu.Unlock()
		return profileSwitchPlan{}, err
	}
	stagedRole := ""
	if staged {
		stagedRole = options.toDefault
	}
	id, err := m.beginCompositionTransitionLocked(options.fromProfile, options.toProfile, stagedRole)
	if err != nil {
		m.mu.Unlock()
		return profileSwitchPlan{}, err
	}
	m.mu.Unlock()
	return profileSwitchPlan{transitionID: id, stagedRole: stagedRole}, nil
}

// runProfileSwitch executes the switch phases. It releases every lock across
// the readiness wait and re-verifies the transition token after each
// reacquisition.
func (m *Manager) runProfileSwitch(ctx context.Context, options applyProfileSwitchOptions, plan profileSwitchPlan) error {
	// Phase A: durable "prepared" journal before any policy mutation. A
	// development core without a state directory has no durable desired state
	// either (saveDesiredSnapshot is a no-op there), so the switch keeps its
	// in-memory atomicity and the journal stays unavailable — exactly like
	// every other state file of that mode.
	if m.stateDir != "" {
		journal := ProfileSwitchJournal{
			Schema:          ProfileSwitchJournalSchema,
			Phase:           ProfileSwitchPrepared,
			ID:              plan.transitionID,
			FromProfile:     options.fromProfile,
			ToProfile:       options.toProfile,
			FromDefault:     options.fromDefault,
			ToDefault:       options.toDefault,
			PreviousDesired: m.previousDesired(),
			TargetDesired:   m.targetDesired(options.toProfile),
		}
		if err := WriteProfileSwitchJournal(m.stateDir, journal); err != nil {
			return m.abortProfileSwitch(ctx, plan, err)
		}
	}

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

// abortProfileSwitch rolls a failed switch all the way back to the previous
// composition. It is the single rollback path of phases A and B.
func (m *Manager) abortProfileSwitch(ctx context.Context, plan profileSwitchPlan, cause error) error {
	var errs []error
	if plan.stagedRole != "" {
		if err := m.rollbackProfileWarmup(ctx, plan.stagedRole, plan.transitionID); err != nil {
			errs = append(errs, err)
		}
	}
	// Restore the previous desired composition: phase C may already have
	// written the target intent.
	m.mu.Lock()
	previous := m.previousDesiredLocked()
	m.mu.Unlock()
	if err := m.saveDesiredSnapshot(ctx, previous); err != nil {
		errs = append(errs, fmt.Errorf("restore the previous desired state: %w", err))
	}
	if m.stateDir != "" {
		if err := RemoveProfileSwitchJournal(m.stateDir); err != nil {
			errs = append(errs, fmt.Errorf("remove the profile-switch journal: %w", err))
		}
	}
	m.mu.Lock()
	m.clearCompositionTransitionLocked(plan.transitionID)
	m.mu.Unlock()
	if joined := errors.Join(errs...); joined != nil {
		m.mu.Lock()
		m.quarantinePolicyAuthorityLocked(fmt.Sprintf(
			"the profile-switch rollback is unproved: %v", joined))
		m.mu.Unlock()
		return fmt.Errorf("%w (rollback unproved: %v)", cause, joined)
	}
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
	target := m.targetDesiredLocked(options.toProfile)
	m.mu.Unlock()

	// The target intent becomes durable BEFORE the effective owner moves: a
	// crash between the two is resolved by the journal to the target.
	if err := m.saveDesiredSnapshot(ctx, target); err != nil {
		return m.abortProfileSwitch(ctx, plan, err)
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
		handoverErr = m.setBypassModeForProfilePolicyLocked(ctx, options.toProfile, options.toDefault)
	}
	if handoverErr != nil {
		// The helper proved its own rollback to the previous owner before
		// returning. Restore the previous durable intent to match.
		m.mu.Lock()
		previous := m.previousDesiredLocked()
		m.mu.Unlock()
		if restoreErr := m.saveDesiredSnapshot(ctx, previous); restoreErr != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(fmt.Sprintf(
				"the profile-switch desired restore after the failed handover is unproved: %v", restoreErr))
			m.mu.Unlock()
			return fmt.Errorf("%w (desired restore failed: %v)", handoverErr, restoreErr)
		}
		return m.abortProfileSwitch(ctx, plan, handoverErr)
	}
	// The target profile's configured preference now matches the committed
	// effective owner; the source profile's preference keeps whatever it
	// configured (an inactive profile is pure metadata).
	if err := m.profileSwitchOwnsTarget(ctx, options.toProfile, options.toDefault); err != nil {
		// The bypass and desired commit already happened, so this is a
		// preference-write warning, not a traffic rollback. Startup
		// reconciliation re-derives the active profile's preference from
		// strict bypass.conf.
		Debugf("profile switch %s: writing the target preference failed: %v", plan.transitionID, err)
	}
	// A failed phase-mark write is not a rollback condition: strict bypass is
	// already the target and TargetDesired is durable, so startup recovery
	// rolls forward deterministically.
	if m.stateDir != "" {
		if err := MarkProfileSwitchPhase(m.stateDir, plan.transitionID, ProfileSwitchBypassCommitted); err != nil {
			Debugf("profile switch %s: bypass_committed phase mark failed: %v", plan.transitionID, err)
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

	if m.stateDir != "" {
		if err := MarkProfileSwitchPhase(m.stateDir, plan.transitionID, ProfileSwitchDesiredCommitted); err != nil {
			Debugf("profile switch %s: desired_committed phase mark failed: %v", plan.transitionID, err)
		}
		if err := RemoveProfileSwitchJournal(m.stateDir); err != nil {
			Debugf("profile switch %s: journal removal failed: %v", plan.transitionID, err)
		}
	}

	// Promotion is post-commit convergence: it never rolls the traffic
	// decision back to A.
	if plan.stagedRole != "" {
		if err := m.promoteProfileWarmup(ctx, plan.stagedRole, plan.transitionID); err != nil {
			m.mu.Lock()
			m.product.MarkRecovering(plan.stagedRole, err.Error())
			m.mu.Unlock()
			Debugf("profile switch %s: promoting the target default %q failed: %v",
				plan.transitionID, plan.stagedRole, err)
		}
	}

	m.mu.Lock()
	m.clearCompositionTransitionLocked(plan.transitionID)
	m.mu.Unlock()

	m.scheduleProfileSettlement(epoch, changed, want)
	return nil
}

// profileSwitchOwnsTarget publishes the target default preference as the
// target profile's configured default after the handover committed.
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
