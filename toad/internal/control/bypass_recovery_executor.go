package control

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

const (
	bypassRecoveryRetryInitial = 250 * time.Millisecond
	bypassRecoveryRetryMax     = 10 * time.Second
)

// StartBypassRecoveryExecutor starts the one Manager-owned retry loop after
// startup has restored route writers and checkpoints. Its first work is
// asynchronous; callers never wait for a target role to become ready.
func (m *Manager) StartBypassRecoveryExecutor(parent context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	m.mu.Lock()
	if m.shuttingDown || m.bypassRecoveryCancel != nil {
		m.mu.Unlock()
		return
	}
	if m.bypassRecoveryWake == nil {
		m.bypassRecoveryWake = make(chan struct{}, 1)
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	m.bypassRecoveryCancel = cancel
	m.bypassRecoveryDone = done
	wake := m.bypassRecoveryWake
	m.mu.Unlock()

	go m.runBypassRecoveryExecutor(ctx, wake, done)
	m.signalBypassRecovery()
}

// signalBypassRecovery coalesces observer and transaction notifications. The
// durable owner set is the queue, so dropping duplicate wakeups is safe.
func (m *Manager) signalBypassRecovery() {
	m.mu.Lock()
	wake := m.bypassRecoveryWake
	started := m.bypassRecoveryCancel != nil
	m.mu.Unlock()
	if !started || wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (m *Manager) pendingBypassRecoveryKeys() []bypassHandoverBlockerKey {
	m.mu.Lock()
	keys := make([]bypassHandoverBlockerKey, 0, len(m.bypassHandoverBlockers))
	for key := range m.bypassHandoverBlockers {
		keys = append(keys, key)
	}
	m.mu.Unlock()
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].SourceRole != keys[j].SourceRole {
			return keys[i].SourceRole < keys[j].SourceRole
		}
		if keys[i].OperationID != keys[j].OperationID {
			return keys[i].OperationID < keys[j].OperationID
		}
		return keys[i].ActivationID < keys[j].ActivationID
	})
	return keys
}

func (m *Manager) runBypassRecoveryExecutor(ctx context.Context, wake <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	backoffs := make(map[bypassHandoverBlockerKey]time.Duration)
	retryAt := make(map[bypassHandoverBlockerKey]time.Time)
	for {
		keys := m.pendingBypassRecoveryKeys()
		now := time.Now()
		var wait time.Duration
		attempted := false
		for _, key := range keys {
			if when := retryAt[key]; when.After(now) {
				delay := time.Until(when)
				if wait == 0 || delay < wait {
					wait = delay
				}
				continue
			}
			attempted = true
			if err := m.resumeBypassHandoverOperation(ctx, key); err != nil {
				// The blocker is the operator-visible gate for route authority.
				// Keep its reason current so a retry that cannot yet recover a
				// checkpoint exposes the failed proof instead of the original
				// generic startup marker.
				m.mu.Lock()
				if reason, pending := m.bypassHandoverBlockers[key]; pending {
					latest := "bypass recovery retry failed: " + err.Error()
					if reason != latest {
						m.bypassHandoverBlockers[key] = latest
						m.bumpLocked()
					}
				}
				m.mu.Unlock()
				delay := backoffs[key]
				if delay == 0 {
					delay = bypassRecoveryRetryInitial
				} else if delay < bypassRecoveryRetryMax/2 {
					delay *= 2
				} else {
					delay = bypassRecoveryRetryMax
				}
				backoffs[key] = delay
				retryAt[key] = time.Now().Add(delay)
				if wait == 0 || delay < wait {
					wait = delay
				}
			} else {
				delete(backoffs, key)
				delete(retryAt, key)
			}
		}
		if attempted {
			continue
		}
		if wait <= 0 {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				continue
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return
		case <-wake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}
	}
}

