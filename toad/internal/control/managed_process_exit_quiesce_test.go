package control

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
)

type quiesceProofProcess struct{ pid int }

func (p *quiesceProofProcess) Wait() error { return nil }
func (p *quiesceProofProcess) PID() int    { return p.pid }
func (p *quiesceProofProcess) Stop() error { return nil }

func newProcessExitQuiesceFixture(t *testing.T) (*Manager, *recoveryDriver, managedProcessExitQuiesceProof) {
	t.Helper()
	manager, _, _ := newManagedRetryFixture(t, true, false)
	process := &quiesceProofProcess{pid: 4242}
	manager.mu.Lock()
	current := manager.roles["primary"]
	current.process = process
	manager.roles["primary"] = current
	manager.mu.Unlock()
	manager.bindManagedProcessExitFence("primary", process)
	if err := process.Wait(); err != nil {
		t.Fatalf("wait for source Toad: %v", err)
	}
	manager.noteManagedProcessExit("primary", process)

	driver := &recoveryDriver{manager: manager}
	manager.SetRecoveryDriver(driver)
	identity, err := manager.currentManagedRecoveryIdentity("primary")
	if err != nil {
		t.Fatalf("capture recovery identity: %v", err)
	}
	reservation, _, err := manager.reserveManagedRecovery("primary", identity)
	if err != nil {
		t.Fatalf("reserve managed recovery: %v", err)
	}
	manager.mu.Lock()
	current = manager.roles["primary"]
	current.process = nil
	current.recoveryInFlight = true
	reservation.action = core.ActionRestartToad
	reservation.expectedProcess = nil
	reservation.processExitQuiesceProof = managedProcessExitQuiesceProofState{
		process:        process,
		toadGeneration: identity.ToadGeneration,
	}
	current.controlSocket = filepath.Join(t.TempDir(), "closed-control.sock")
	manager.roles["primary"] = current
	attempt := reservation.attemptRevision
	manager.mu.Unlock()

	proof := manager.processExitQuiesceProofForAttempt("primary", reservation, attempt)
	return manager, driver, proof
}

type replacementStartProcess struct {
	done chan error
	once sync.Once
}

func (p *replacementStartProcess) Wait() error { return <-p.done }
func (p *replacementStartProcess) Stop() error {
	p.once.Do(func() { p.done <- nil })
	return nil
}

type replacementStartLauncher struct {
	mu    sync.Mutex
	calls int
}

func (l *replacementStartLauncher) Start(context.Context, string) (Process, error) {
	l.mu.Lock()
	l.calls++
	l.mu.Unlock()
	return &replacementStartProcess{done: make(chan error, 1)}, nil
}

func (l *replacementStartLauncher) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

type replacementStartDriver struct {
	*recoveryDriver
	manager    *Manager
	applyErr   error
	afterApply func()
	applyCalls int
}

func (d *replacementStartDriver) ApplyEndpoint(ctx context.Context, role string) error {
	d.applyCalls++
	if d.applyErr != nil {
		return d.applyErr
	}
	proof, ok := managedProcessExitQuiesceProofFromContext(ctx)
	if !ok {
		return errors.New("test endpoint apply has no process-exit proof")
	}
	productRole, ok := d.manager.product.Role(role)
	if !ok {
		return errors.New("test endpoint apply role disappeared")
	}
	state := endpoint.State{State: "ready", AppliedUnderlayEpoch: proof.identity.UnderlayEpoch}
	if !d.manager.product.UpdateRoleResources(role, state, productRole.Publication, productRole.Parking, productRole.Validation) {
		return errors.New("test endpoint state could not be published")
	}
	if err := d.manager.recordManagedRecoveryReplacementMilestone(role, proof, managedRecoveryEndpointApplied); err != nil {
		return err
	}
	if d.afterApply != nil {
		d.afterApply()
	}
	return nil
}

