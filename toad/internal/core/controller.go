package core

import (
	"context"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

// ControllerAPI is the narrow contract consumed by the local API adapter.
type ControllerAPI interface {
	SetRoleDesired(context.Context, string, bool) error
	Snapshot() Snapshot
	WaitForRevision(context.Context, uint64) (Snapshot, error)
}

// Role returns a copy of one product role for a recovery coordinator.
func (c *Controller) Role(role string) (RoleRuntime, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	return r, ok
}

// SetRecovery records progress produced by a driver without exposing the
// controller's mutable maps to adapters.
func (c *Controller) SetRecovery(role string, recovery RecoveryState, state RoleState, reason string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok {
		recoveryTraceState("set-recovery-rejected role=%q requested_operation=%d requested_epoch=%d requested_state=%q role_exists=false", role, recovery.Operation, recovery.Epoch, state)
		return false
	}
	previousState := r.State
	// NextRetryAt is written by the supervision timers through
	// SetRetrySchedule; a recovery transaction must not wipe a retry that is
	// still armed.
	retryAt := r.Recovery.NextRetryAt
	r.Recovery = recovery
	r.Recovery.NextRetryAt = retryAt
	r.State = state
	r.Reason = reason
	c.roles[role] = r
	recoveryTraceState("set-recovery role=%q operation=%d generation=%d underlay_epoch=%d recovery_operation=%d recovery_epoch=%d previous_state=%q state=%q reason=%q", role, r.Operation, r.ToadGeneration, c.underlay.Epoch, recovery.Operation, recovery.Epoch, previousState, r.State, reason)
	c.bump()
	return true
}

// CommitManagedRecoveryReady atomically commits the new publication generation
// and Ready state for an owner-managed selected-route retry. It also clears the
// completed recovery step so Ready cannot retain stale in-progress recovery
// status. The caller must hold the selected-route admission lock while it invokes
// this method, so new selected-route work cannot observe Ready before the
// corresponding generation is committed.
func (c *Controller) CommitManagedRecoveryReady(
	role string,
	operation, toadGeneration, underlayEpoch uint64,
	previousPublicationGeneration, publicationGeneration uint64,
) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	failed := ""
	switch {
	case !ok:
		failed = "role-missing"
	case !r.Desired:
		failed = "role-not-desired"
	case r.State != RoleRecovering:
		failed = "role-not-recovering"
	case r.Operation != operation:
		failed = "operation-mismatch"
	case r.ToadGeneration != toadGeneration:
		failed = "role-toad-generation-mismatch"
	case r.Toad.Generation != toadGeneration:
		failed = "snapshot-toad-generation-mismatch"
	case !r.Toad.RouteReady:
		failed = "toad-route-not-ready"
	case c.underlay.Epoch != underlayEpoch:
		failed = "underlay-epoch-mismatch"
	case r.ValidatedEpoch != underlayEpoch:
		failed = "validated-epoch-mismatch"
	case !r.Validation.Healthy:
		failed = "validation-unhealthy"
	case !r.Publication.Published:
		failed = "publication-not-published"
	case r.Publication.Generation != previousPublicationGeneration:
		failed = "previous-publication-generation-mismatch"
	case publicationGeneration != previousPublicationGeneration+1:
		failed = "publication-generation-not-next"
	}
	if failed != "" {
		recoveryTraceState("commit-managed-recovery-ready-rejected role=%q failed=%q role_exists=%t desired=%t state=%q operation=%d expected_operation=%d toad_generation=%d expected_toad_generation=%d snapshot_generation=%d route_ready=%t underlay_epoch=%d expected_underlay_epoch=%d validated_epoch=%d validation_healthy=%t publication_published=%t publication_generation=%d expected_previous_publication_generation=%d requested_publication_generation=%d",
			role, failed, ok, r.Desired, r.State, r.Operation, operation, r.ToadGeneration, toadGeneration, r.Toad.Generation, r.Toad.RouteReady,
			c.underlay.Epoch, underlayEpoch, r.ValidatedEpoch, r.Validation.Healthy, r.Publication.Published, r.Publication.Generation,
			previousPublicationGeneration, publicationGeneration)
		return false
	}
	r.Publication.Generation = publicationGeneration
	r.State = RoleReady
	r.Reason = "recovery complete"
	r.LastError = ""
	r.Recovery.Step = ""
	r.Recovery.LastError = ""
	c.roles[role] = r
	c.bump()
	return true
}

