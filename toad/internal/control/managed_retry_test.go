package control

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

type managedRetryRecordingDriver struct {
	core.RecoveryDriver
	mu                   sync.Mutex
	calls                []string
	validateStarted      chan struct{}
	validateRelease      chan struct{}
	observeStarted       chan struct{}
	observeRelease       chan struct{}
	observeRoutesStarted chan struct{}
	observeRoutesRelease chan struct{}
	startTransport       int
	publish              int
	resyncLeshy          int
}

func (d *managedRetryRecordingDriver) record(call string) {
	d.mu.Lock()
	d.calls = append(d.calls, call)
	switch call {
	case "start-transport":
		d.startTransport++
	case "publish":
		d.publish++
	case "resync-leshy":
		d.resyncLeshy++
	}
	d.mu.Unlock()
}

func (d *managedRetryRecordingDriver) Validate(context.Context, string) error {
	d.record("validate")
	if d.validateStarted != nil {
		close(d.validateStarted)
		<-d.validateRelease
	}
	return nil
}

func (d *managedRetryRecordingDriver) RestoreSelected(context.Context, string) error {
	d.record("restore-selected")
	return nil
}

func (d *managedRetryRecordingDriver) ObserveRestoration(context.Context, string) error {
	d.record("observe-restoration")
	if d.observeStarted != nil {
		close(d.observeStarted)
		<-d.observeRelease
	}
	return nil
}

func (d *managedRetryRecordingDriver) FreezeSelected(context.Context, string) error { return nil }

func (d *managedRetryRecordingDriver) ObserveRoutes(context.Context, string) error {
	d.record("observe-routes")
	if d.observeRoutesStarted != nil {
		close(d.observeRoutesStarted)
		<-d.observeRoutesRelease
		return core.ErrRecoveryCancelled
	}
	return nil
}

func (d *managedRetryRecordingDriver) StartTransport(context.Context, string) error {
	d.record("start-transport")
	return nil
}

func (d *managedRetryRecordingDriver) Publish(context.Context, string) error {
	d.record("publish")
	return nil
}

func (d *managedRetryRecordingDriver) ResyncLeshy(context.Context, string) error {
	d.record("resync-leshy")
	return nil
}

func (d *managedRetryRecordingDriver) snapshot() ([]string, int, int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...), d.startTransport, d.publish, d.resyncLeshy
}

func newManagedRetryFixture(t *testing.T, published bool, blockValidation bool) (*Manager, *selectedRoutesFake, *managedRetryRecordingDriver) {
	t.Helper()
	dir := t.TempDir()
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, "")
	if err != nil {
		t.Fatal(err)
	}
	// These tests exercise managed recovery in an isolated role fixture. The
	// production default path may belong to a different installed role on the
	// host running `go test`, which would make DisconnectRole correctly reject
	// the fixture role as a non-owner while proving desired/default consistency.
	manager.bypassConfigPath = filepath.Join(dir, "bypass.conf")
	if err := config.WriteBypassMode(manager.bypassConfigPath, config.BypassDirect); err != nil {
		t.Fatal(err)
	}
	manager.monitorCancel()
	t.Cleanup(func() {
		manager.SetRecoveryDriver(nil)
		_ = manager.Close()
	})
	activateManagedRoleForTest(manager, "primary")

	process := &fakeProcess{done: make(chan error, 1)}
	manager.mu.Lock()
	manager.roles["primary"].enabled = true
	manager.roles["primary"].process = process
	manager.mu.Unlock()
	if err := manager.product.SetRoleDesired(context.Background(), "primary", true); err != nil {
		t.Fatal(err)
	}
	// Seed the initial path synchronously. Applying a change here would launch
	// validation goroutines that could race the fixture's manually seeded state.
	manager.mu.Lock()
	initial, reason, changed := netstate.Compare(manager.underlay, netstate.Snapshot{
		IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"},
	})
	if changed {
		manager.underlay = initial
		manager.product.SetUnderlay(initial, reason)
	}
	manager.mu.Unlock()
	if !changed || initial.Epoch != 1 {
		t.Fatal("could not establish initial underlay epoch")
	}
	if live, accepted := manager.observeToadSnapshotForProcess("primary", process, toadctl.Snapshot{
		Generation: 7, Revision: 1, State: "online", RouteReady: true,
		InterfaceName: "kk-awg0", IfIndex: 7, MTU: 1380,
		Addresses: []string{"10.80.0.253/24"},
	}); !live || !accepted {
		t.Fatalf("ready snapshot rejected: live=%v accepted=%v", live, accepted)
	}
	token, ok := manager.product.BeginValidation("primary")
	if !ok || !manager.product.CompleteValidation(token, toadctl.ValidationResult{
		Healthy: true, State: "ready",
		Families: toadctl.RouteFamilies{IPv4: toadctl.FamilyReadiness{Configured: true, Ready: true}},
	}) {
		t.Fatal("could not establish healthy validation for retry fixture")
	}
	role, ok := manager.product.Role("primary")
	if !ok {
		t.Fatal("product role disappeared")
	}
	publication := role.Publication
	publication.Published = published
	publication.Zone = "primary"
	publication.Interface = "kk-awg0"
	publication.Generation = manager.selectedRoutes.currentGeneration("primary")
	if !manager.product.UpdateRoleResources("primary", role.Endpoint, publication, role.Parking, role.Validation) {
		t.Fatal("could not establish publication fixture")
	}

	routes := newSelectedRoutesFake()
	manager.SetSelectedRouteWriter(routes)
	manager.bindManagedProcessExitFence("primary", process)
	manager.selectedRoutes.SetRouteAuthorityReady()
	if _, err := manager.selectedRoutes.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	}); err != nil {
		t.Fatalf("seed selected route: %v", err)
	}
	manager.selectedRoutes.mu.Lock()
	state := manager.selectedRoutes.roleState("primary")
	state.frozen = true
	state.integrityQuarantined = true
	state.integrityReason = "test quarantine"
	state.verification = nil
	manager.selectedRoutes.mu.Unlock()

	driver := &managedRetryRecordingDriver{}
	if blockValidation {
		driver.validateStarted = make(chan struct{})
		driver.validateRelease = make(chan struct{})
	}
	manager.SetRecoveryDriver(driver)
	manager.SetAutomaticRecovery(true)
	return manager, routes, driver
}