func recordManagedReplacementPreEndpointProof(t *testing.T, manager *Manager, proof managedProcessExitQuiesceProof) {
	t.Helper()
	for _, milestone := range []managedRecoveryReplacementMilestone{
		managedRecoverySelectedWithdrawn,
		managedRecoveryQuiesced,
	} {
		if err := manager.recordManagedRecoveryReplacementMilestone("primary", proof, milestone); err != nil {
			t.Fatalf("record managed replacement prerequisite %d: %v", milestone, err)
		}
	}
}

func installReplacementStartDriver(manager *Manager) (*replacementStartDriver, *replacementStartLauncher) {
	driver := &replacementStartDriver{recoveryDriver: &recoveryDriver{manager: manager}, manager: manager}
	launcher := &replacementStartLauncher{}
	manager.SetRecoveryDriver(driver)
	manager.launcher = launcher
	return driver, launcher
}

func TestRecoveryDriverQuiesceAcceptsExactWaitProof(t *testing.T) {
	manager, driver, proof := newProcessExitQuiesceFixture(t)
	if !manager.managedProcessExitQuiesceProofCurrent("primary", proof) {
		t.Fatal("the confirmed source-process exit proof should match the current recovery attempt")
	}
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err != nil {
		t.Fatalf("confirmed Process.Wait should complete Quiesce without the closed control socket: %v", err)
	}
	manager.mu.Lock()
	allowed := proof.reservation.replacementAllowed
	quiescedAttempt := proof.reservation.quiescedAttempt
	manager.mu.Unlock()
	if allowed || quiescedAttempt != proof.attempt {
		t.Fatalf("Quiesce should record its exact attempt without authorizing replacement: allowed=%t quiesced_attempt=%d", allowed, quiescedAttempt)
	}
}

func TestManagedStartRetryCannotWriteEndpointOrLaunchWithoutCurrentExitProof(t *testing.T) {
	manager, _, _ := newProcessExitQuiesceFixture(t)
	driver, launcher := installReplacementStartDriver(manager)
	productBefore, _ := manager.product.Role("primary")

	err := manager.startRoleProcess(context.Background(), "primary")
	if !errors.Is(err, core.ErrToadRestartPending) {
		t.Fatalf("proofless generic retry error = %v, want ErrToadRestartPending", err)
	}
	if driver.applyCalls != 0 {
		t.Fatalf("proofless retry reconciled endpoint %d times, want none", driver.applyCalls)
	}
	if launcher.callCount() != 0 {
		t.Fatalf("proofless retry launched %d Toad processes, want none", launcher.callCount())
	}
	productAfter, _ := manager.product.Role("primary")
	if productAfter.ToadGeneration != productBefore.ToadGeneration {
		t.Fatalf("proofless retry advanced generation from %d to %d", productBefore.ToadGeneration, productAfter.ToadGeneration)
	}
	manager.mu.Lock()
	current := manager.roles["primary"]
	startPending, retryPending := current.startPending, manager.startRetryPending["primary"]
	manager.mu.Unlock()
	if startPending || retryPending {
		t.Fatalf("proofless callback left generic start retry armed: startPending=%t retryPending=%t", startPending, retryPending)
	}
}

func TestManagedReplacementConsumesGrantAfterEndpointProofBeforeGenerationStart(t *testing.T) {
	manager, _, proof := newProcessExitQuiesceFixture(t)
	driver, launcher := installReplacementStartDriver(manager)
	recordManagedReplacementPreEndpointProof(t, manager, proof)

	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := manager.startRoleProcess(ctx, "primary"); err != nil {
		t.Fatalf("start proven managed replacement: %v", err)
	}
	if driver.applyCalls != 1 {
		t.Fatalf("replacement endpoint preparations = %d, want 1", driver.applyCalls)
	}
	if launcher.callCount() != 1 {
		t.Fatalf("replacement launches = %d, want exactly 1", launcher.callCount())
	}
	productAfter, _ := manager.product.Role("primary")
	if productAfter.ToadGeneration != 0 || productAfter.State != core.RoleStarting {
		t.Fatalf("replacement state after BeginToadGeneration = (%d, %s), want (0, %s)", productAfter.ToadGeneration, productAfter.State, core.RoleStarting)
	}
	manager.mu.Lock()
	reservation := manager.roles["primary"].recoveryReservation
	allowed, allowedAttempt := reservation.replacementAllowed, reservation.replacementAllowedAttempt
	launchAttempt, expected := reservation.replacementLaunchAttempt, reservation.expectedProcess
	manager.mu.Unlock()
	if allowed || allowedAttempt != 0 || launchAttempt != 0 || expected == nil {
		t.Fatalf("launch grant was not consumed into the attached process: allowed=%t allowedAttempt=%d launchAttempt=%d expected=%v", allowed, allowedAttempt, launchAttempt, expected)
	}
}

