package control

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"

	"github.com/smollgreymouse/kikimora/toad/internal/platform"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

// SelectedRouteManager side of the reconciler contract (08D1 §10): the
// observation-sequence fast-path gate, the invalidation handlers, the
// integrity quarantine (§31.21) and the audit diagnostics counters.

// setObservation carries the §31.9 sequence source; SetRoutes installs it
// when the platform implements SelectedRouteObservation.
func (m *SelectedRouteManager) attachObservation() {
	if observation, ok := m.routes.(platform.SelectedRouteObservation); ok {
		m.observation = observation
	}
}

// fastPathAllowed reports whether the zero-I/O fast path may run (§31.9):
// an event that has reached the process disables it until that event is
// processed.
func (m *SelectedRouteManager) fastPathAllowed() bool {
	if m.observation == nil {
		return true
	}
	return m.processedSequence.Load() == m.observation.CurrentSelectedRouteSequence()
}

// noteProcessedSequence advances the processed gate after handling events
// or audits.
func (m *SelectedRouteManager) noteProcessedSequence(sequence uint64) {
	if sequence > m.processedSequence.Load() {
		m.processedSequence.Store(sequence)
	}
}

// SetRouteAuthorityReady opens the §31.11 gate; production calls it from
// the reconciler after the initial stable audit, tests call it directly.
func (m *SelectedRouteManager) SetRouteAuthorityReady() {
	m.authorityReady.Store(true)
}

// ClearAllVerification drops every role's tokens: Full invalidation,
// observer loss and audit failure all use it (§5.2, §10.4, §31.10).
func (m *SelectedRouteManager) ClearAllVerification() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, state := range m.roles {
		state.verification = nil
	}
}

// clearVerificationForPrefix drops the tokens whose identity matches the
// prefix family; a prefix invalidation only affects that prefix (§31.9).
func (m *SelectedRouteManager) clearVerificationForPrefix(prefix netip.Prefix) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, state := range m.roles {
		delete(state.verification, prefix)
	}
}

// clearVerificationForIfindex drops the tokens whose selected Desired/Owned
// uses the ifindex (§10.2).
func (m *SelectedRouteManager) clearVerificationForIfindex(ifindex int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, state := range m.roles {
		for prefix, token := range state.verification {
			if token.Identity.IfIndex == ifindex {
				delete(state.verification, prefix)
			}
		}
	}
}

// mintVerificationToken stores the zero-I/O proof for an exactly verified
// record (§5.2).
func (m *SelectedRouteManager) mintVerificationToken(role string, entry routing.SelectedRoute) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.roles[role]
	if !ok {
		return
	}
	if state.verification == nil {
		state.verification = make(map[netip.Prefix]selectedVerification)
	}
	state.verification[entry.Prefix] = selectedVerification{
		ToadGeneration:  entry.ToadGeneration,
		RouteGeneration: state.routeGeneration,
		Identity:        entry.Desired,
	}
}

// recordObserverError / recordAudit* / recordDriftRepair keep the §10.6
// diagnostics counters.
func (m *SelectedRouteManager) recordObserverError() { m.observerErrors.Add(1) }
func (m *SelectedRouteManager) recordAuditSkipped()  { m.auditSkippedBusy.Add(1) }
func (m *SelectedRouteManager) recordDriftRepair()   { m.driftRepairs.Add(1) }

func (m *SelectedRouteManager) recordAudit(failed bool) {
	m.audits.Add(1)
	if failed {
		m.auditFailures.Add(1)
	}
}

