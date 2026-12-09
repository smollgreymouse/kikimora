package control

import (
	"context"
	"fmt"

	"github.com/smollgreymouse/kikimora/toad/internal/core"
)

// managedProcessExitQuiesceProof carries the exact Process.Wait authority into
// the Quiesce step for one managed restart-recovery attempt. It is not inferred
// from a missing process handle or an unreachable control socket.
type managedProcessExitQuiesceProof struct {
	reservation          *managedRecoveryReservation
	attempt              uint64
	sourceProcess        Process
	sourcePID            int
	sourceRevision       uint64
	sourceToadGeneration uint64
	identity             managedRecoveryIdentity
}

type managedProcessExitQuiesceProofState struct {
	process        Process
	sourceRevision uint64
	toadGeneration uint64
}

type processExitQuiesceProofContextKey struct{}

func (m *Manager) processExitQuiesceProofForAttempt(
	role string,
	reservation *managedRecoveryReservation,
	attempt uint64,
) managedProcessExitQuiesceProof {
	proof := managedProcessExitQuiesceProof{
		reservation: reservation,
		attempt:     attempt,
	}
	if reservation != nil {
		proof.identity = reservation.currentIdentity()
	}

	m.mu.Lock()
	if reservation != nil {
		accepted := reservation.processExitQuiesceProof
		proof.sourceProcess = accepted.process
		proof.sourceRevision = accepted.sourceRevision
		proof.sourceToadGeneration = accepted.toadGeneration
	}
	m.mu.Unlock()
	proof.sourcePID = recoveryProcessPID(proof.sourceProcess)
	return proof
}

func (m *Manager) managedProcessExitQuiesceProofCurrent(role string, proof managedProcessExitQuiesceProof) bool {
	return m.managedProcessExitQuiesceProofError(role, proof) == nil
}

func (m *Manager) managedProcessExitQuiesceProofError(role string, proof managedProcessExitQuiesceProof) error {
	if m == nil {
		return fmt.Errorf("manager is unavailable")
	}
	if proof.reservation == nil {
		return fmt.Errorf("recovery reservation is missing")
	}
	if proof.attempt == 0 {
		return fmt.Errorf("recovery attempt is missing")
	}
	if proof.identity.Role != role {
		return fmt.Errorf("role identity changed")
	}
	if proof.sourceProcess == nil || proof.sourcePID <= 0 || recoveryProcessPID(proof.sourceProcess) != proof.sourcePID {
		return fmt.Errorf("source process identity is missing or changed")
	}
	if proof.sourceRevision != 0 && proof.sourceRevision >= proof.attempt {
		return fmt.Errorf("source exit provenance does not precede this recovery attempt")
	}
	if proof.identity != proof.reservation.currentIdentity() {
		return fmt.Errorf("managed recovery identity changed")
	}

	reservation := proof.reservation
	m.mu.Lock()
	current, exists := m.roles[role]
	productRole, productOK := m.product.Role(role)
	switch {
	case !exists || !productOK:
		m.mu.Unlock()
		return fmt.Errorf("role or product state disappeared")
	case current.process != nil:
		m.mu.Unlock()
		return fmt.Errorf("a Toad process is currently attached")
	case !current.enabled || current.removalPending:
		m.mu.Unlock()
		return fmt.Errorf("role is disabled or retiring")
	case !current.recoveryInFlight || current.recoveryReservation != reservation:
		m.mu.Unlock()
		return fmt.Errorf("recovery reservation is no longer current")
	case current.processExitFence == nil || !current.processExitFence.exitedFor(proof.sourceProcess):
		m.mu.Unlock()
		return fmt.Errorf("Wait exit fence does not match the source process")
	case reservation.processExitQuiesceProof.process != proof.sourceProcess ||
		reservation.processExitQuiesceProof.sourceRevision != proof.sourceRevision ||
		reservation.processExitQuiesceProof.toadGeneration != proof.sourceToadGeneration:
		m.mu.Unlock()
		return fmt.Errorf("accepted process-exit provenance changed")
	case reservation.action != core.ActionRestartToad || reservation.attemptRevision != proof.attempt:
		m.mu.Unlock()
		return fmt.Errorf("recovery action or attempt changed")
	case reservation.pendingAction != "":
		m.mu.Unlock()
		return fmt.Errorf("pending recovery action has not been accepted")
	case reservation.processExitRevision != 0 || reservation.processExitProcess != nil || reservation.processExitToadGeneration != 0:
		m.mu.Unlock()
		return fmt.Errorf("process exit is pending acceptance")
	case reservation.expectedProcess != nil:
		m.mu.Unlock()
		return fmt.Errorf("replacement process is already attached")
	case reservation.replacementAllowed:
		m.mu.Unlock()
		return fmt.Errorf("replacement launch is already authorized")
	case !m.managedSelectedRoles[role] || m.shuttingDown || m.suspended:
		m.mu.Unlock()
		return fmt.Errorf("managed activation is no longer eligible for recovery")
	case m.managedActivationID != proof.identity.ActivationID || m.modeGeneration != proof.identity.ModeGeneration:
		m.mu.Unlock()
		return fmt.Errorf("managed activation or mode generation changed")
	case m.underlay.Epoch != proof.identity.UnderlayEpoch:
		m.mu.Unlock()
		return fmt.Errorf("underlay epoch changed")
	case productRole.Operation != proof.identity.Operation || productRole.ToadGeneration != proof.identity.ToadGeneration:
		m.mu.Unlock()
		return fmt.Errorf("product operation or Toad generation changed")
	}
	selectedRoutes := m.selectedRoutes
	m.mu.Unlock()
	if selectedRoutes == nil {
		return fmt.Errorf("selected-route manager is unavailable")
	}
	if selectedRoutes.currentGeneration(role) != proof.identity.SelectedRouteGeneration {
		return fmt.Errorf("selected-route generation changed")
	}
	if !selectedRoutes.ownsRecoveryReservation(role, reservation) {
		return fmt.Errorf("selected-route recovery reservation is not owned")
	}
	return nil
}