func TestManagedReplacementTransientPreparationUsesNextProofRevision(t *testing.T) {
	manager, _, proof := newProcessExitQuiesceFixture(t)
	driver, launcher := installReplacementStartDriver(manager)
	driver.applyErr = core.ErrEndpointResolutionPending
	recordManagedReplacementPreEndpointProof(t, manager, proof)

	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := manager.startRoleProcess(ctx, "primary"); !errors.Is(err, core.ErrToadRestartPending) {
		t.Fatalf("transient managed preparation error = %v, want ErrToadRestartPending", err)
	}
	if driver.applyCalls != 1 || launcher.callCount() != 0 {
		t.Fatalf("transient preparation calls=(endpoint %d, launch %d), want (1, 0)", driver.applyCalls, launcher.callCount())
	}
	manager.mu.Lock()
	current := manager.roles["primary"]
	reservation := current.recoveryReservation
	startPending, retryPending := current.startPending, manager.startRetryPending["primary"]
	manager.mu.Unlock()
	if startPending || retryPending {
		t.Fatalf("managed transient result armed generic retry: startPending=%t retryPending=%t", startPending, retryPending)
	}

	// Model the managed scheduler's next reservation revision. It retains the
	// accepted source-process Wait provenance and re-proves withdrawal/quiescence.
	manager.mu.Lock()
	current = manager.roles["primary"]
	current.recoveryInFlight = false
	reservation.attemptRevision++
	reservation.selectedWithdrawnAttempt = 0
	reservation.quiescedAttempt = 0
	reservation.endpointAppliedAttempt = 0
	nextAttempt := reservation.attemptRevision
	current.recoveryInFlight = true
	manager.roles["primary"] = current
	manager.mu.Unlock()
	nextProof := manager.processExitQuiesceProofForAttempt("primary", reservation, nextAttempt)
	if nextProof.sourceProcess != proof.sourceProcess || nextProof.sourceRevision != proof.sourceRevision ||
		nextProof.sourceToadGeneration != proof.sourceToadGeneration {
		t.Fatal("managed retry did not retain the accepted source-process Wait provenance")
	}
	recordManagedReplacementPreEndpointProof(t, manager, nextProof)
	driver.applyErr = nil
	if err := manager.startRoleProcess(withManagedProcessExitQuiesceProof(context.Background(), nextProof), "primary"); err != nil {
		t.Fatalf("start replacement on the next managed attempt: %v", err)
	}
	if driver.applyCalls != 2 || launcher.callCount() != 1 {
		t.Fatalf("managed retry totals=(endpoint %d, launch %d), want (2, 1)", driver.applyCalls, launcher.callCount())
	}
}