func TestWaitDuringManagedValidationFencesAdmissionAndUpgradesSameReservation(t *testing.T) {
	manager, routes, driver := newManagedRetryFixture(t, true, true)
	driver.observeRoutesStarted = make(chan struct{})
	driver.observeRoutesRelease = make(chan struct{})
	manager.mu.Lock()
	process := manager.roles["primary"].process
	manager.mu.Unlock()
	initialMutations := routes.kernelMutationCount()
	if err := manager.RetryRole(context.Background(), "primary"); err != nil {
		t.Fatalf("RetryRole: %v", err)
	}
	select {
	case <-driver.validateStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("managed recovery did not reach validation")
	}
	manager.mu.Lock()
	reservation := manager.roles["primary"].recoveryReservation
	if reservation == nil {
		manager.mu.Unlock()
		t.Fatal("managed recovery did not reserve the role")
	}
	initialAttempt := uint64(0)
	initialAction := core.RecoveryAction("")
	if reservation != nil {
		initialAttempt = reservation.attemptRevision
		initialAction = reservation.action
	}
	manager.mu.Unlock()
	if initialAttempt == 0 || initialAction != core.ActionValidate {
		t.Fatalf("fixture did not create an ActionValidate reservation: reservation=%p attempt=%d action=%q", reservation, initialAttempt, initialAction)
	}

	// Hold the policy transaction while Wait returns. Its process-lifetime fence
	// must become visible before the callback blocks on this mutex.
	manager.policyMu.Lock()
	waitDone := make(chan struct{})
	process.(*fakeProcess).done <- errors.New("Toad exited during validation")
	go func() {
		manager.wait("primary", process)
		close(waitDone)
	}()
	deadline := time.Now().Add(testWaitBudget)
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		fence := manager.roles["primary"].processExitFence
		manager.mu.Unlock()
		if fence != nil && fence.exitedFor(process) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	manager.mu.Lock()
	fence := manager.roles["primary"].processExitFence
	manager.mu.Unlock()
	if fence == nil || !fence.exitedFor(process) {
		manager.policyMu.Unlock()
		t.Fatal("Wait did not mark the exact process exited before waiting for policyMu")
	}
	if manager.selectedRoutes.finalizeRecovery("primary", reservation,
		reservation.identity.SelectedRouteGeneration+1, func() bool { return true }, func() bool { return true }) {
		manager.policyMu.Unlock()
		t.Fatal("finalizer reopened admission after the expected process exit was observed")
	}
	manager.policyMu.Unlock()

	// The event is now serialized under the existing token. The active worker
	// keeps ownership until its blocked validation step returns.
	deadline = time.Now().Add(testWaitBudget)
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		current := manager.roles["primary"]
		pending := current.recoveryReservation == reservation && reservation.pendingAction == core.ActionRestartToad
		manager.mu.Unlock()
		if pending {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	manager.mu.Lock()
	current := manager.roles["primary"]
	pending := current.recoveryReservation == reservation && reservation.pendingAction == core.ActionRestartToad &&
		reservation.attemptRevision == initialAttempt && current.process == nil
	manager.mu.Unlock()
	if !pending {
		t.Fatalf("process exit was not held as a pending restart on the same attempt: role=%#v reservation=%#v", current, reservation)
	}
	if err := manager.RetryRole(context.Background(), "primary"); err != nil {
		t.Fatalf("RetryRole during the owned exit event: %v", err)
	}
	calls, starts, _, _ := driver.snapshot()
	if starts != 0 {
		t.Fatalf("pending exit triggered a direct transport start: calls=%v starts=%d", calls, starts)
	}
	if got := routes.kernelMutationCount(); got != initialMutations {
		t.Fatalf("pending exit changed kernel routes before the owned restart attempt: before=%d after=%d", initialMutations, got)
	}

	close(driver.validateRelease)
	select {
	case <-driver.observeRoutesStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("same reservation did not hand off to ActionRestartToad after validation stopped")
	}
	manager.mu.Lock()
	current = manager.roles["primary"]
	sameToken := current.recoveryReservation == reservation && reservation.action == core.ActionRestartToad &&
		reservation.pendingAction == "" && reservation.attemptRevision == initialAttempt+1 && current.process == nil
	manager.mu.Unlock()
	oldAttemptCurrent := manager.managedRecoveryAttemptCurrent("primary", reservation, initialAttempt)
	if !sameToken || oldAttemptCurrent {
		t.Fatalf("restart handoff must retain the token and reject the stale attempt: role=%#v reservation=%#v oldAttemptCurrent=%t",
			current, reservation, oldAttemptCurrent)
	}
	close(driver.observeRoutesRelease)
	select {
	case <-waitDone:
	case <-time.After(testWaitBudget):
		t.Fatal("Process.Wait callback did not finish")
	}
	waitForManagedRetrySettled(t, manager, true, true)
}

func waitForManagedRetrySettled(t *testing.T, manager *Manager, wantFrozen bool, wantProofRequired bool) {
	t.Helper()
	deadline := time.Now().Add(testWaitBudget)
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		role := manager.roles["primary"]
		reserved, inFlight := role.recoveryReservation != nil, role.recoveryInFlight
		manager.mu.Unlock()
		manager.selectedRoutes.mu.Lock()
		state := manager.selectedRoutes.roleState("primary")
		frozen, proofRequired := state.frozen, state.recoveryProofRequired
		manager.selectedRoutes.mu.Unlock()
		if !reserved && !inFlight &&
			frozen == wantFrozen && proofRequired == wantProofRequired {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	manager.mu.Lock()
	role := manager.roles["primary"]
	reserved, inFlight := role.recoveryReservation != nil, role.recoveryInFlight
	manager.mu.Unlock()
	manager.selectedRoutes.mu.Lock()
	state := manager.selectedRoutes.roleState("primary")
	frozen, proofRequired := state.frozen, state.recoveryProofRequired
	manager.selectedRoutes.mu.Unlock()
	t.Fatalf("managed retry did not settle: reservation=%t inFlight=%t frozen=%t proofRequired=%t", reserved, inFlight, frozen, proofRequired)
}

func TestRetryRoleRunsOwnedValidationRestoreProofBeforeOpeningAdmission(t *testing.T) {
	manager, routes, driver := newManagedRetryFixture(t, true, false)
	driver.observeStarted = make(chan struct{})
	driver.observeRelease = make(chan struct{})
	initialMutations := routes.kernelMutationCount()
	if err := manager.RetryRole(context.Background(), "primary"); err != nil {
		t.Fatalf("RetryRole: %v", err)
	}
	select {
	case <-driver.observeStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("managed recovery did not reach restoration observation")
	}
	role, ok := manager.product.Role("primary")
	if !ok || role.State != core.RoleRecovering {
		t.Fatalf("role must remain Recovering while restoration is being observed: %#v", role)
	}
	if result, err := manager.selectedRoutes.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.11/32", Source: LeshyRouteDNS,
	}); err == nil || result.State != "denied" {
		t.Fatalf("selected-route admission must stay closed during restoration: result=%#v err=%v", result, err)
	}
	close(driver.observeRelease)
	waitForManagedRetrySettled(t, manager, false, false)

	calls, starts, publishes, resyncs := driver.snapshot()
	want := []string{"validate", "restore-selected", "observe-restoration"}
	if len(calls) != len(want) {
		t.Fatalf("recovery sequence = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("recovery sequence = %v, want %v", calls, want)
		}
	}
	if starts != 0 || publishes != 0 || resyncs != 0 {
		t.Fatalf("healthy selected retry restarted or republished: starts=%d publish=%d resync=%d", starts, publishes, resyncs)
	}
	if got := routes.kernelMutationCount(); got != initialMutations {
		t.Fatalf("clean selected retry mutated the kernel: before=%d after=%d", initialMutations, got)
	}
	if state := manager.selectedRoutes.roleState("primary"); state.frozen {
		t.Fatal("admission should open after route and publication proof")
	}
	role, ok = manager.product.Role("primary")
	if !ok || !role.Publication.Published || role.Publication.Generation != 2 || !role.Validation.Healthy {
		t.Fatalf("final product publication proof was not committed: %#v", role)
	}
}