// managedProcessExitReplacementProofForStart requires the current recovery
// owner to carry its exact Process.Wait proof before start preparation can
// reconcile endpoint policy. Generic retry callbacks have no such proof and
// must leave the managed replacement attempt untouched.
func (m *Manager) managedProcessExitReplacementProofForStart(
	ctx context.Context,
	role string,
) (managedProcessExitQuiesceProof, bool, error) {
	proof, proofOK := managedProcessExitQuiesceProofFromContext(ctx)

	m.mu.Lock()
	current, exists := m.roles[role]
	var reservation *managedRecoveryReservation
	if exists && current != nil {
		reservation = current.recoveryReservation
	}
	managedRestart := reservation != nil && reservation.action == core.ActionRestartToad
	m.mu.Unlock()

	if !managedRestart {
		if proofOK {
			return proof, false, fmt.Errorf("%w: managed replacement reservation is no longer current", core.ErrToadRestartPending)
		}
		return managedProcessExitQuiesceProof{}, false, nil
	}
	if !proofOK || proof.reservation != reservation {
		return managedProcessExitQuiesceProof{}, true, fmt.Errorf("%w: managed replacement requires the current Process.Wait proof", core.ErrToadRestartPending)
	}
	if ctx != nil {
		if underlay, ok := core.RecoveryAttemptUnderlay(ctx); ok && underlay.Epoch != proof.identity.UnderlayEpoch {
			return proof, true, fmt.Errorf("%w: managed replacement proof belongs to another underlay epoch", core.ErrToadRestartPending)
		}
	}
	if err := m.managedProcessExitQuiesceProofError(role, proof); err != nil {
		return proof, true, fmt.Errorf("%w: managed replacement proof is stale: %v", core.ErrToadRestartPending, err)
	}

	// These milestones must already be proven before start preparation can
	// reconcile endpoint policy. ApplyEndpoint will record the current attempt's
	// endpoint proof after reconciliation succeeds.
	m.mu.Lock()
	current, exists = m.roles[role]
	valid := exists && current != nil && current.recoveryReservation == reservation &&
		reservation.attemptRevision == proof.attempt &&
		reservation.selectedWithdrawnAttempt == proof.attempt &&
		reservation.quiescedAttempt == proof.attempt
	m.mu.Unlock()
	if !valid {
		return proof, true, fmt.Errorf("%w: managed replacement prerequisites changed before start preparation", core.ErrToadRestartPending)
	}
	return proof, true, nil
}