func TestManagedReplacementDoesNotLaunchAfterEpochChangeOrDisconnect(t *testing.T) {
	for _, scenario := range []string{"underlay epoch changed", "disconnect"} {
		t.Run(scenario, func(t *testing.T) {
			manager, _, proof := newProcessExitQuiesceFixture(t)
			driver, launcher := installReplacementStartDriver(manager)
			recordManagedReplacementPreEndpointProof(t, manager, proof)
			driver.afterApply = func() {
				switch scenario {
				case "underlay epoch changed":
					manager.mu.Lock()
					manager.underlay.Epoch++
					manager.mu.Unlock()
				case "disconnect":
					// The fixture intentionally has no endpoint-route backend, so the
					// resource-release half reports an error after desired=false and
					// recovery cancellation have committed.
					_ = manager.DisconnectRole("primary")
				}
			}
			productBefore, _ := manager.product.Role("primary")
			err := manager.startRoleProcess(withManagedProcessExitQuiesceProof(context.Background(), proof), "primary")
			if !errors.Is(err, core.ErrToadRestartPending) {
				t.Fatalf("stale replacement error = %v, want ErrToadRestartPending", err)
			}
			if launcher.callCount() != 0 {
				t.Fatalf("stale recovery launched %d Toad processes, want none", launcher.callCount())
			}
			manager.mu.Lock()
			process := manager.roles["primary"].process
			manager.mu.Unlock()
			if process != nil {
				t.Fatal("stale replacement attached a Toad process")
			}
			if scenario == "underlay epoch changed" {
				productAfter, _ := manager.product.Role("primary")
				if productAfter.ToadGeneration != productBefore.ToadGeneration {
					t.Fatalf("stale epoch advanced generation from %d to %d", productBefore.ToadGeneration, productAfter.ToadGeneration)
				}
				manager.selectedRoutes.mu.Lock()
				frozen := manager.selectedRoutes.roleState("primary").frozen
				manager.selectedRoutes.mu.Unlock()
				if !frozen {
					t.Fatal("stale epoch reopened selected-route admission")
				}
			}
		})
	}
}

func TestRecoveryDriverQuiesceAcceptsExitProofOnNextRevision(t *testing.T) {
	manager, driver, proof := newProcessExitQuiesceFixture(t)
	manager.mu.Lock()
	sourceRevision := proof.attempt
	proof.reservation.processExitQuiesceProof = managedProcessExitQuiesceProofState{
		process:        proof.sourceProcess,
		sourceRevision: sourceRevision,
		toadGeneration: proof.identity.ToadGeneration,
	}
	proof.reservation.attemptRevision++
	attempt := proof.reservation.attemptRevision
	manager.mu.Unlock()

	proof = manager.processExitQuiesceProofForAttempt("primary", proof.reservation, attempt)
	if proof.sourceRevision != sourceRevision {
		t.Fatalf("accepted proof source revision = %d, want %d", proof.sourceRevision, sourceRevision)
	}
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err != nil {
		t.Fatalf("accepted proof should authorize Quiesce on the next reservation revision: %v", err)
	}
}

func TestRecoveryDriverQuiesceRetainsSourceGenerationAfterFailedLaunch(t *testing.T) {
	manager, driver, proof := newProcessExitQuiesceFixture(t)
	sourceGeneration := proof.sourceToadGeneration
	if !manager.product.BeginToadGeneration("primary") {
		t.Fatal("begin failed replacement generation")
	}
	manager.mu.Lock()
	replacement, _ := manager.product.Role("primary")
	identity := proof.reservation.currentIdentity()
	identity.ToadGeneration = replacement.ToadGeneration
	proof.reservation.identityMu.Lock()
	proof.reservation.expectedIdentity = identity
	proof.reservation.expectedIdentitySet = true
	proof.reservation.identityMu.Unlock()
	proof.reservation.attemptRevision++
	attempt := proof.reservation.attemptRevision
	manager.mu.Unlock()

	proof = manager.processExitQuiesceProofForAttempt("primary", proof.reservation, attempt)
	if proof.sourceToadGeneration != sourceGeneration || proof.identity.ToadGeneration >= sourceGeneration {
		t.Fatalf("retry proof lost its exact source generation: source=%d current=%d", proof.sourceToadGeneration, proof.identity.ToadGeneration)
	}
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err != nil {
		t.Fatalf("confirmed source Process.Wait should remain valid after a failed launch advances the expected generation: %v", err)
	}
}