func TestRetryRoleDuplicateJoinsAndStaleIdentityKeepsAdmissionClosed(t *testing.T) {
	manager, routes, driver := newManagedRetryFixture(t, true, true)
	initialMutations := routes.kernelMutationCount()
	if err := manager.RetryRole(context.Background(), "primary"); err != nil {
		t.Fatalf("first RetryRole: %v", err)
	}
	select {
	case <-driver.validateStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("managed recovery did not reach validation")
	}
	if err := manager.RetryRole(context.Background(), "primary"); err != nil {
		t.Fatalf("duplicate RetryRole should join the accepted task: %v", err)
	}
	manager.mu.Lock()
	manager.modeGeneration++
	manager.mu.Unlock()
	close(driver.validateRelease)
	waitForManagedRetrySettled(t, manager, true, true)

	calls, starts, publishes, resyncs := driver.snapshot()
	if len(calls) != 1 || calls[0] != "validate" {
		t.Fatalf("stale identity allowed a later recovery step: %v", calls)
	}
	if starts != 0 || publishes != 0 || resyncs != 0 {
		t.Fatalf("stale identity triggered a disruptive operation: starts=%d publish=%d resync=%d", starts, publishes, resyncs)
	}
	if got := routes.kernelMutationCount(); got != initialMutations {
		t.Fatalf("stale identity mutated the kernel: before=%d after=%d", initialMutations, got)
	}
	if state := manager.selectedRoutes.roleState("primary"); !state.frozen || !state.recoveryProofRequired {
		t.Fatalf("stale identity must require fresh proof while frozen: %#v", state)
	}
}