// SetRetrySchedule publishes when the core will next act on a role on its own
// (process restart backoff, pending start retry or recovery retry). A zero time
// clears the schedule. The snapshot otherwise reported a zero timestamp, which
// read as "retry at year 1" for a role that was in fact waiting.
func (c *Controller) SetRetrySchedule(role string, next time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok {
		return false
	}
	if next.IsZero() {
		r.Recovery.NextRetryAt = nil
	} else {
		at := next.UTC()
		r.Recovery.NextRetryAt = &at
	}
	c.roles[role] = r
	c.bump()
	return true
}

// BeginValidation snapshots every identity that makes a validation result
// authoritative. A later completion is accepted only while all four fields
// still match the live desired role.
func (c *Controller) BeginValidation(role string) (ValidationToken, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok || !r.Desired || r.ToadGeneration == 0 || !r.Toad.RouteReady ||
		c.underlay.Epoch == 0 || (c.underlay.IPv4 == nil && c.underlay.IPv6 == nil) {
		return ValidationToken{}, false
	}
	token := ValidationToken{
		Role:           role,
		Operation:      r.Operation,
		ToadGeneration: r.ToadGeneration,
		UnderlayEpoch:  c.underlay.Epoch,
	}
	r.State = RoleValidating
	r.Reason = "validation requested"
	c.roles[role] = r
	c.bump()
	return token, true
}

// CompleteValidation commits only a result bound to the same desired operation,
// Toad process generation and underlay epoch that BeginValidation observed.
func (c *Controller) CompleteValidation(token ValidationToken, result toadctl.ValidationResult) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[token.Role]
	if !ok || !r.Desired || !r.Toad.RouteReady ||
		r.Operation != token.Operation ||
		r.ToadGeneration != token.ToadGeneration ||
		c.underlay.Epoch != token.UnderlayEpoch {
		recoveryTraceState("complete-validation-rejected role=%q token_operation=%d token_generation=%d token_epoch=%d role_exists=%t desired=%t route_ready=%t current_operation=%d current_generation=%d current_epoch=%d state=%q healthy=%t reason=%q", token.Role, token.Operation, token.ToadGeneration, token.UnderlayEpoch, ok, r.Desired, r.Toad.RouteReady, r.Operation, r.ToadGeneration, c.underlay.Epoch, r.State, result.Healthy, result.Reason)
		return false
	}
	previousState := r.State
	reason := result.Reason
	r.Validation = result
	if result.Healthy {
		r.State = RoleReady
		r.ValidatedEpoch = token.UnderlayEpoch
		r.LastError = ""
		if reason == "" {
			reason = "validation complete"
		}
	} else {
		r.State = RoleFailed
		r.ValidatedEpoch = 0
		if reason == "" {
			reason = "validation failed"
		}
		r.LastError = reason
	}
	r.Reason = reason
	c.roles[token.Role] = r
	recoveryTraceState("complete-validation role=%q token_operation=%d token_generation=%d token_epoch=%d previous_state=%q state=%q healthy=%t", token.Role, token.Operation, token.ToadGeneration, token.UnderlayEpoch, previousState, r.State, result.Healthy)
	c.bump()
	return true
}

// CompleteValidationDeferredReady stores a healthy validation result without
// promoting the role to Ready. A managed recovery reservation owns that final
// promotion after its route and publication proof is committed atomically.
func (c *Controller) CompleteValidationDeferredReady(token ValidationToken, result toadctl.ValidationResult) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[token.Role]
	if !result.Healthy || !ok || !r.Desired || !r.Toad.RouteReady ||
		r.Operation != token.Operation ||
		r.ToadGeneration != token.ToadGeneration ||
		c.underlay.Epoch != token.UnderlayEpoch || r.State != RoleValidating {
		recoveryTraceState("complete-validation-deferred-ready-rejected role=%q token_operation=%d token_generation=%d token_epoch=%d role_exists=%t desired=%t route_ready=%t current_operation=%d current_generation=%d current_epoch=%d state=%q healthy=%t reason=%q", token.Role, token.Operation, token.ToadGeneration, token.UnderlayEpoch, ok, r.Desired, r.Toad.RouteReady, r.Operation, r.ToadGeneration, c.underlay.Epoch, r.State, result.Healthy, result.Reason)
		return false
	}
	previousState := r.State
	reason := result.Reason
	r.Validation = result
	r.State = RoleRecovering
	r.ValidatedEpoch = token.UnderlayEpoch
	r.LastError = ""
	if reason == "" {
		reason = "validation complete; managed recovery finalization pending"
	}
	r.Reason = reason
	c.roles[token.Role] = r
	recoveryTraceState("complete-validation-deferred-ready role=%q token_operation=%d token_generation=%d token_epoch=%d previous_state=%q state=%q healthy=%t", token.Role, token.Operation, token.ToadGeneration, token.UnderlayEpoch, previousState, r.State, result.Healthy)
	c.bump()
	return true
}