// handlePrefixInvalidation applies the §10.2/§47.3 prefix rules: applyMu is
// taken per affected role, the record is re-loaded under the lock, and every
// mutation goes through the canonical transactions. Returns an error when a
// targeted transaction fails — the caller keeps the event unclaimed.
func (m *SelectedRouteManager) handlePrefixInvalidation(ctx context.Context, prefix netip.Prefix) error {
	m.clearVerificationForPrefix(prefix)

	var firstErr error
	for _, role := range m.owner.managedRoleNames() {
		m.mu.Lock()
		state := m.roleState(role)
		restorePending := state.restorePending
		frozen := state.frozen
		quarantined := state.integrityQuarantined
		m.mu.Unlock()

		state.applyMu.Lock()
		record, ok := m.registryEntry(role, prefix)
		if !ok {
			state.applyMu.Unlock()
			continue
		}
		if restorePending && record.Park != nil {
			// The recovery engine owns the prefix; observe only (§10.2).
			state.applyMu.Unlock()
			if m.owner != nil {
				m.owner.requestManagedSelectedRecovery(role, "prefix invalidation on a checkpointed managed park")
			}
			return nil
		}
		if quarantined {
			// §31.21: quarantined roles observe only.
			state.applyMu.Unlock()
			continue
		}
		deferred, deferErr := m.bypassHandoverAuditDeferred(role, *record)
		if deferErr != nil {
			state.applyMu.Unlock()
			return deferErr
		}
		if deferred {
			// The handover owns the exact target prefix until its park removal
			// is durably proven; other roles/prefixes remain independently
			// eligible for invalidation handling.
			state.applyMu.Unlock()
			continue
		}
		if frozen && !restorePending {
			state.applyMu.Unlock()
			continue
		}
		var err error
		switch record.State {
		case routing.SelectedRetiring:
			err = m.retireRecordLocked(ctx, role, prefix)
		case routing.SelectedPending, routing.SelectedApplying:
			_, err = m.reconcileRecordLocked(ctx, role, prefix, "prefix invalidation")
		case routing.SelectedActive:
			// §47.3: an Active prefix event is classified/live-observed
			// through the same canonical proof (BeginRepair if the row is
			// actually gone, plain re-verify if present).
			_, err = m.reconcileRecordLocked(ctx, role, prefix, "prefix invalidation re-verify")
		}
		state.applyMu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// handleInterfaceInvalidation applies the §10.2/§37.9 interface rules:
// tokens on that ifindex clear and the full managed recovery is requested
// for every affected managed role.
func (m *SelectedRouteManager) handleInterfaceInvalidation(ctx context.Context, ifindex int) error {
	m.clearVerificationForIfindex(ifindex)
	_ = ctx
	for _, role := range m.owner.managedRoleNames() {
		m.mu.Lock()
		state, ok := m.roles[role]
		quarantined := ok && state.integrityQuarantined
		m.mu.Unlock()
		if quarantined {
			// §37.9: a quarantined role observes only — no recovery loop.
			continue
		}
		// §37.9: every affected managed role requests the full managed
		// recovery sequence; the observer never rebinds records to an
		// arbitrary current interface before Rebind.
		if m.owner != nil {
			m.owner.requestManagedSelectedRecovery(role, "managed interface identity changed")
		}
	}
	return nil
}

// failSelectedRouteIntegrity enters the §31.21 quarantine: freeze, record,
// clear tokens, stop automatic recovery retries, publish the incident —
// and never delete or replace the foreign row.
func (m *Manager) failSelectedRouteIntegrity(role string, err error) {
	if m.selectedRoutes == nil {
		return
	}
	m.selectedRoutes.mu.Lock()
	state := m.selectedRoutes.roleState(role)
	state.frozen = true
	state.integrityQuarantined = true
	state.integrityReason = err.Error()
	state.recoveryOwner = nil
	state.recoveryProofRequired = false
	state.recoveryProofReason = ""
	state.verification = nil
	m.selectedRoutes.mu.Unlock()
	// The product surface learns the incident through the role's last
	// error; the Toad process is not killed (§31.21) and no resource is
	// released.
	m.product.SetRoleDiagnostic(role, fmt.Sprintf("selected-route integrity: %v", err))
}

// selectedRolesQuarantined reads the quarantine flag (m.mu held).
func (m *SelectedRouteManager) selectedRolesQuarantined(role string) bool {
	return m.roleState(role).integrityQuarantined
}

// retryQuarantinedRole performs the read-only §37.10 proof. It deliberately
// leaves quarantine and freeze untouched; Manager transfers that freeze only
// after the recovery worker has been accepted.
func (m *SelectedRouteManager) retryQuarantinedRole(ctx context.Context, role string) (managedRecoveryIdentity, error) {
	m.mu.Lock()
	state := m.roleState(role)
	quarantined := state.integrityQuarantined
	proofRequired := state.recoveryProofRequired
	frozen := state.frozen
	owner := state.recoveryOwner
	generation := state.routeGeneration
	routes, routesResolved := m.routes, m.routesResolved
	registry := m.registry
	roleRuntime := m.roleRuntime
	activationFence := m.activationFence
	m.mu.Unlock()
	if !quarantined && !proofRequired {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q does not require a fresh selected-route proof", role)
	}
	if !frozen || owner != nil {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q selected-route freeze is owned by another operation", role)
	}
	if !routesResolved || routes == nil {
		return managedRecoveryIdentity{}, fmt.Errorf("this platform has no selected-route writer")
	}
	if registry == nil || roleRuntime == nil || activationFence == nil {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q has no selected-route identity authority", role)
	}
	runtime, runtimeOK := roleRuntime(role)
	if !runtimeOK || runtime.ToadGeneration == 0 {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q has no current Toad generation", role)
	}
	fence, fenceOK := activationFence(role)
	if !fenceOK || fence.ActivationID == "" || fence.ModeGeneration == 0 {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q has no current managed activation fence", role)
	}
	snapshot, err := routes.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return managedRecoveryIdentity{}, err
	}
	entries := registry.Snapshot(role)
	if len(entries) == 0 {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q has no registered selected routes to prove", role)
	}
	for _, entry := range entries {
		if entry.RouteGeneration != generation || entry.ToadGeneration != runtime.ToadGeneration {
			return managedRecoveryIdentity{}, fmt.Errorf("selected route %s belongs to a stale Toad or route generation", entry.Prefix)
		}
		action, err := routing.PlanSelectedRoute(snapshot[entry.Prefix], &entry)
		if err != nil {
			// Reuse the normal exact ownership classifier: foreign forwarding
			// rows and parks without checkpoint-authorized identity both keep
			// the role quarantined (§31.21).
			return managedRecoveryIdentity{}, fmt.Errorf("integrity conflict remains on %s: %w", entry.Prefix, err)
		}
		if action != routing.SelectedActionNone {
			// An incomplete/missing exact route is not proof that the original
			// conflict disappeared; recovery must keep the quarantine closed.
			return managedRecoveryIdentity{}, fmt.Errorf("selected route %s is not exactly restored (action %d)", entry.Prefix, action)
		}
	}
	currentRuntime, currentRuntimeOK := roleRuntime(role)
	currentFence, currentFenceOK := activationFence(role)
	m.mu.Lock()
	state = m.roleState(role)
	stillCurrent := state.frozen && state.routeGeneration == generation &&
		state.integrityQuarantined == quarantined && state.recoveryProofRequired == proofRequired &&
		state.recoveryOwner == nil && state.inFlight == 0
	m.mu.Unlock()
	if !stillCurrent || !currentRuntimeOK || currentRuntime.ToadGeneration != runtime.ToadGeneration ||
		!currentFenceOK || currentFence != fence {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q identity changed during selected-route proof", role)
	}
	return managedRecoveryIdentity{
		Role:                    role,
		ActivationID:            fence.ActivationID,
		ModeGeneration:          fence.ModeGeneration,
		SelectedRouteGeneration: generation,
		ToadGeneration:          runtime.ToadGeneration,
	}, nil
}

func (m *SelectedRouteManager) verifyOwnedRecoveryProof(ctx context.Context, identity managedRecoveryIdentity, reservation *managedRecoveryReservation) error {
	m.mu.Lock()
	state := m.roleState(identity.Role)
	owned := state.frozen && !state.integrityQuarantined && !state.recoveryProofRequired &&
		state.recoveryOwner == reservation && state.routeGeneration == identity.SelectedRouteGeneration && state.inFlight == 0
	routes, routesResolved := m.routes, m.routesResolved
	registry := m.registry
	roleRuntime := m.roleRuntime
	activationFence := m.activationFence
	m.mu.Unlock()
	if !owned {
		return fmt.Errorf("role %q recovery no longer owns its frozen selected routes", identity.Role)
	}
	if !routesResolved || routes == nil || registry == nil || roleRuntime == nil || activationFence == nil {
		return fmt.Errorf("role %q selected-route proof authority is unavailable", identity.Role)
	}
	runtime, runtimeOK := roleRuntime(identity.Role)
	fence, fenceOK := activationFence(identity.Role)
	if !runtimeOK || !fenceOK || runtime.ToadGeneration != identity.ToadGeneration ||
		fence.ActivationID != identity.ActivationID || fence.ModeGeneration != identity.ModeGeneration {
		return fmt.Errorf("role %q recovery identity changed before route proof", identity.Role)
	}
	snapshot, err := routes.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return err
	}
	entries := registry.Snapshot(identity.Role)
	if len(entries) == 0 {
		return fmt.Errorf("role %q has no registered selected routes to prove", identity.Role)
	}
	for _, entry := range entries {
		if entry.RouteGeneration != identity.SelectedRouteGeneration || entry.ToadGeneration != identity.ToadGeneration {
			return fmt.Errorf("selected route %s belongs to a stale Toad or route generation", entry.Prefix)
		}
		action, err := routing.PlanSelectedRoute(snapshot[entry.Prefix], &entry)
		if err != nil {
			return fmt.Errorf("selected route %s failed exact recovery proof: %w", entry.Prefix, err)
		}
		if action != routing.SelectedActionNone {
			return fmt.Errorf("selected route %s is not exactly restored after recovery (action %d)", entry.Prefix, action)
		}
	}
	currentRuntime, currentRuntimeOK := roleRuntime(identity.Role)
	currentFence, currentFenceOK := activationFence(identity.Role)
	if !currentRuntimeOK || !currentFenceOK || currentRuntime.ToadGeneration != identity.ToadGeneration ||
		currentFence.ActivationID != identity.ActivationID || currentFence.ModeGeneration != identity.ModeGeneration ||
		!m.ownsRecoveryFreeze(identity.Role, reservation) {
		return fmt.Errorf("role %q recovery identity changed during route proof", identity.Role)
	}
	return nil
}