func TestRetryRoleMissingPublicationLeavesFreezeClosedAndRetryable(t *testing.T) {
	manager, routes, driver := newManagedRetryFixture(t, false, false)
	initialMutations := routes.kernelMutationCount()
	if err := manager.RetryRole(context.Background(), "primary"); err != nil {
		t.Fatalf("RetryRole: %v", err)
	}
	waitForManagedRetrySettled(t, manager, true, true)
	calls, starts, publishes, resyncs := driver.snapshot()
	if len(calls) != 3 || calls[0] != "validate" || calls[1] != "restore-selected" || calls[2] != "observe-restoration" {
		t.Fatalf("unexpected non-disruptive recovery sequence: %v", calls)
	}
	if starts != 0 || publishes != 0 || resyncs != 0 {
		t.Fatalf("missing publication caused a restart or reload: starts=%d publish=%d resync=%d", starts, publishes, resyncs)
	}
	if got := routes.kernelMutationCount(); got != initialMutations {
		t.Fatalf("missing publication mutated the kernel: before=%d after=%d", initialMutations, got)
	}
}

func TestRetryRoleForeignParkNeverAcceptsReservation(t *testing.T) {
	manager, routes, driver := newManagedRetryFixture(t, true, false)
	entry := manager.selectedRoutes.RegistrySnapshot("primary")[0]
	routes.mu.Lock()
	routes.rows[keyFor(entry.Prefix)] = []routing.SelectedKernelRow{
		{Kind: routing.SelectedKernelRoute, Route: entry.Desired},
		{Kind: routing.SelectedKernelPark, Park: routing.SelectedParkIdentity{
			Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
			Protocol: 4, Metric: routing.ManagedParkMetric,
		}},
	}
	routes.mu.Unlock()
	if err := manager.RetryRole(context.Background(), "primary"); err == nil {
		t.Fatal("foreign same-prefix park must reject managed recovery")
	}
	manager.mu.Lock()
	reservation := manager.roles["primary"].recoveryReservation
	manager.mu.Unlock()
	manager.selectedRoutes.mu.Lock()
	state := manager.selectedRoutes.roleState("primary")
	quarantined, frozen := state.integrityQuarantined, state.frozen
	manager.selectedRoutes.mu.Unlock()
	calls, _, _, _ := driver.snapshot()
	if reservation != nil || len(calls) != 0 || !quarantined || !frozen {
		t.Fatalf("foreign park must retain quarantine without starting work: reservation=%p calls=%v quarantined=%t frozen=%t", reservation, calls, quarantined, frozen)
	}
}

type underlayReplayDriver struct {
	core.RecoveryDriver
	manager *Manager

	mu                    sync.Mutex
	endpointEpochs        []uint64
	startEpochs           []uint64
	publishEpochs         []uint64
	unfreezeEpochs        []uint64
	startCalls            int
	startActive           int
	maxConcurrentStarts   int
	observeRestorationRun int

	startStarted           chan struct{}
	startRelease           chan struct{}
	observeStarted         chan struct{}
	observeRelease         chan struct{}
	endpointStarted        chan struct{}
	endpointRelease        chan struct{}
	finalUnfreeze          chan struct{}
	endpointOnce           sync.Once
	endpointCalls          int
	endpointActive         int
	maxConcurrentEndpoints int
	finalUnfreezeOnce      sync.Once
}

func recoveryAttemptEpoch(ctx context.Context) (uint64, error) {
	underlay, ok := core.RecoveryAttemptUnderlay(ctx)
	if !ok {
		return 0, errors.New("recovery attempt did not carry an underlay snapshot")
	}
	return underlay.Epoch, nil
}

func (d *underlayReplayDriver) ObserveRoutes(context.Context, string) error { return nil }
func (d *underlayReplayDriver) Park(context.Context, string) error          { return nil }
func (d *underlayReplayDriver) WithdrawSelected(context.Context, string) error {
	return nil
}
func (d *underlayReplayDriver) Withdraw(context.Context, string) error { return nil }
func (d *underlayReplayDriver) Quiesce(context.Context, string) error  { return nil }
func (d *underlayReplayDriver) FreezeSelected(context.Context, string) error {
	return nil
}

func (d *underlayReplayDriver) ApplyEndpoint(ctx context.Context, _ string) error {
	epoch, err := recoveryAttemptEpoch(ctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.endpointEpochs = append(d.endpointEpochs, epoch)
	d.endpointCalls++
	call := d.endpointCalls
	d.endpointActive++
	if d.endpointActive > d.maxConcurrentEndpoints {
		d.maxConcurrentEndpoints = d.endpointActive
	}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.endpointActive--
		d.mu.Unlock()
	}()
	if call == 1 && d.endpointStarted != nil {
		d.endpointOnce.Do(func() { close(d.endpointStarted) })
		<-d.endpointRelease
	}
	return nil
}

func (d *underlayReplayDriver) StartTransport(ctx context.Context, _ string) error {
	epoch, err := recoveryAttemptEpoch(ctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.startEpochs = append(d.startEpochs, epoch)
	d.startCalls++
	call := d.startCalls
	d.startActive++
	if d.startActive > d.maxConcurrentStarts {
		d.maxConcurrentStarts = d.startActive
	}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.startActive--
		d.mu.Unlock()
	}()
	if call == 1 {
		close(d.startStarted)
		<-d.startRelease
	}
	return nil
}