// CompleteValidationPending records a current, authoritative validation
// result that is temporarily unhealthy without exposing the role as terminal
// Failed. The same operation/generation/underlay guards as CompleteValidation
// apply; a later healthy validation may promote the role to Ready.
func (c *Controller) CompleteValidationPending(token ValidationToken, result toadctl.ValidationResult) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[token.Role]
	if !ok || !r.Desired || !r.Toad.RouteReady ||
		r.Operation != token.Operation ||
		r.ToadGeneration != token.ToadGeneration ||
		c.underlay.Epoch != token.UnderlayEpoch {
		recoveryTraceState("complete-validation-pending-rejected role=%q token_operation=%d token_generation=%d token_epoch=%d role_exists=%t desired=%t route_ready=%t current_operation=%d current_generation=%d current_epoch=%d state=%q reason=%q", token.Role, token.Operation, token.ToadGeneration, token.UnderlayEpoch, ok, r.Desired, r.Toad.RouteReady, r.Operation, r.ToadGeneration, c.underlay.Epoch, r.State, result.Reason)
		return false
	}
	reason := result.Reason
	if reason == "" {
		reason = "validation temporarily unhealthy"
	}
	r.Validation = result
	r.State = RoleRecovering
	r.ValidatedEpoch = 0
	r.LastError = reason
	r.Reason = reason
	c.roles[token.Role] = r
	recoveryTraceState("complete-validation-pending role=%q token_operation=%d token_generation=%d token_epoch=%d state=%q reason=%q", token.Role, token.Operation, token.ToadGeneration, token.UnderlayEpoch, r.State, reason)
	c.bump()
	return true
}

// RequestResumeValidation applies the resume invalidation synchronously. The
// sleep watcher uses this boundary so a validation cannot race the queued
// event and accidentally restore Ready before it is invalidated.
func (c *Controller) RequestResumeValidation() {
	c.apply(ResumeValidation{})
}

// RequestRoleValidation moves one structurally ready current-generation role
// back through the normal validation authority. It is used after an external
// host owner (for example NetworkManager) relinquishes the managed interface.
func (c *Controller) RequestRoleValidation(role, reason string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok || !r.Desired || r.ToadGeneration == 0 || !r.Toad.RouteReady {
		return false
	}
	r.ValidatedEpoch = 0
	r.State = RoleValidating
	if reason == "" {
		reason = "validation requested"
	}
	r.Reason = reason
	c.roles[role] = r
	c.bump()
	return true
}

// MarkRecovering moves a desired role into the recovery state before an
// automatic resume recovery starts.
func (c *Controller) MarkRecovering(role, reason string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok || !r.Desired {
		return false
	}
	r.State = RoleRecovering
	r.ValidatedEpoch = 0
	r.Reason = reason
	c.roles[role] = r
	c.bump()
	return true
}

// BeginToadGeneration invalidates observations from a previous process
// instance before its replacement can publish a snapshot.
func (c *Controller) BeginToadGeneration(role string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok {
		return false
	}
	r.ToadGeneration = 0
	r.Toad = toadctl.Snapshot{}
	// Validation is bound to one concrete Toad generation. A replacement
	// process must never inherit Ready authority from the process it replaces,
	// even when the desired operation and underlay epoch are unchanged.
	r.ValidatedEpoch = 0
	r.Validation = toadctl.ValidationResult{}
	if r.Desired {
		r.State = RoleStarting
	}
	c.roles[role] = r
	c.bump()
	return true
}

// UpdateRoleResources keeps the API projection synchronized with the concrete
// endpoint, parking, publication and validation drivers.
// SetRoleDiagnostic records a diagnostic incident on the role's last-error
// surface without changing any role state transition (08D1 §31.21: the
// integrity quarantine reports the incident while the Toad keeps running).
func (c *Controller) SetRoleDiagnostic(role, reason string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok {
		return false
	}
	r.LastError = reason
	c.roles[role] = r
	c.bump()
	return true
}

func (c *Controller) UpdateRoleResources(role string, endpointState endpoint.State, publication leshy.PublicationState, parkingState parking.State, validation toadctl.ValidationResult) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok {
		return false
	}
	r.Endpoint = endpointState
	r.Publication = publication
	r.Parking = parkingState
	r.Validation = validation
	if validation.State != "" || validation.Reason != "" || validation.Healthy {
		r.LastError = ""
		if !validation.Healthy && validation.Reason != "" {
			r.LastError = validation.Reason
		}
	}
	c.roles[role] = r
	c.bump()
	return true
}