func (m *SelectedRouteManager) recoveryStatus(role string) (quarantined, proofRequired bool, reason string, owner *managedRecoveryReservation) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.roleState(role)
	return state.integrityQuarantined, state.recoveryProofRequired, state.recoveryProofReason, state.recoveryOwner
}

func (m *SelectedRouteManager) transferRecoveryFreeze(role string, reservation *managedRecoveryReservation) bool {
	if reservation == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.roleState(role)
	identity := reservation.identity
	if !state.frozen || state.inFlight != 0 || state.recoveryOwner != nil ||
		state.routeGeneration != identity.SelectedRouteGeneration ||
		(!state.integrityQuarantined && !state.recoveryProofRequired) {
		return false
	}
	state.integrityQuarantined = false
	state.integrityReason = ""
	state.recoveryProofRequired = false
	state.recoveryProofReason = ""
	state.recoveryOwner = reservation
	return true
}

func (m *SelectedRouteManager) ownsRecoveryFreeze(role string, reservation *managedRecoveryReservation) bool {
	if reservation == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.roleState(role)
	return state.frozen && !state.integrityQuarantined && !state.recoveryProofRequired &&
		state.recoveryOwner == reservation && state.routeGeneration == reservation.identity.SelectedRouteGeneration
}

func (m *SelectedRouteManager) ownsRecoveryReservation(role string, reservation *managedRecoveryReservation) bool {
	if reservation == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.roleState(role)
	return state.frozen && state.recoveryOwner == reservation
}