func (d *underlayReplayDriver) Validate(context.Context, string) error { return nil }
func (d *underlayReplayDriver) RestoreSelected(context.Context, string) error {
	return nil
}

func (d *underlayReplayDriver) ObserveRestoration(context.Context, string) error {
	d.mu.Lock()
	d.observeRestorationRun++
	call := d.observeRestorationRun
	d.mu.Unlock()
	if call == 1 {
		close(d.observeStarted)
		<-d.observeRelease
	}
	return nil
}

func (d *underlayReplayDriver) Publish(ctx context.Context, _ string) error {
	epoch, err := recoveryAttemptEpoch(ctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.publishEpochs = append(d.publishEpochs, epoch)
	d.mu.Unlock()
	return nil
}

func (d *underlayReplayDriver) ResyncLeshy(context.Context, string) error      { return nil }
func (d *underlayReplayDriver) Rebind(context.Context, string) error           { return nil }
func (d *underlayReplayDriver) ReloadConfig(context.Context, string) error     { return nil }
func (d *underlayReplayDriver) ReleaseResources(context.Context, string) error { return nil }

func (d *underlayReplayDriver) UnfreezeSelected(ctx context.Context, role string) error {
	if err := (&recoveryDriver{manager: d.manager}).UnfreezeSelected(ctx, role); err != nil {
		return err
	}
	epoch, err := recoveryAttemptEpoch(ctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.unfreezeEpochs = append(d.unfreezeEpochs, epoch)
	d.mu.Unlock()
	d.finalUnfreezeOnce.Do(func() { close(d.finalUnfreeze) })
	return nil
}

func TestUnderlayChangeDuringRecoveryReplaysLatestEpochUnderSameOwner(t *testing.T) {
	manager, _, _ := newManagedRetryFixture(t, true, false)
	driver := &underlayReplayDriver{
		manager:        manager,
		startStarted:   make(chan struct{}),
		startRelease:   make(chan struct{}),
		observeStarted: make(chan struct{}),
		observeRelease: make(chan struct{}),
		finalUnfreeze:  make(chan struct{}),
	}
	manager.SetRecoveryDriver(driver)

	manager.selectedRoutes.mu.Lock()
	selected := manager.selectedRoutes.roleState("primary")
	selected.integrityQuarantined = false
	selected.integrityReason = ""
	selected.recoveryProofRequired = false
	selected.recoveryOwner = nil
	selected.frozen = true
	manager.selectedRoutes.mu.Unlock()

	role, ok := manager.product.Role("primary")
	if !ok {
		t.Fatal("product role disappeared")
	}
	if !manager.product.SetRecovery("primary", role.Recovery, core.RoleFailed, "test transport loss") {
		t.Fatal("could not mark the role failed for a transport recovery")
	}
	role, _ = manager.product.Role("primary")

	manager.mu.Lock()
	manager.roles["primary"].recoveryInFlight = true
	manager.suspended = true
	manager.mu.Unlock()
	firstDone := make(chan error, 1)
	go func() { firstDone <- manager.recoverRole(driver, "primary", role.Operation, 1) }()

	select {
	case <-driver.startStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("first recovery did not reach transport startup")
	}

	applyPath := func(ifindex int, name string) {
		t.Helper()
		manager.applyUnderlayChange(netstate.Change{
			Snapshot: netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: ifindex, Interface: name}},
			Reason:   netstate.ChangeInterface,
		})
	}
	applyPath(3, "eth1")
	applyPath(4, "eth2")
	manager.mu.Lock()
	manager.suspended = false
	manager.mu.Unlock()
	close(driver.startRelease)

	select {
	case err := <-firstDone:
		if !errors.Is(err, core.ErrUnderlayChanged) {
			t.Fatalf("first attempt error=%v, want ErrUnderlayChanged", err)
		}
	case <-time.After(testWaitBudget):
		t.Fatal("first recovery did not stop after the underlay changed")
	}

	select {
	case <-driver.observeStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("recovery did not replay against the latest underlay")
	}
	// This second change lands at the completion boundary: the attempt has
	// applied the epoch-3 endpoint route and validated transport, but has not
	// published or reopened selected-route admission yet.
	manager.mu.Lock()
	manager.suspended = true
	manager.mu.Unlock()
	applyPath(5, "eth3")
	manager.mu.Lock()
	manager.suspended = false
	manager.mu.Unlock()
	close(driver.observeRelease)

	select {
	case <-driver.finalUnfreeze:
	case <-time.After(testWaitBudget):
		t.Fatal("recovery did not finish on the newest underlay epoch")
	}
	deadline := time.After(testWaitBudget)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		role, _ = manager.product.Role("primary")
		manager.mu.Lock()
		inFlight := manager.roles["primary"].recoveryInFlight
		manager.mu.Unlock()
		if role.State == core.RoleReady && !inFlight {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatalf("recovery did not settle Ready: state=%s inFlight=%v", role.State, inFlight)
		}
	}

	driver.mu.Lock()
	endpointEpochs := append([]uint64(nil), driver.endpointEpochs...)
	startEpochs := append([]uint64(nil), driver.startEpochs...)
	publishEpochs := append([]uint64(nil), driver.publishEpochs...)
	unfreezeEpochs := append([]uint64(nil), driver.unfreezeEpochs...)
	maxConcurrentStarts := driver.maxConcurrentStarts
	driver.mu.Unlock()
	if fmt.Sprint(endpointEpochs) != "[1 3 4]" || fmt.Sprint(startEpochs) != "[1 3 4]" {
		t.Fatalf("endpoint/transport epochs diverged: endpoints=%v starts=%v", endpointEpochs, startEpochs)
	}
	if fmt.Sprint(publishEpochs) != "[4]" || fmt.Sprint(unfreezeEpochs) != "[4]" {
		t.Fatalf("stale attempt published or reopened admission: publish=%v unfreeze=%v", publishEpochs, unfreezeEpochs)
	}
	if maxConcurrentStarts != 1 {
		t.Fatalf("recovery owner overlap: max concurrent transport starts=%d", maxConcurrentStarts)
	}
}