// resumeBypassHandoverOperation serializes recovery with every policy writer,
// then re-reads both the durable operation identity and strict committed owner
// before the internal state machine is allowed to touch routes.
func (m *Manager) resumeBypassHandoverOperation(ctx context.Context, key bypassHandoverBlockerKey) error {
	m.policyMu.Lock()
	defer m.policyMu.Unlock()

	m.mu.Lock()
	_, pending := m.bypassHandoverBlockers[key]
	shuttingDown := m.shuttingDown
	m.mu.Unlock()
	if !pending {
		return nil
	}
	if shuttingDown {
		return fmt.Errorf("bypass handover recovery is stopping")
	}
	if m.selectedRoutes == nil {
		return fmt.Errorf("bypass handover recovery has no selected-route manager")
	}
	dir, err := m.selectedRoutes.handoverJournalDir()
	if err != nil {
		return err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return fmt.Errorf("read durable bypass recovery identity: %w", err)
	}
	if !exists {
		return m.ensureCheckpointOnlyBypassHandover(ctx, key)
	}
	if journal.BypassHandover == nil {
		return fmt.Errorf("another durable profile operation owns checkpoint-only bypass recovery")
	}
	if journal.ID != key.OperationID || journal.BypassHandover.SourceRole != key.SourceRole ||
		journal.BypassHandover.ActivationID != key.ActivationID {
		return fmt.Errorf("stale bypass recovery identity for source %q; durable operation changed", key.SourceRole)
	}
	desired, hasDesired, err := m.loadBypassRecoveryDesiredState(ctx)
	if err != nil {
		return fmt.Errorf("load durable desired state before bypass recovery: %w", err)
	}

	durableMode, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("re-read the strict default-route policy before bypass recovery: %w", err)
	}
	m.mu.Lock()
	if _, stillPending := m.bypassHandoverBlockers[key]; !stillPending {
		m.mu.Unlock()
		return nil
	}
	transition := m.bypassTransition
	allOff := true
	if hasDesired {
		for _, enabled := range desired.Roles {
			if enabled {
				allOff = false
				break
			}
		}
	} else {
		for _, r := range m.roles {
			if r != nil && r.enabled {
				allOff = false
				break
			}
		}
	}
	effective := m.bypassMode
	configured := m.configuredBypassOwner
	if allOff && configured != "" {
		effective = config.BypassDirect
	}
	m.mu.Unlock()
	if transition.OperationID != key.OperationID || transition.ActivationID != key.ActivationID ||
		transition.From != key.SourceRole {
		return fmt.Errorf("stale bypass recovery transition for source %q", key.SourceRole)
	}
	if configured != "" {
		if durableMode != configured || effective != config.BypassDirect {
			return fmt.Errorf("all-off bypass recovery policy no longer matches its committed owner")
		}
	} else if durableMode != effective {
		return fmt.Errorf("bypass recovery policy changed from the committed effective owner")
	}
	target := journal.BypassHandover.TargetRole
	if journal.BypassHandover.TargetKind == routing.HandoverTargetDirect {
		target = config.BypassDirect
	} else if journal.BypassHandover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
		target = journal.BypassHandover.SourceRole
	}
	if target != "" && target != config.BypassDirect {
		if !hasDesired {
			return fmt.Errorf("bypass recovery has no durable desired-state proof for target %q", target)
		}
		if !desired.Roles[target] {
			if allOff && configured != "" {
				return fmt.Errorf("all-off bypass recovery must finish its durable drain before target %q can start", target)
			}
			return fmt.Errorf("committed bypass target %q is not enabled in durable desired state", target)
		}
		if allOff {
			return fmt.Errorf("all-off bypass recovery cannot warm target %q", target)
		}
		if err := m.warmBypassRecoveryTarget(ctx, desired, target); err != nil {
			return fmt.Errorf("warm the exact durable bypass target %q: %w", target, err)
		}
	}
	return m.resumeBypassHandoverPolicyLocked(ctx, key.SourceRole)
}

func (m *Manager) loadBypassRecoveryDesiredState(ctx context.Context) (PersistedDesiredState, bool, error) {
	m.mu.Lock()
	store := m.desiredStore
	m.mu.Unlock()
	if store == nil {
		return PersistedDesiredState{}, false, nil
	}
	desired, err := store.Load(ctx)
	if IsDesiredStateMissing(err) {
		return PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{}}, true, nil
	}
	if err != nil {
		return PersistedDesiredState{}, false, err
	}
	if desired.ActiveProfile == "" {
		desired.ActiveProfile = "default"
	}
	if desired.Roles == nil {
		desired.Roles = map[string]bool{}
	}
	return desired, true, nil
}

// warmBypassRecoveryTarget is a private startup/recovery path. It may start
// only the exact target proven by the durable handover and desired state; it
// never changes desired.json or relaxes the public ConnectRole policy.
func (m *Manager) warmBypassRecoveryTarget(ctx context.Context, desired PersistedDesiredState, target string) error {
	profile := desired.ActiveProfile
	if profile == "" {
		profile = "default"
	}
	m.mu.Lock()
	roles, profileExists := m.profileToRoles[profile]
	r, roleExists := m.roles[target]
	if !profileExists || !roleExists || r == nil || !slices.Contains(roles, target) {
		m.mu.Unlock()
		return fmt.Errorf("durable target %q is not a configured member of active profile %q", target, profile)
	}
	if !desired.Roles[target] {
		m.mu.Unlock()
		return fmt.Errorf("durable desired state does not enable target %q", target)
	}
	if r.removalPending {
		m.mu.Unlock()
		return fmt.Errorf("durable target %q is pending removal", target)
	}
	if m.activeProfile != profile {
		if m.desiredStateStatus != "" {
			m.mu.Unlock()
			return fmt.Errorf("active profile %q differs from durable recovery profile %q", m.activeProfile, profile)
		}
		m.activeProfile = profile
	}
	changed := !r.enabled
	if changed {
		r.operation++
		r.enabled = true
		m.roles[target] = r
		_ = m.product.SetRoleDesired(ctx, target, true)
		m.bumpLocked()
	}
	m.mu.Unlock()
	return m.startRoleProcess(ctx, target)
}