// reserveProcessExitFreeze closes selected-route admission and assigns the
// recovery token before Manager.wait makes the dead process handle unavailable
// to RetryRole. A role with no selected ownership does not need this path.
func (m *SelectedRouteManager) reserveProcessExitFreeze(
	ctx context.Context,
	role string,
	reservation *managedRecoveryReservation,
) ([]routing.SelectedRoute, uint64, bool, error) {
	if reservation == nil {
		return nil, 0, true, fmt.Errorf("managed process-exit recovery reservation is missing")
	}
	m.mu.Lock()
	state := m.roleState(role)
	generation := state.routeGeneration
	entries := m.registry.Snapshot(role)
	if len(entries) == 0 && !state.frozen && state.recoveryOwner == nil &&
		!state.integrityQuarantined && !state.recoveryProofRequired {
		m.mu.Unlock()
		return nil, generation, false, nil
	}
	if state.frozen || state.recoveryOwner != nil || state.integrityQuarantined || state.recoveryProofRequired {
		m.mu.Unlock()
		return nil, generation, true, fmt.Errorf("role %q selected-route admission is already frozen or quarantined", role)
	}
	if generation != reservation.identity.SelectedRouteGeneration {
		state.frozen = true
		state.recoveryProofRequired = true
		state.recoveryProofReason = "selected-route generation changed before unexpected Toad exit recovery"
		m.mu.Unlock()
		return nil, generation, true, fmt.Errorf("role %q selected-route generation changed before process-exit recovery", role)
	}
	state.frozen = true
	zero := state.inFlightZero
	m.mu.Unlock()

	if zero != nil {
		select {
		case <-zero:
		case <-ctx.Done():
			m.markProcessExitProofRequired(role, "selected-route drain timed out after unexpected Toad exit")
			return nil, generation, true, ctx.Err()
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	state = m.roleState(role)
	if !state.frozen || state.inFlight != 0 || state.recoveryOwner != nil ||
		state.integrityQuarantined || state.recoveryProofRequired || state.routeGeneration != generation {
		state.frozen = true
		state.recoveryProofRequired = true
		state.recoveryProofReason = "selected-route identity changed while draining unexpected Toad exit"
		return nil, state.routeGeneration, true, fmt.Errorf("role %q selected-route identity changed while draining", role)
	}
	entries = m.registry.Snapshot(role)
	if len(entries) == 0 {
		state.frozen = true
		state.recoveryProofRequired = true
		state.recoveryProofReason = "selected-route ownership disappeared during unexpected Toad exit"
		return nil, state.routeGeneration, true, fmt.Errorf("role %q selected-route ownership disappeared while draining", role)
	}
	state.recoveryOwner = reservation
	return entries, state.routeGeneration, true, nil
}

func (m *SelectedRouteManager) markProcessExitProofRequired(role, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.roleState(role)
	state.frozen = true
	if state.recoveryOwner == nil && !state.integrityQuarantined {
		state.recoveryProofRequired = true
		state.recoveryProofReason = reason
	}
}

func (m *SelectedRouteManager) requireFreshRecoveryProof(role string, reservation *managedRecoveryReservation, reason string) bool {
	if reservation == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.roleState(role)
	if state.recoveryOwner != reservation {
		return false
	}
	state.recoveryOwner = nil
	if !state.integrityQuarantined {
		state.recoveryProofRequired = true
		state.recoveryProofReason = reason
	}
	state.frozen = true
	return true
}

func (m *SelectedRouteManager) nextRecoveryGeneration(role string, reservation *managedRecoveryReservation) (uint64, bool) {
	if reservation == nil {
		return 0, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.roleState(role)
	if !state.frozen || state.integrityQuarantined || state.recoveryProofRequired ||
		state.recoveryOwner != reservation || state.inFlight != 0 ||
		state.routeGeneration != reservation.identity.SelectedRouteGeneration {
		return state.routeGeneration, false
	}
	return state.routeGeneration + 1, true
}

// finalizeRecovery commits the owner-controlled product Ready transition while
// holding the selected-route admission lock, then releases the freeze before
// any new Ensure can enter. The callback runs only after route and publication
// proof has completed and the new publication generation is stored.
func (m *SelectedRouteManager) finalizeRecovery(
	role string,
	reservation *managedRecoveryReservation,
	generation uint64,
	revalidate func() bool,
	commitReady func() bool,
) bool {
	if reservation == nil || revalidate == nil || commitReady == nil {
		recoveryTrace("selected-recovery-finalize-rejected role=%q failed=missing-reservation-or-commit-callback reservation=%p revalidate_present=%t commit_ready_present=%t", role, reservation, revalidate != nil, commitReady != nil)
		return false
	}
	m.mu.Lock()
	state := m.roleState(role)
	frozen := state.frozen
	quarantined := state.integrityQuarantined
	proofRequired := state.recoveryProofRequired
	ownerMatches := state.recoveryOwner == reservation
	inFlight := state.inFlight
	processExitFence := state.processExitFence
	processExitFenceExited := processExitFence != nil && processExitFence.exited.Load()
	currentRouteGeneration := state.routeGeneration
	identityRouteGeneration := reservation.identity.SelectedRouteGeneration
	if !frozen || quarantined || proofRequired || !ownerMatches || inFlight != 0 ||
		processExitFenceExited || currentRouteGeneration != identityRouteGeneration ||
		generation != identityRouteGeneration+1 {
		failed := ""
		switch {
		case !frozen:
			failed = "not-frozen"
		case quarantined:
			failed = "integrity-quarantined"
		case proofRequired:
			failed = "fresh-recovery-proof-required"
		case !ownerMatches:
			failed = "recovery-owner-mismatch"
		case inFlight != 0:
			failed = "selected-route-io-in-flight"
		case processExitFenceExited:
			failed = "process-exit-fence-exited"
		case currentRouteGeneration != identityRouteGeneration:
			failed = "route-generation-mismatch"
		case generation != identityRouteGeneration+1:
			failed = "publication-generation-not-next"
		}
		recoveryTrace("selected-recovery-finalize-rejected role=%q reservation=%p failed=%q frozen=%t quarantined=%t proof_required=%t owner_matches=%t inflight=%d process_exit_fence_present=%t process_exit_fence_exited=%t current_route_generation=%d identity_route_generation=%d requested_generation=%d", role, reservation, failed, frozen, quarantined, proofRequired, ownerMatches, inFlight, processExitFence != nil, processExitFenceExited, currentRouteGeneration, identityRouteGeneration, generation)
		m.mu.Unlock()
		return false
	}
	m.mu.Unlock()

	oldCheckpoint, preparedCheckpoint, checkpointErr := m.persistRecoveryCheckpoint(role, reservation, currentRouteGeneration, generation)
	if checkpointErr != nil {
		if errors.Is(checkpointErr, errRecoveryCheckpointConflict) {
			m.mu.Lock()
			state = m.roleState(role)
			if state.recoveryOwner == reservation {
				state.integrityQuarantined = true
				state.integrityReason = checkpointErr.Error()
				state.verification = nil
			}
			m.mu.Unlock()
		}
		recoveryTrace("selected-recovery-finalize-rejected role=%q reservation=%p failed=checkpoint-persist error=%q current_route_generation=%d requested_generation=%d", role, reservation, checkpointErr, currentRouteGeneration, generation)
		return false
	}
	if !revalidate() {
		recoveryTrace("selected-recovery-finalize-rejected role=%q reservation=%p failed=post-checkpoint-proof-revalidation-false current_route_generation=%d requested_generation=%d", role, reservation, currentRouteGeneration, generation)
		return false
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	state = m.roleState(role)
	frozen = state.frozen
	quarantined = state.integrityQuarantined
	proofRequired = state.recoveryProofRequired
	ownerMatches = state.recoveryOwner == reservation
	inFlight = state.inFlight
	processExitFence = state.processExitFence
	processExitFenceExited = processExitFence != nil && processExitFence.exited.Load()
	currentRouteGeneration = state.routeGeneration
	if !frozen || quarantined || proofRequired || !ownerMatches || inFlight != 0 ||
		processExitFenceExited || currentRouteGeneration != identityRouteGeneration ||
		generation != identityRouteGeneration+1 {
		recoveryTrace("selected-recovery-finalize-rejected role=%q reservation=%p failed=post-checkpoint-reservation-recheck frozen=%t quarantined=%t proof_required=%t owner_matches=%t inflight=%d process_exit_fence_present=%t process_exit_fence_exited=%t current_route_generation=%d identity_route_generation=%d requested_generation=%d", role, reservation, frozen, quarantined, proofRequired, ownerMatches, inFlight, processExitFence != nil, processExitFenceExited, currentRouteGeneration, identityRouteGeneration, generation)
		return false
	}
	if !reflect.DeepEqual(m.registry.Snapshot(role), oldCheckpoint.Entries) {
		state.integrityQuarantined = true
		state.integrityReason = "selected-route registry changed after recovery checkpoint preparation"
		state.verification = nil
		recoveryTrace("selected-recovery-finalize-rejected role=%q reservation=%p failed=registry-changed-after-checkpoint current_route_generation=%d requested_generation=%d", role, reservation, currentRouteGeneration, generation)
		return false
	}
	if err := m.registry.RestoreRole(preparedCheckpoint); err != nil {
		state.integrityQuarantined = true
		state.integrityReason = fmt.Sprintf("apply prepared selected-route recovery registry: %v", err)
		state.verification = nil
		recoveryTrace("selected-recovery-finalize-rejected role=%q reservation=%p failed=registry-commit error=%q current_route_generation=%d requested_generation=%d", role, reservation, err, currentRouteGeneration, generation)
		return false
	}
	previousVerification := state.verification
	state.routeGeneration = generation
	if !commitReady() {
		rollbackErr := m.registry.RestoreRole(oldCheckpoint)
		state.routeGeneration = currentRouteGeneration
		state.verification = previousVerification
		if rollbackErr != nil {
			state.integrityQuarantined = true
			state.integrityReason = fmt.Sprintf("rollback selected-route recovery registry after failed publication commit: %v", rollbackErr)
		}
		recoveryTrace("selected-recovery-finalize-rejected role=%q reservation=%p failed=commit-ready-callback-false frozen=%t owner_matches=%t current_route_generation=%d identity_route_generation=%d requested_generation=%d rollback_error=%q", role, reservation, frozen, ownerMatches, currentRouteGeneration, identityRouteGeneration, generation, rollbackErr)
		return false
	}
	state.verification = nil
	state.frozen = false
	state.recoveryOwner = nil
	state.recoveryProofRequired = false
	state.recoveryProofReason = ""
	m.cond.Broadcast()
	return true
}