func newProcessExitReplayFixture(t *testing.T, driver *underlayReplayDriver) (*Manager, *managedRecoveryReservation, uint64) {
	t.Helper()
	manager, _, _ := newManagedRetryFixture(t, true, false)
	driver.manager = manager
	manager.SetRecoveryDriver(driver)
	identity, err := manager.currentManagedRecoveryIdentity("primary")
	if err != nil {
		t.Fatalf("capture managed recovery identity: %v", err)
	}
	reservation, _, err := manager.reserveManagedRecovery("primary", identity)
	if err != nil {
		t.Fatalf("reserve managed recovery: %v", err)
	}
	manager.mu.Lock()
	current := manager.roles["primary"]
	current.process = nil // The reservation is now in the post-exit handoff phase.
	current.recoveryInFlight = true
	reservation.action = core.ActionRestartToad
	reservation.expectedProcess = nil
	manager.roles["primary"] = current
	attempt := reservation.attemptRevision
	manager.mu.Unlock()
	return manager, reservation, attempt
}

func newUnderlayReplayDriver() *underlayReplayDriver {
	driver := &underlayReplayDriver{
		startStarted:    make(chan struct{}),
		startRelease:    make(chan struct{}),
		observeStarted:  make(chan struct{}),
		observeRelease:  make(chan struct{}),
		endpointStarted: make(chan struct{}),
		endpointRelease: make(chan struct{}),
		finalUnfreeze:   make(chan struct{}),
	}
	close(driver.observeRelease)
	return driver
}

func applyTestUnderlay(manager *Manager, ifindex int, name string) {
	snapshot := netstate.Snapshot{}
	if ifindex > 0 {
		snapshot.IPv4 = &netstate.Path{Family: 4, IfIndex: ifindex, Interface: name}
	}
	manager.applyUnderlayChange(netstate.Change{Snapshot: snapshot, Reason: netstate.ChangeInterface})
}

func waitProcessExitReservation(t *testing.T, manager *Manager, reservation *managedRecoveryReservation, wantInFlight bool, epoch uint64) {
	t.Helper()
	deadline := time.Now().Add(testWaitBudget)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		current := manager.roles["primary"]
		ready := current.recoveryReservation == reservation && current.recoveryInFlight == wantInFlight &&
			current.recoveryPendingEpoch == epoch
		manager.mu.Unlock()
		if ready {
			return
		}
		<-ticker.C
	}
	manager.mu.Lock()
	current := manager.roles["primary"]
	manager.mu.Unlock()
	t.Fatalf("managed process-exit reservation did not settle: reservation=%p current=%#v wantInFlight=%t epoch=%d",
		reservation, current, wantInFlight, epoch)
}