// ensureCheckpointOnlyBypassHandover upgrades surviving exact registry and
// activation evidence into a durable operation before recovery can write a
// route. A process-local blocker is never itself route-write authority.
func (m *Manager) ensureCheckpointOnlyBypassHandover(ctx context.Context, key bypassHandoverBlockerKey) error {
	if m.selectedRoutes == nil {
		return fmt.Errorf("checkpoint-only bypass recovery has no selected-route manager")
	}
	desired, hasDesired, err := m.loadBypassRecoveryDesiredState(ctx)
	if err != nil {
		return fmt.Errorf("load durable desired state before checkpoint-only bypass recovery: %w", err)
	}
	if !hasDesired {
		return fmt.Errorf("checkpoint-only bypass recovery has no durable desired-state proof")
	}
	profile := desired.ActiveProfile
	if profile == "" {
		profile = "default"
	}
	m.mu.Lock()
	transition := m.bypassTransition
	effective := m.bypassMode
	configured := m.configuredBypassOwner
	activeProfile := m.activeProfile
	desiredStatus := m.desiredStateStatus
	profileRoles, profileExists := m.profileToRoles[profile]
	m.mu.Unlock()
	if desiredStatus != "" && desiredStatus != "restored" {
		return fmt.Errorf("checkpoint-only bypass recovery has unresolved durable desired state: %s", desiredStatus)
	}
	if !profileExists || !slices.Contains(profileRoles, key.SourceRole) ||
		(activeProfile != "" && activeProfile != profile) {
		return fmt.Errorf("checkpoint source %q is not a member of the durable active profile %q", key.SourceRole, profile)
	}
	allOff := desiredStateAllOff(desired)
	if !allOff && !desired.Roles[key.SourceRole] {
		return fmt.Errorf("durable desired state does not enable committed source role %q", key.SourceRole)
	}
	strictMode, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("read strict owner before checkpoint-only bypass recovery: %w", err)
	}
	if strictMode == "" {
		strictMode = config.BypassDirect
	}
	if allOff && configured != "" {
		effective = config.BypassDirect
	}
	expectedTarget := key.SourceRole
	if allOff {
		expectedTarget = config.BypassDirect
		if strictMode != config.BypassDirect {
			return fmt.Errorf("all-off checkpoint recovery requires the strict direct owner before draining")
		}
	} else if strictMode != key.SourceRole {
		return fmt.Errorf("checkpoint-only source restoration found strict owner %q instead of committed source %q", strictMode, key.SourceRole)
	}
	if effective != strictMode {
		return fmt.Errorf("checkpoint-only bypass recovery strict owner %q differs from effective owner %q", strictMode, effective)
	}
	if !transition.Active || transition.From != key.SourceRole || transition.To != expectedTarget ||
		transition.ActivationID != key.ActivationID || transition.OperationID != key.OperationID {
		return fmt.Errorf("checkpoint-only recovery has no matching source-to-%s policy fence", expectedTarget)
	}
	var intents []BypassHandoverIntent
	if allOff {
		intents, err = m.selectedRoutes.PrepareBypassDirectHandover(ctx, key.SourceRole)
		if err != nil {
			return fmt.Errorf("rebuild direct-drain identities from the selected-route checkpoint: %w", err)
		}
	} else {
		intents, err = m.selectedRoutes.PrepareCommittedOwnerRestoreIntents(ctx, key.SourceRole)
		if err != nil {
			return fmt.Errorf("rebuild committed-owner identities from the selected-route checkpoint: %w", err)
		}
	}
	if len(intents) == 0 {
		return fmt.Errorf("checkpoint-only bypass recovery has no exact selected-route entries to authorize")
	}
	var operationID string
	var standalone bool
	if allOff {
		operationID, standalone, err = m.selectedRoutes.BeginBypassHandoverJournal(key.SourceRole, config.BypassDirect, intents)
		if err != nil {
			return fmt.Errorf("persist checkpoint-only direct drain before route mutation: %w", err)
		}
	} else {
		operationID, standalone, err = m.selectedRoutes.BeginCommittedOwnerRestoreJournal(key.SourceRole, intents)
		if err != nil {
			return fmt.Errorf("persist checkpoint-only committed-owner restoration before route mutation: %w", err)
		}
	}
	if !standalone || operationID == "" {
		return fmt.Errorf("checkpoint-only bypass recovery did not create its own durable operation")
	}
	newKey := bypassHandoverBlockerKey{SourceRole: key.SourceRole, OperationID: operationID, ActivationID: key.ActivationID}
	m.mu.Lock()
	if _, pending := m.bypassRecoveryOwners[key.SourceRole]; !pending ||
		!m.bypassTransition.Active || m.bypassTransition.From != key.SourceRole ||
		m.bypassTransition.To != expectedTarget || m.bypassTransition.ActivationID != key.ActivationID ||
		m.bypassTransition.OperationID != operationID {
		m.mu.Unlock()
		return fmt.Errorf("checkpoint-only bypass recovery changed while its durable operation was created")
	}
	delete(m.bypassHandoverBlockers, key)
	m.bypassHandoverBlockers[newKey] = "checkpoint-derived durable bypass handover is pending recovery"
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}