func TestManagedProcessExitRecoveryStopsForUnacceptedExit(t *testing.T) {
	manager, _, proof := newProcessExitQuiesceFixture(t)
	manager.mu.Lock()
	proof.reservation.processExitQuiesceProof = managedProcessExitQuiesceProofState{}
	proof.reservation.pendingAction = core.ActionRestartToad
	proof.reservation.processExitRevision = proof.attempt
	proof.reservation.processExitProcess = proof.sourceProcess
	proof.reservation.processExitToadGeneration = proof.identity.ToadGeneration
	manager.mu.Unlock()
	if manager.managedProcessExitRecoveryCurrent("primary", proof.reservation, proof.attempt) {
		t.Fatal("the old worker must stop while a matching process exit waits for acceptance")
	}
}

func TestRecoveryDriverQuiesceRejectsUnacceptedExit(t *testing.T) {
	manager, driver, proof := newProcessExitQuiesceFixture(t)
	manager.mu.Lock()
	proof.reservation.processExitQuiesceProof = managedProcessExitQuiesceProofState{}
	proof.reservation.pendingAction = core.ActionRestartToad
	proof.reservation.processExitRevision = proof.attempt
	proof.reservation.processExitProcess = proof.sourceProcess
	proof.reservation.processExitToadGeneration = proof.identity.ToadGeneration
	manager.mu.Unlock()
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err == nil {
		t.Fatal("an exit still pending acceptance must not authorize Quiesce")
	}
}

func TestRecoveryDriverQuiesceRejectsStaleExitProof(t *testing.T) {
	_, driver, proof := newProcessExitQuiesceFixture(t)
	proof.identity.ModeGeneration++
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err == nil {
		t.Fatal("a proof from a different managed mode generation must not complete Quiesce")
	}
}

func TestRecoveryDriverQuiesceRejectsDifferentExitedProcess(t *testing.T) {
	_, driver, proof := newProcessExitQuiesceFixture(t)
	other := &quiesceProofProcess{pid: proof.sourcePID + 1}
	proof.sourceProcess = other
	proof.sourcePID = other.PID()
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err == nil {
		t.Fatal("a different process exit must not complete Quiesce")
	}
}

func TestRecoveryDriverQuiesceRejectsDifferentToadGeneration(t *testing.T) {
	_, driver, proof := newProcessExitQuiesceFixture(t)
	proof.sourceToadGeneration++
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err == nil {
		t.Fatal("an exit proof from a different Toad generation must not complete Quiesce")
	}
}

func TestRecoveryDriverQuiesceRejectsStaleRecoveryAttempt(t *testing.T) {
	manager, driver, proof := newProcessExitQuiesceFixture(t)
	manager.mu.Lock()
	proof.reservation.attemptRevision++
	manager.mu.Unlock()
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err == nil {
		t.Fatal("an exit proof from an older recovery attempt must not complete Quiesce")
	}
}

func TestRecoveryDriverQuiesceRejectsProofAfterReplacementStarts(t *testing.T) {
	manager, driver, proof := newProcessExitQuiesceFixture(t)
	replacement := &quiesceProofProcess{pid: proof.sourcePID + 10}
	manager.mu.Lock()
	current := manager.roles["primary"]
	current.process = replacement
	proof.reservation.expectedProcess = replacement
	manager.roles["primary"] = current
	manager.mu.Unlock()
	ctx := withManagedProcessExitQuiesceProof(context.Background(), proof)
	if err := driver.Quiesce(ctx, "primary"); err == nil {
		t.Fatal("source-process exit proof must not quiesce a recovery after its replacement starts")
	}
}

func TestRecoveryDriverQuiesceKeepsLiveProcessSocketFailureFatal(t *testing.T) {
	manager, _, _ := newManagedRetryFixture(t, true, false)
	driver := &recoveryDriver{manager: manager}
	manager.SetRecoveryDriver(driver)
	manager.mu.Lock()
	current := manager.roles["primary"]
	current.controlSocket = filepath.Join(t.TempDir(), "closed-control.sock")
	manager.roles["primary"] = current
	manager.mu.Unlock()

	if err := driver.Quiesce(context.Background(), "primary"); err == nil {
		t.Fatal("an unavailable control socket for a live process must keep recovery fenced")
	}
}