func TestManagedProcessExitReplaysSameReservationOnLatestUsableUnderlay(t *testing.T) {
	driver := newUnderlayReplayDriver()
	manager, reservation, firstAttempt := newProcessExitReplayFixture(t, driver)
	t.Cleanup(func() {
		select {
		case <-driver.endpointRelease:
		default:
			close(driver.endpointRelease)
		}
		select {
		case <-driver.startRelease:
		default:
			close(driver.startRelease)
		}
	})
	firstDone := make(chan error, 1)
	go func() { firstDone <- manager.recoverManagedProcessExit(driver, "primary", reservation, firstAttempt) }()
	select {
	case <-driver.endpointStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("epoch-1 process-exit recovery did not reach endpoint proof")
	}

	applyTestUnderlay(manager, 0, "") // Epoch 2 has no usable path.
	close(driver.endpointRelease)
	select {
	case err := <-firstDone:
		if !errors.Is(err, core.ErrUnderlayChanged) {
			t.Fatalf("epoch-1 attempt error=%v, want ErrUnderlayChanged", err)
		}
	case <-time.After(testWaitBudget):
		t.Fatal("epoch-1 recovery did not stop after the underlay changed")
	}
	waitProcessExitReservation(t, manager, reservation, false, 2)
	manager.mu.Lock()
	if reservation.attemptRevision != firstAttempt || reservation.currentIdentity().UnderlayEpoch != 1 {
		manager.mu.Unlock()
		t.Fatalf("unusable epoch advanced the attempt identity: attempt=%d identity=%#v", reservation.attemptRevision, reservation.currentIdentity())
	}
	manager.mu.Unlock()

	applyTestUnderlay(manager, 3, "eth2") // Epoch 3 replays under the same owner.
	select {
	case <-driver.startStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("epoch-3 recovery did not reach transport startup")
	}
	driver.mu.Lock()
	endpointEpochs := append([]uint64(nil), driver.endpointEpochs...)
	startEpochs := append([]uint64(nil), driver.startEpochs...)
	maxConcurrentEndpoints := driver.maxConcurrentEndpoints
	driver.mu.Unlock()
	manager.mu.Lock()
	current := manager.roles["primary"]
	secondAttempt := reservation.attemptRevision
	identity := reservation.currentIdentity()
	sameOwner := current.recoveryReservation == reservation && current.recoveryInFlight
	manager.mu.Unlock()
	if !sameOwner || secondAttempt != firstAttempt+1 || identity.UnderlayEpoch != 3 {
		t.Fatalf("replay did not advance one attempt under the same reservation: sameOwner=%t attempt=%d identity=%#v",
			sameOwner, secondAttempt, identity)
	}
	if fmt.Sprint(endpointEpochs) != "[1 3]" || fmt.Sprint(startEpochs) != "[3]" || maxConcurrentEndpoints != 1 {
		t.Fatalf("transport was not preceded by a serialized latest-epoch endpoint proof: endpoints=%v starts=%v maxConcurrentEndpoints=%d",
			endpointEpochs, startEpochs, maxConcurrentEndpoints)
	}
	if manager.managedRecoveryAttemptCurrent("primary", reservation, firstAttempt) {
		t.Fatal("old recovery attempt still has commit authority after replay")
	}

	if err := manager.DisconnectRole("primary"); err != nil {
		t.Fatalf("disconnect while replay is awaiting transport completion: %v", err)
	}
	close(driver.startRelease)
	deadline := time.Now().Add(testWaitBudget)
	for time.Now().Before(deadline) {
		driver.mu.Lock()
		active := driver.startActive
		driver.mu.Unlock()
		manager.mu.Lock()
		current = manager.roles["primary"]
		settled := active == 0 && current.recoveryReservation == nil
		manager.mu.Unlock()
		if settled {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	productRole, _ := manager.product.Role("primary")
	if productRole.Desired || productRole.State != core.RoleStopped {
		t.Fatalf("late recovery callback reopened a disconnected role: desired=%t state=%s", productRole.Desired, productRole.State)
	}
}

func TestDisconnectBeforeManagedProcessExitHandoffPreventsReplay(t *testing.T) {
	driver := newUnderlayReplayDriver()
	manager, reservation, firstAttempt := newProcessExitReplayFixture(t, driver)
	t.Cleanup(func() {
		select {
		case <-driver.endpointRelease:
		default:
			close(driver.endpointRelease)
		}
		select {
		case <-driver.startRelease:
		default:
			close(driver.startRelease)
		}
	})
	firstDone := make(chan error, 1)
	go func() { firstDone <- manager.recoverManagedProcessExit(driver, "primary", reservation, firstAttempt) }()
	select {
	case <-driver.endpointStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("epoch-1 process-exit recovery did not reach endpoint proof")
	}
	applyTestUnderlay(manager, 0, "")
	close(driver.endpointRelease)
	select {
	case err := <-firstDone:
		if !errors.Is(err, core.ErrUnderlayChanged) {
			t.Fatalf("epoch-1 attempt error=%v, want ErrUnderlayChanged", err)
		}
	case <-time.After(testWaitBudget):
		t.Fatal("epoch-1 recovery did not stop after the underlay changed")
	}
	waitProcessExitReservation(t, manager, reservation, false, 2)
	if err := manager.DisconnectRole("primary"); err != nil {
		t.Fatalf("disconnect before the underlay replay handoff: %v", err)
	}
	applyTestUnderlay(manager, 3, "eth2")
	time.Sleep(25 * time.Millisecond)
	driver.mu.Lock()
	endpointEpochs := append([]uint64(nil), driver.endpointEpochs...)
	startEpochs := append([]uint64(nil), driver.startEpochs...)
	driver.mu.Unlock()
	manager.mu.Lock()
	current := manager.roles["primary"]
	manager.mu.Unlock()
	productRole, _ := manager.product.Role("primary")
	if current.recoveryReservation != nil || len(endpointEpochs) != 1 || len(startEpochs) != 0 ||
		productRole.Desired || productRole.State != core.RoleStopped {
		t.Fatalf("disconnect was not final before handoff: reservation=%p endpoints=%v starts=%v desired=%t state=%s",
			current.recoveryReservation, endpointEpochs, startEpochs, productRole.Desired, productRole.State)
	}
}

func TestHardRecoveryFailuresPreserveDesiredAndReplayAfterUnderlayReturn(t *testing.T) {
	manager, _, sameEpochDriver := newManagedRetryFixture(t, true, false)
	role, ok := manager.product.Role("primary")
	if !ok {
		t.Fatal("product role disappeared")
	}
	identity, ok := manager.captureRecoveryFailureIdentity("primary", role.Operation, manager.currentUnderlay().Epoch)
	if !ok {
		t.Fatal("could not capture the current recovery identity")
	}
	for i := 0; i < 3; i++ {
		manager.trackRecoveryFailure("primary", identity, errors.New("add endpoint route: network is unreachable"))
	}
	role, _ = manager.product.Role("primary")
	if !role.Desired || role.State != core.RoleFailed {
		t.Fatalf("hard failures must mark execution failed without clearing desired: desired=%t state=%s", role.Desired, role.State)
	}
	manager.mu.Lock()
	enabled := manager.roles["primary"].enabled
	manager.mu.Unlock()
	if !enabled {
		t.Fatal("hard failures changed Manager's enabled intent")
	}
	manager.mu.Lock()
	process := manager.roles["primary"].process
	manager.mu.Unlock()
	for i, routeReady := range []bool{false, true} {
		live, accepted := manager.observeToadSnapshotForProcess("primary", process, toadctl.Snapshot{
			Generation: 7, Revision: uint64(i + 2), State: "quiesced", RouteReady: routeReady,
			Reason: "recovery is waiting for a usable underlay epoch",
		})
		if !live || !accepted {
			t.Fatalf("same-epoch Toad snapshot was rejected: live=%v accepted=%v", live, accepted)
		}
		if routeReady {
			manager.scheduleValidation("primary", process)
		} else {
			manager.scheduleRouteTargetRecovery("primary", process)
		}
	}
	role, _ = manager.product.Role("primary")
	calls, _, _, _ := sameEpochDriver.snapshot()
	if role.State != core.RoleFailed || len(calls) != 0 {
		t.Fatalf("same-epoch snapshots must preserve Failed without retrying: state=%s calls=%v", role.State, calls)
	}

	driver := &underlayReplayDriver{
		manager:        manager,
		startStarted:   make(chan struct{}),
		startRelease:   make(chan struct{}),
		observeStarted: make(chan struct{}),
		observeRelease: make(chan struct{}),
		finalUnfreeze:  make(chan struct{}),
	}
	manager.SetRecoveryDriver(driver)
	manager.selectedRoutes.mu.Lock()
	selected := manager.selectedRoutes.roleState("primary")
	selected.integrityQuarantined = false
	selected.integrityReason = ""
	selected.recoveryProofRequired = false
	selected.recoveryOwner = nil
	selected.frozen = true
	manager.selectedRoutes.mu.Unlock()

	applyPath := func(ifindex int, name string) {
		t.Helper()
		manager.applyUnderlayChange(netstate.Change{
			Snapshot: netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: ifindex, Interface: name}},
			Reason:   netstate.ChangeInterface,
		})
	}
	applyPath(3, "eth1")
	select {
	case <-driver.startStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("returning underlay did not start recovery")
	}
	applyPath(4, "eth2")
	close(driver.startRelease)
	select {
	case <-driver.observeStarted:
	case <-time.After(testWaitBudget):
		t.Fatal("recovery did not replay on the newest underlay epoch")
	}

	driver.mu.Lock()
	endpointEpochs := append([]uint64(nil), driver.endpointEpochs...)
	startEpochs := append([]uint64(nil), driver.startEpochs...)
	maxConcurrentStarts := driver.maxConcurrentStarts
	driver.mu.Unlock()
	if fmt.Sprint(endpointEpochs) != "[2 3]" || fmt.Sprint(startEpochs) != "[2 3]" {
		t.Fatalf("replay must prove the latest endpoint before transport: endpoints=%v starts=%v", endpointEpochs, startEpochs)
	}
	if maxConcurrentStarts != 1 {
		t.Fatalf("recovery owner overlap: max concurrent transport starts=%d", maxConcurrentStarts)
	}
	close(driver.observeRelease)
	select {
	case <-driver.finalUnfreeze:
	case <-time.After(testWaitBudget):
		t.Fatal("recovery did not reopen admission after publication proof")
	}

	deadline := time.After(testWaitBudget)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		role, _ = manager.product.Role("primary")
		manager.mu.Lock()
		inFlight := manager.roles["primary"].recoveryInFlight
		manager.mu.Unlock()
		if role.State == core.RoleReady && !inFlight {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatalf("recovery did not settle Ready: state=%s desired=%t inFlight=%v", role.State, role.Desired, inFlight)
		}
	}
}

