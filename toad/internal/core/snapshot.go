package core

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

type Snapshot struct {
	Schema           int                    `json:"schema"`
	Revision         uint64                 `json:"revision"`
	CoreState        string                 `json:"core_state"`
	AggregateState   string                 `json:"aggregate_state"`
	ActiveProfile    string                 `json:"active_profile"`
	Underlay         netstate.Snapshot      `json:"underlay"`
	Roles            map[string]RoleRuntime `json:"roles"`
	LastChangeReason netstate.ChangeReason  `json:"last_change_reason,omitempty"`
	LastChangeAt     time.Time              `json:"last_change_at,omitempty"`
}
type Controller struct {
	mu            sync.Mutex
	roles         map[string]RoleRuntime
	specs         map[string]RoleSpec
	underlay      netstate.Snapshot
	revision      uint64
	activeProfile string
	changed       chan struct{}
	events        chan Event
	lastReason    netstate.ChangeReason
	lastChangeAt  time.Time
}

func recoveryTraceState(format string, args ...any) {
	if os.Getenv("KIKIMORA_TEST_RECOVERY_TRACE") != "1" {
		return
	}
	fmt.Fprintf(os.Stderr, "%s [core-recovery-trace] %s\n", time.Now().UTC().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
}

func NewController(specs []RoleSpec) *Controller {
	c := &Controller{roles: map[string]RoleRuntime{}, specs: map[string]RoleSpec{}, revision: 1, activeProfile: "default", changed: make(chan struct{}), events: make(chan Event, 64)}
	for _, s := range specs {
		c.specs[s.ID] = s
		c.roles[s.ID] = RoleRuntime{State: RoleStopped}
	}
	return c
}
func (c *Controller) Submit(ctx context.Context, e Event) error {
	select {
	case c.events <- e:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// AddRole registers one dynamically created role (09G-W3.2). A new role is
// always Stopped and desired=false: adding configuration never silently
// connects a VPN. The Controller is not recreated and Run is not restarted —
// the event loop simply gains one more role.
func (c *Controller) AddRole(spec RoleSpec) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := strings.TrimSpace(spec.ID)
	if id == "" {
		return fmt.Errorf("role id is empty")
	}
	if _, exists := c.roles[id]; exists {
		return fmt.Errorf("role %q is already loaded", id)
	}
	c.specs[id] = spec
	c.roles[id] = RoleRuntime{State: RoleStopped, Desired: false}
	c.bump()
	return nil
}

// RemoveRole drops one dynamically removed role (09G-W3.2). An unknown role
// and a desired=true role are rejected: the caller must prove desired=false
// before the delete linearization point.
func (c *Controller) RemoveRole(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.roles[id]; !exists {
		return fmt.Errorf("unknown role %q", id)
	}
	if c.roles[id].Desired {
		return fmt.Errorf("role %q is desired=true", id)
	}
	delete(c.roles, id)
	delete(c.specs, id)
	c.bump()
	return nil
}
func (c *Controller) Run(ctx context.Context) error {
	for {
		select {
		case e := <-c.events:
			c.apply(e)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
func (c *Controller) SetRoleDesired(_ context.Context, role string, enabled bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	_, callerFile, callerLine, _ := runtime.Caller(1)
	if !ok {
		recoveryTraceState("set-role-desired-call role=%q desired=%t caller=%q:%d role_exists=false", role, enabled, callerFile, callerLine)
		return fmt.Errorf("unknown role %q", role)
	}
	recoveryTraceState("set-role-desired-call role=%q desired=%t caller=%q:%d operation=%d generation=%d underlay_epoch=%d current_desired=%t state=%q", role, enabled, callerFile, callerLine, r.Operation, r.ToadGeneration, c.underlay.Epoch, r.Desired, r.State)
	if r.Desired == enabled {
		recoveryTraceState("set-role-desired-noop role=%q desired=%t operation=%d generation=%d underlay_epoch=%d state=%q", role, enabled, r.Operation, r.ToadGeneration, c.underlay.Epoch, r.State)
		return nil
	}
	previousDesired := r.Desired
	previousState := r.State
	r.Desired = enabled
	r.Operation++
	if enabled {
		r.State = RoleStarting
		r.Reason = "desired state enabled"
	} else {
		r.State = RoleStopped
		r.Reason = "desired state disabled"
	}
	c.roles[role] = r
	recoveryTraceState("set-role-desired role=%q previous_desired=%t desired=%t operation=%d generation=%d underlay_epoch=%d previous_state=%q state=%q", role, previousDesired, enabled, r.Operation, r.ToadGeneration, c.underlay.Epoch, previousState, r.State)
	c.bump()
	return nil
}
func (c *Controller) SetUnderlay(next netstate.Snapshot, reason netstate.ChangeReason) {
	c.mu.Lock()
	defer c.mu.Unlock()

	previousEpoch := c.underlay.Epoch
	initial := c.underlay.Epoch == 0
	if next.Epoch == 0 {
		merged, computedReason, changed := netstate.Compare(c.underlay, next)
		if !changed {
			return
		}
		next = merged
		if reason == "" {
			reason = computedReason
		}
	} else {
		// A nonzero epoch is already canonicalized by Manager/netstate.Compare.
		// Never renumber it here; reject stale or same-epoch different identity.
		if next.Epoch < c.underlay.Epoch {
			return
		}
		if next.Epoch == c.underlay.Epoch {
			if netstate.IdentityEqual(c.underlay, next) {
				c.underlay.ObservedAt = next.ObservedAt
			}
			return
		}
	}
	c.underlay = next
	available := next.IPv4 != nil || next.IPv6 != nil
	for id, role := range c.roles {
		beforeState := role.State
		beforeValidatedEpoch := role.ValidatedEpoch
		if !role.Desired {
			recoveryTraceState("set-underlay role=%q previous_epoch=%d epoch=%d reason=%q available=%t desired=false operation=%d toad_generation=%d state=%q validated_epoch=%d recovery_epoch=%d", id, previousEpoch, next.Epoch, reason, available, role.Operation, role.ToadGeneration, role.State, role.ValidatedEpoch, role.Recovery.Epoch)
			continue
		}
		if !available {
			role.ValidatedEpoch = 0
			role.State = RoleWaitingForUnderlay
			role.Reason = "physical underlay unavailable"
		} else if !initial &&
			(role.State == RoleReady || role.State == RoleWaitingForUnderlay || role.State == RoleFailed) &&
			role.ValidatedEpoch != next.Epoch {
			// Returning from a real underlay outage must re-enter recovery.
			// Leaving WaitingForUnderlay untouched here strands desired roles
			// forever after suspend/link restoration because recoverStaleRoles
			// intentionally processes only RoleRecovering.
			role.State = RoleRecovering
			role.ValidatedEpoch = 0
			role.Reason = string(reason)
		}
		c.roles[id] = role
		recoveryTraceState("set-underlay role=%q previous_epoch=%d epoch=%d reason=%q available=%t desired=%t operation=%d toad_generation=%d previous_state=%q state=%q previous_validated_epoch=%d validated_epoch=%d recovery_epoch=%d", id, previousEpoch, next.Epoch, reason, available, role.Desired, role.Operation, role.ToadGeneration, beforeState, role.State, beforeValidatedEpoch, role.ValidatedEpoch, role.Recovery.Epoch)
	}
	c.bumpReason(reason)
}

// ObserveToad is the single product-state ingress for revisioned Toad
// snapshots. The control adapter may still read state.json during migration,
// but it must feed the same observation here.
func (c *Controller) ObserveToad(role string, snapshot toadctl.Snapshot) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.observeToadLocked(role, snapshot)
}

func (c *Controller) observeToadLocked(role string, snapshot toadctl.Snapshot) bool {
	r, ok := c.roles[role]
	if !ok || (r.ToadGeneration != 0 && r.ToadGeneration != snapshot.Generation) {
		recoveryTraceState("observe-toad-rejected role=%q snapshot_generation=%d snapshot_state=%q route_ready=%t role_exists=%t current_generation=%d operation=%d underlay_epoch=%d state=%q", role, snapshot.Generation, snapshot.State, snapshot.RouteReady, ok, r.ToadGeneration, r.Operation, c.underlay.Epoch, r.State)
		return false
	}
	if r.ToadGeneration == snapshot.Generation && reflect.DeepEqual(r.Toad, snapshot) {
		return true
	}
	previousState := r.State
	previousGeneration := r.ToadGeneration
	prevFamilies := r.Toad.Families
	r.ToadGeneration = snapshot.Generation
	r.Toad = snapshot

	// Family readiness moved under an intact route target (§20.3 row 14, e.g.
	// the configured IPv6 address disappeared while IPv4 stayed Ready): the
	// recorded validation no longer reflects the Toad's family truth, so the
	// next snapshot must re-validate even at the same underlay epoch. Without
	// this the AAAA family gate would answer from a stale Ready family
	// forever. The role drops to Validating and the accepted snapshot's
	// validation run re-commits the fresh families.
	if snapshot.RouteReady && r.Desired && r.State == RoleReady &&
		r.ValidatedEpoch == c.underlay.Epoch &&
		!reflect.DeepEqual(prevFamilies, snapshot.Families) {
		r.ValidatedEpoch = 0
		r.State = RoleValidating
		r.Reason = "family readiness changed; validation required"
	}

	if !snapshot.RouteReady {
		r.ValidatedEpoch = 0
		if r.Desired {
			if snapshot.State == "failed" {
				r.State = RoleFailed
				r.LastError = snapshot.Reason
			} else if snapshot.State == "stopped" {
				r.State = RoleStopped
			} else if r.State != RoleRecovering {
				// Do not let a non-ready transport observation erase an active
				// recovery transaction while underlay state returns in stages.
				r.State = RoleValidating
				r.Reason = "managed route target requires validation"
			}
		}
	} else {
		switch snapshot.State {
		case "failed":
			r.State = RoleFailed
			r.ValidatedEpoch = 0
			r.LastError = snapshot.Reason
		case "stopped":
			r.State = RoleStopped
			r.ValidatedEpoch = 0
		case "recovering", "quiesced":
			r.State = RoleRecovering
			r.ValidatedEpoch = 0
		case "reconnecting":
			// The Toad reports a session that was established and has gone
			// stale behind an intact managed route target. This must never
			// read as Ready: invalidate the validated epoch so validation
			// re-enters and the reconciler can restart the transport instead
			// of waiting for a handshake the session can no longer send.
			r.State = RoleRecovering
			r.ValidatedEpoch = 0
		case "ready", "online":
			// Positive transport observation is not validation authority.
			// Keep an already-current Ready role stable; otherwise require an
			// explicit epoch/generation-bound validation.
			if r.Desired && r.ValidatedEpoch != c.underlay.Epoch && r.State != RoleRecovering {
				r.State = RoleValidating
				r.Reason = "managed route target ready; validation required"
			}
		}
	}
	if r.Reason == "" {
		r.Reason = snapshot.Reason
	}
	c.roles[role] = r
	recoveryTraceState("observe-toad role=%q snapshot_generation=%d previous_generation=%d snapshot_state=%q route_ready=%t operation=%d underlay_epoch=%d previous_state=%q state=%q validated_epoch=%d recovery_epoch=%d reason=%q", role, snapshot.Generation, previousGeneration, snapshot.State, snapshot.RouteReady, r.Operation, c.underlay.Epoch, previousState, r.State, r.ValidatedEpoch, r.Recovery.Epoch, snapshot.Reason)
	c.bump()
	return true
}
func (c *Controller) Snapshot() Snapshot { c.mu.Lock(); defer c.mu.Unlock(); return c.snapshotLocked() }
func (c *Controller) WaitForRevision(ctx context.Context, rev uint64) (Snapshot, error) {
	for {
		c.mu.Lock()
		if c.revision > rev {
			s := c.snapshotLocked()
			c.mu.Unlock()
			return s, nil
		}
		ch := c.changed
		c.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		}
	}
}
func (c *Controller) Complete(role string, op, epoch uint64, result OperationResult) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.roles[role]
	if !ok || r.Operation != op || c.underlay.Epoch != epoch {
		recoveryTraceState("complete-rejected role=%q result_operation=%d result_epoch=%d role_exists=%t current_operation=%d current_epoch=%d current_generation=%d state=%q result_error=%v", role, op, epoch, ok, r.Operation, c.underlay.Epoch, r.ToadGeneration, r.State, result.Err)
		return false
	}
	previousState := r.State
	if result.Err != nil {
		r.State = RoleFailed
		r.LastError = result.Err.Error()
		r.Reason = result.Reason
	} else {
		r.State = RoleReady
		r.ValidatedEpoch = epoch
		r.LastError = ""
		r.Reason = result.Reason
	}
	c.roles[role] = r
	recoveryTraceState("complete role=%q operation=%d epoch=%d generation=%d previous_state=%q state=%q error=%v", role, op, epoch, r.ToadGeneration, previousState, r.State, result.Err)
	c.bump()
	return true
}
func (c *Controller) apply(e Event) {
	switch v := e.(type) {
	case UnderlayChanged:
		c.SetUnderlay(v.New, v.Reason)
	case ResumeValidation:
		c.mu.Lock()
		for id, r := range c.roles {
			if r.Desired && r.State == RoleReady {
				r.ValidatedEpoch = 0
				r.State = RoleValidating
				r.Reason = "resume validation requested"
				c.roles[id] = r
			}
		}
		c.bump()
		c.mu.Unlock()
	case DesiredRoleChanged:
		recoveryTraceState("desired-intent-source=core-event role=%q desired=%t", v.Role, v.Enabled)
		_ = c.SetRoleDesired(context.Background(), v.Role, v.Enabled)
	case ToadStateChanged:
		c.mu.Lock()
		_ = c.observeToadLocked(v.Role, v.Snapshot)
		c.mu.Unlock()
	case OperationCompleted:
		c.Complete(v.Role, v.Operation, v.Epoch, v.Result)
	}
}
func (c *Controller) snapshotLocked() Snapshot {
	roles := make(map[string]RoleRuntime, len(c.roles))
	for id, r := range c.roles {
		roles[id] = r
	}
	a := "Stopped"
	any := false
	ready := true
	readyCount := 0
	waiting := false
	recovering := false
	failed := false
	for _, r := range roles {
		if r.Desired {
			any = true
		}
		if r.Desired && r.State != RoleReady {
			ready = false
		}
		if r.Desired && r.State == RoleReady {
			readyCount++
		}
		waiting = waiting || r.State == RoleWaitingForUnderlay
		recovering = recovering || r.State == RoleRecovering
		failed = failed || r.State == RoleFailed
		if r.State != RoleStopped && r.State != RoleFailed {
			a = "Connecting"
		}
		if r.State == RoleRecovering {
			a = "Recovering"
		}
	}
	if any && ready {
		a = "Ready"
	} else if recovering {
		a = "Recovering"
	} else if waiting {
		a = "WaitingForUnderlay"
	} else if readyCount > 0 {
		a = "PartiallyReady"
	} else if failed {
		a = "Failed"
	}
	return Snapshot{Schema: 2, Revision: c.revision, CoreState: "Ready", AggregateState: a, ActiveProfile: c.activeProfile, Underlay: c.underlay, Roles: roles, LastChangeReason: c.lastReason, LastChangeAt: c.lastChangeAt}
}
func (c *Controller) bump() { c.revision++; close(c.changed); c.changed = make(chan struct{}) }
func (c *Controller) bumpReason(reason netstate.ChangeReason) {
	c.lastReason = reason
	c.lastChangeAt = time.Now().UTC()
	c.bump()
}