// managedProcessExitReplacementLaunchCurrentLocked is the final reservation
// and endpoint fence checked under Manager.mu immediately before consuming the
// one-shot launch grant and beginning the replacement generation.
func (m *Manager) managedProcessExitReplacementLaunchCurrentLocked(
	role string,
	current *role,
	proof managedProcessExitQuiesceProof,
) bool {
	if m == nil || current == nil || proof.reservation == nil {
		return false
	}
	reservation := proof.reservation
	productRole, productOK := m.product.Role(role)
	identity := reservation.currentIdentity()
	return productOK && m.roles[role] == current && current.recoveryReservation == reservation &&
		reservation.action == core.ActionRestartToad && reservation.attemptRevision == proof.attempt &&
		current.enabled && !current.removalPending && current.recoveryInFlight &&
		current.process == nil && reservation.expectedProcess == nil && !reservation.replacementAllowed &&
		identity == proof.identity &&
		current.processExitFence != nil && current.processExitFence.exitedFor(proof.sourceProcess) &&
		reservation.processExitQuiesceProof.process == proof.sourceProcess &&
		reservation.processExitQuiesceProof.sourceRevision == proof.sourceRevision &&
		reservation.processExitQuiesceProof.toadGeneration == proof.sourceToadGeneration &&
		reservation.selectedWithdrawnAttempt == proof.attempt && reservation.quiescedAttempt == proof.attempt &&
		reservation.endpointAppliedAttempt == proof.attempt && m.managedSelectedRoles[role] &&
		!m.shuttingDown && !m.suspended &&
		m.managedActivationID == identity.ActivationID && m.modeGeneration == identity.ModeGeneration &&
		m.underlay.Epoch == identity.UnderlayEpoch && productRole.Desired &&
		productRole.Operation == identity.Operation && productRole.ToadGeneration == identity.ToadGeneration &&
		productRole.Endpoint.State == "ready" &&
		productRole.Endpoint.AppliedUnderlayEpoch == identity.UnderlayEpoch
}

type managedRecoveryReplacementMilestone uint8

const (
	managedRecoverySelectedWithdrawn managedRecoveryReplacementMilestone = iota + 1
	managedRecoveryQuiesced
	managedRecoveryEndpointApplied
)

// recordManagedRecoveryReplacementMilestone binds a successful recovery step
// to the exact reservation revision whose accepted Process.Wait proof is being
// replayed. A later attempt must re-prove every step before replacement.
func (m *Manager) recordManagedRecoveryReplacementMilestone(
	role string,
	proof managedProcessExitQuiesceProof,
	milestone managedRecoveryReplacementMilestone,
) error {
	if err := m.managedProcessExitQuiesceProofError(role, proof); err != nil {
		return fmt.Errorf("managed replacement recovery proof is stale: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, exists := m.roles[role]
	productRole, productOK := m.product.Role(role)
	reservation := proof.reservation
	if !exists || !productOK || current.recoveryReservation != reservation || reservation.attemptRevision != proof.attempt ||
		reservation.action != core.ActionRestartToad || !current.recoveryInFlight || current.process != nil ||
		reservation.expectedProcess != nil || reservation.replacementAllowed || !productRole.Desired ||
		m.underlay.Epoch != proof.identity.UnderlayEpoch || productRole.Operation != proof.identity.Operation ||
		productRole.ToadGeneration != proof.identity.ToadGeneration {
		return fmt.Errorf("managed replacement recovery changed before recording step proof")
	}
	switch milestone {
	case managedRecoverySelectedWithdrawn:
		reservation.selectedWithdrawnAttempt = proof.attempt
	case managedRecoveryQuiesced:
		reservation.quiescedAttempt = proof.attempt
	case managedRecoveryEndpointApplied:
		if productRole.Endpoint.State != "ready" || productRole.Endpoint.AppliedUnderlayEpoch != proof.identity.UnderlayEpoch {
			return fmt.Errorf("endpoint policy is not proven for the current recovery underlay")
		}
		reservation.endpointAppliedAttempt = proof.attempt
	default:
		return fmt.Errorf("unknown managed replacement recovery milestone %d", milestone)
	}
	return nil
}

func managedProcessExitQuiesceProofFromContext(ctx context.Context) (managedProcessExitQuiesceProof, bool) {
	if ctx == nil {
		return managedProcessExitQuiesceProof{}, false
	}
	proof, ok := ctx.Value(processExitQuiesceProofContextKey{}).(managedProcessExitQuiesceProof)
	return proof, ok && proof.reservation != nil && proof.attempt != 0
}

func withManagedProcessExitQuiesceProof(ctx context.Context, proof managedProcessExitQuiesceProof) context.Context {
	return context.WithValue(ctx, processExitQuiesceProofContextKey{}, proof)
}