func TestUnderlayChangePreservesEpochForFailedRoleWithoutProcess(t *testing.T) {
	manager, _, _ := newManagedRetryFixture(t, true, false)
	productRole, ok := manager.product.Role("primary")
	if !ok || !manager.product.SetRecovery("primary", productRole.Recovery, core.RoleFailed, "underlay route unavailable") {
		t.Fatal("could not mark the role failed")
	}
	manager.mu.Lock()
	current := manager.roles["primary"]
	current.process = nil
	current.recoveryInFlight = false
	current.recoveryReservation = nil
	manager.roles["primary"] = current
	manager.mu.Unlock()

	manager.applyUnderlayChange(netstate.Change{
		Snapshot: netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 3, Interface: "eth1"}},
		Reason:   netstate.ChangeInterface,
	})

	manager.mu.Lock()
	current = manager.roles["primary"]
	manager.mu.Unlock()
	productRole, _ = manager.product.Role("primary")
	if current.recoveryPendingEpoch != manager.currentUnderlay().Epoch || current.recoveryPendingEpoch == 0 {
		t.Fatalf("latest epoch was not retained while the role had no process: pending=%d underlay=%d", current.recoveryPendingEpoch, manager.currentUnderlay().Epoch)
	}
	if productRole.State != core.RoleRecovering {
		t.Fatalf("failed desired role did not remain recoverable after underlay return: %s", productRole.State)
	}
}
