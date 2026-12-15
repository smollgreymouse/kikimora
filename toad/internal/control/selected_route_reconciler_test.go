package control

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/platform"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

// The 08D1 §37.12 owning regression suite for the selected-route reconciler.

// fakeObservationSource is a controllable platform.SelectedRouteObservation.
type fakeObservationSource struct {
	mu        syncMutex
	sequence  uint64
	snapErr   error
	snapGate  chan struct{}
	rows      map[netip.Prefix][]routing.SelectedKernelRow
	snapshots int
	// subscribeErr/subscribeCalls script the native observer surface: an
	// unsupported observer (§4.3) must degrade to the periodic audit
	// instead of failing the authority proof.
	subscribeErr   error
	subscribeCalls int
}

type syncMutex = struct {
	mu sync.Mutex
}

// reconcilerHarness wires a manager + reconciler with injectable clocks and
// a scripted platform.
type reconcilerHarness struct {
	manager  *Manager
	sr       *SelectedRouteManager
	rec      *selectedRouteReconciler
	fake     *selectedRoutesFake
	obs      *fakeObservationSource
	tick     chan tick
	stopTick func()
}

func newReconcilerHarness(t *testing.T, role string) *reconcilerHarness {
	t.Helper()
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, role, "openconnect")}, &fakeLauncher{}, "")
	if err != nil {
		t.Fatal(err)
	}
	manager.monitorCancel()
	t.Cleanup(func() { _ = manager.Close() })

	fake := newSelectedRoutesFake()
	obs := &fakeObservationSource{rows: make(map[netip.Prefix][]routing.SelectedKernelRow)}
	manager.selectedRoutes.SetRoutes(&observationFake{selectedRoutesFake: fake, source: obs})
	activateManagedRoleForTest(manager, role)

	h := &reconcilerHarness{
		manager: manager,
		sr:      manager.selectedRoutes,
		fake:    fake,
		obs:     obs,
	}
	h.rec = &selectedRouteReconciler{
		manager:       manager,
		routes:        manager.selectedRoutes.routes,
		auditInterval: time.Hour, // deterministic: only explicit audits run
		debounce:      10 * time.Millisecond,
	}
	h.rec.newTicker = func(interval time.Duration) (chan tick, func()) {
		h.tick = make(chan tick, 8)
		return h.tick, func() {}
	}
	h.sr.reconciler = h.rec
	h.sr.observation = obs
	return h
}

// observationFake forwards the RouteManager surface to the fake and the
// observation surface to the scripted source.
type observationFake struct {
	*selectedRoutesFake
	source *fakeObservationSource
}

func (o *observationFake) CurrentSelectedRouteSequence() uint64 {
	o.source.mu.mu.Lock()
	defer o.source.mu.mu.Unlock()
	return o.source.sequence
}

func (o *observationFake) SnapshotSelectedRoutes(ctx context.Context) (map[netip.Prefix][]routing.SelectedKernelRow, error) {
	o.source.mu.mu.Lock()
	o.source.snapshots++
	snapErr := o.source.snapErr
	rows := o.source.rows
	if o.source.snapGate != nil {
		gate := o.source.snapGate
		o.source.mu.mu.Unlock()
		<-gate
		o.source.mu.mu.Lock()
	}
	o.source.mu.mu.Unlock()
	if snapErr != nil {
		return nil, snapErr
	}
	out := make(map[netip.Prefix][]routing.SelectedKernelRow, len(rows))
	for prefix, list := range rows {
		out[prefix] = append(out[prefix], list...)
	}
	return out, nil
}

func (o *observationFake) SubscribeSelectedRouteInvalidations(ctx context.Context) (<-chan routing.SelectedRouteInvalidation, error) {
	o.source.mu.mu.Lock()
	o.source.subscribeCalls++
	subscribeErr := o.source.subscribeErr
	o.source.mu.mu.Unlock()
	if subscribeErr != nil {
		return nil, subscribeErr
	}
	ch := make(chan routing.SelectedRouteInvalidation)
	close(ch)
	return ch, nil
}

func (o *observationFake) NormalizeSelectedRoute(ctx context.Context, d routing.SelectedRouteDesired) (routing.SelectedRouteIdentity, error) {
	return o.selectedRoutesFake.NormalizeSelectedRoute(ctx, d)
}

// CurrentSelectedRouteSequence implements the observation surface.
func (f *fakeObservationSource) CurrentSelectedRouteSequence() uint64 {
	return f.currentSequence()
}

func (f *fakeObservationSource) advance() uint64 {
	f.mu.mu.Lock()
	defer f.mu.mu.Unlock()
	f.sequence++
	return f.sequence
}

func (f *fakeObservationSource) setRows(prefix netip.Prefix, rows []routing.SelectedKernelRow) {
	f.mu.mu.Lock()
	defer f.mu.mu.Unlock()
	f.rows[prefix] = rows
}

// seedActive registers an Active record and mints its token.
func seedActive(t *testing.T, h *reconcilerHarness, prefixText string, ifindex int) routing.SelectedRoute {
	t.Helper()
	prefix := netip.MustParsePrefix(prefixText)
	desired := routing.SelectedRouteDesired{Role: "primary", Prefix: prefix, IfIndex: ifindex}
	identity, err := h.fake.NormalizeSelectedRoute(context.Background(), desired)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.sr.registry.Reserve("primary", "primary", prefix, routing.SelectedDNS, 1, 1, "kk0", identity); err != nil {
		t.Fatal(err)
	}
	if err := h.sr.registry.MarkApplying("primary", prefix); err != nil {
		t.Fatal(err)
	}
	if err := h.sr.registry.MarkActive("primary", prefix, identity); err != nil {
		t.Fatal(err)
	}
	entry, _ := h.sr.registryEntry("primary", prefix)
	h.sr.mintVerificationToken("primary", *entry)
	h.obs.setRows(prefix, []routing.SelectedKernelRow{{
		Kind:  routing.SelectedKernelRoute,
		Route: identity,
	}})
	return *entry
}

// TestInitialObserverFailureKeepsAuthorityClosed: §37.1/§44.
func TestInitialObserverFailureKeepsAuthorityClosed(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	// No writer wired: the proof fails and the gate stays closed.
	h.rec.routes = nil
	if _, err := h.rec.initialAuthorityProof(context.Background()); err == nil {
		t.Fatal("a missing writer must fail the initial proof")
	}
	if h.sr.authorityReady.Load() {
		t.Fatal("the gate must stay closed after a failed proof")
	}
}

// TestInitialAuditFailureKeepsAuthorityClosed: §37.1/§44.
func TestInitialAuditFailureKeepsAuthorityClosed(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	seedActive(t, h, "203.0.113.10/32", 5)
	h.obs.snapErr = errors.New("snapshot unavailable")
	if _, err := h.rec.initialAuthorityProof(context.Background()); err == nil {
		t.Fatal("a failing snapshot must fail the initial proof")
	}
	if h.sr.authorityReady.Load() {
		t.Fatal("the gate must stay closed after a failed snapshot")
	}
	if h.obs.snapshotCount() != 1 {
		t.Fatalf("one snapshot attempt expected: %d", h.obs.snapshotCount())
	}
}

// TestObserverlessPlatformProvesAuthorityThroughAudit: §4.3 — a platform
// without a native route observer (darwin, the unsupported stub) opens the
// authority gate from the initial stable reconcile and the periodic audit
// owns drift. The proof must not fail startup and the run loop must not
// attempt replacement subscriptions forever.
func TestObserverlessPlatformProvesAuthorityThroughAudit(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	h.obs.subscribeErr = platform.ErrSelectedRouteObserverUnsupported
	// run() drives its own real ticker; a short audit interval exercises the
	// audit-only loop deterministically enough for the subscribe assertion.
	h.rec.auditInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		h.rec.run(ctx, ready)
		close(done)
	}()

	select {
	case proofErr := <-ready:
		if proofErr != nil {
			t.Fatalf("an unsupported observer must not fail the initial proof: %v", proofErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the proof never reported readiness")
	}
	if !h.sr.authorityReady.Load() {
		t.Fatal("the gate must open after the audit-only proof")
	}
	h.obs.mu.mu.Lock()
	subscribeCalls := h.obs.subscribeCalls
	h.obs.mu.mu.Unlock()
	if subscribeCalls != 1 {
		t.Fatalf("exactly one subscribe attempt expected, got %d", subscribeCalls)
	}

	// Several audit periods pass: the audit-only loop keeps running and
	// never attempts a replacement subscription.
	time.Sleep(100 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("the audit-only loop exited on its own")
	default:
	}
	h.obs.mu.mu.Lock()
	subscribeCalls = h.obs.subscribeCalls
	h.obs.mu.mu.Unlock()
	if subscribeCalls != 1 {
		t.Fatalf("the audit-only loop must not re-subscribe, got %d attempts", subscribeCalls)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the audit-only loop never stopped on context cancellation")
	}
}

// TestWriterlessPlatformOpensVacuousAuthority: §4 — a platform with no
// selected-route writer surface at all (darwin) has nothing to prove: the
// gate opens vacuously, the audit idles, and startup must not fail.
func TestWriterlessPlatformOpensVacuousAuthority(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	h.obs.subscribeErr = platform.ErrSelectedRouteObserverUnsupported
	h.obs.snapErr = platform.ErrSelectedRouteUnsupported

	session, err := h.rec.initialAuthorityProof(context.Background())
	if err != nil {
		t.Fatalf("a writerless platform must not fail the initial proof: %v", err)
	}
	if !session.observerless || session.Events != nil {
		t.Fatalf("the writerless proof must be observerless: %#v", session)
	}
	if !h.sr.authorityReady.Load() {
		t.Fatal("the gate must open vacuously on a writerless platform")
	}
	if !h.rec.writerUnsupported.Load() {
		t.Fatal("the writer-unsupported flag must be set")
	}
	if err := h.rec.audit(context.Background()); err != nil {
		t.Fatalf("the audit must idle on a writerless platform: %v", err)
	}
}

// scriptedSnapshotFake moves the observation sequence during the first
// snapshot and is quiet afterwards.
type scriptedSnapshotFake struct {
	observationFake
	movements int
}

func (s *scriptedSnapshotFake) SnapshotSelectedRoutes(ctx context.Context) (map[netip.Prefix][]routing.SelectedKernelRow, error) {
	if s.movements == 0 {
		s.movements++
		// The event lands "during" the snapshot: the sequence moves under
		// the read.
		s.source.advance()
	}
	return s.observationFake.SnapshotSelectedRoutes(ctx)
}

// stableSnapshotErr exposes the error for the discard assertion.
func (r *selectedRouteReconciler) stableSnapshotErr(ctx context.Context) error {
	_, err := r.stableSnapshot(ctx)
	return err
}

// TestStableSnapshotDiscardsEventDuringRead: §37.2/§44 — an event injected
// between the snapshot start and completion discards the stale observation;
// the loop retries and the quiet snapshot succeeds with the current
// sequence.
func TestStableSnapshotDiscardsEventDuringRead(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	seedActive(t, h, "203.0.113.10/32", 5)

	scripted := &scriptedSnapshotFake{observationFake: observationFake{
		selectedRoutesFake: h.fake,
		source:             h.obs,
	}}
	h.rec.routes = scripted

	// The first attempt discards the stale snapshot; the retry succeeds.
	snap, err := h.rec.stableSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Sequence != h.obs.currentSequence() {
		t.Fatalf("the stable snapshot must carry the current sequence: %d vs %d",
			snap.Sequence, h.obs.currentSequence())
	}
}

// TestStaleParkSnapshotCannotQuarantineAfterRouteEvent: an audit snapshot
// can become stale after its read while it waits for the role mutation lock.
// A transient park from a completed handover must not quarantine the role
// after the observer has already reported that the kernel changed.
func TestStaleParkSnapshotCannotQuarantineAfterRouteEvent(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)
	park, err := h.fake.NormalizeManagedPark(context.Background(), entry.Prefix)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := stableSelectedSnapshot{
		Rows: map[netip.Prefix][]routing.SelectedKernelRow{
			entry.Prefix: {{Kind: routing.SelectedKernelPark, Park: park}},
		},
		Sequence: h.obs.currentSequence(),
	}

	// The completed handover has restored the exact selected route and the
	// native observer has advanced beyond the snapshot sequence.
	h.obs.setRows(entry.Prefix, []routing.SelectedKernelRow{{
		Kind:  routing.SelectedKernelRoute,
		Route: entry.Desired,
	}})
	h.obs.advance()
	if err := h.rec.reconcileSnapshotChecked(context.Background(), snapshot); err == nil {
		t.Fatal("a snapshot made stale by a route event must be discarded")
	}
	if state := h.sr.roleState("primary"); state.integrityQuarantined {
		t.Fatalf("a stale park row must not quarantine the role: %s", state.integrityReason)
	}
	if err := h.rec.auditSnapshot(context.Background()); err != nil {
		t.Fatalf("a fresh snapshot with the exact selected route must pass: %v", err)
	}
}

func TestRetiredParkSnapshotCannotQuarantineBeforeRouteEvent(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)
	park, err := h.fake.NormalizeManagedPark(context.Background(), entry.Prefix)
	if err != nil {
		t.Fatal(err)
	}
	// The park was retired under applyMu after the snapshot, but the
	// native observer has not delivered the corresponding event yet.
	snapshot := stableSelectedSnapshot{
		Rows: map[netip.Prefix][]routing.SelectedKernelRow{
			entry.Prefix: {{Kind: routing.SelectedKernelPark, Park: park}},
		},
		Sequence: h.obs.currentSequence(),
	}
	if err := h.rec.reconcileSnapshotChecked(context.Background(), snapshot); err != nil {
		t.Fatalf("a retired park must be checked against the current kernel: %v", err)
	}
	if state := h.sr.roleState("primary"); state.integrityQuarantined {
		t.Fatalf("a retired park must not quarantine the role: %s", state.integrityReason)
	}
}

// TestAuditAdvancesProcessedSequenceOnlyOnSuccess: §37.2/§40.4.
func TestAuditAdvancesProcessedSequenceOnlyOnSuccess(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	seedActive(t, h, "203.0.113.10/32", 5)
	h.obs.advance() // an event the audit must observe

	h.rec.audit(context.Background())
	if got := h.rec.processedSequence.Load(); got != h.obs.currentSequence() {
		t.Fatalf("a successful audit must advance the processed sequence to %d, got %d",
			h.obs.currentSequence(), got)
	}

	// A failing audit must NOT advance the processed sequence.
	h.obs.snapErr = errors.New("down")
	before := h.rec.processedSequence.Load()
	h.obs.advance()
	h.rec.audit(context.Background())
	if got := h.rec.processedSequence.Load(); got != before {
		t.Fatalf("a failed audit must not advance the processed sequence: %d -> %d", before, got)
	}
}

// TestActiveDriftRepairsThroughPendingCheckpoint: §37.4/§44 — the external
// delete of an Active row repairs exactly once through BeginRepair and the
// Pending checkpoint.
func TestActiveDriftRepairsThroughPendingCheckpoint(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)

	// The external delete: the snapshot no longer holds the row.
	h.obs.setRows(entry.Prefix, nil)

	checkpoints := make([]string, 0, 4)
	h.sr.SetFailpoint(func(point, role string, prefix netip.Prefix) error {
		if point == "route.after_pending_checkpoint" {
			checkpoints = append(checkpoints, "pending")
		}
		return nil
	})

	if err := h.rec.reconcileSnapshotChecked(context.Background(), stableSelectedSnapshot{
		Rows:     map[netip.Prefix][]routing.SelectedKernelRow{},
		Sequence: h.obs.currentSequence(),
	}); err != nil {
		t.Fatal(err)
	}

	// The record came back Active with the same Desired (BeginRepair kept
	// the identity) and the repair counted.
	if got := h.sr.RegistrySnapshot("primary")[0].State; got != routing.SelectedActive {
		t.Fatalf("the repair must land Active, got %q", got)
	}
	if len(checkpoints) != 1 {
		t.Fatalf("the repair must pass through the Pending checkpoint once: %v", checkpoints)
	}
	if h.sr.Diagnostics("primary").DriftRepairs != 1 {
		t.Fatalf("DriftRepairs must count the repair: %#v", h.sr.Diagnostics("primary"))
	}
}

// TestForeignRowQuarantinesFromAudit: §37.11/§31.21/§44 — an unauthorized
// same-prefix row quarantines instead of overwriting, and a RetryRole with
// the conflict still present keeps the quarantine.
func TestForeignRowQuarantinesFromAudit(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	h.sr.roleRuntime = func(string) (core.RoleRuntime, bool) {
		return readyRuntime("primary", true, false), true
	}
	entry := seedActive(t, h, "203.0.113.10/32", 5)

	// A foreign row occupies the prefix.
	h.obs.setRows(entry.Prefix, []routing.SelectedKernelRow{{
		Kind:        routing.SelectedKernelForeign,
		Description: "foreign fixture",
	}})
	err := h.rec.reconcileSnapshotChecked(context.Background(), stableSelectedSnapshot{
		Rows:     h.obs.snapshotRows(),
		Sequence: h.obs.currentSequence(),
	})
	if err == nil {
		t.Fatal("a foreign row must fail the audit")
	}
	state := h.sr.roleState("primary")
	if !state.integrityQuarantined {
		t.Fatal("the role must be quarantined")
	}
	if !state.frozen {
		t.Fatal("the quarantine must freeze the role")
	}

	// The conflict remains: read-only retry proof refuses with zero
	// destructive mutation.
	if _, err := h.sr.retryQuarantinedRole(context.Background(), "primary"); err == nil {
		t.Fatal("a retry while the conflict remains must be refused")
	}
	if !h.sr.roleState("primary").integrityQuarantined {
		t.Fatal("the quarantine must persist while the conflict remains")
	}

	// The conflict is gone: the retry returns an exact read-only proof but
	// leaves quarantine/freeze for Manager's accepted managed recovery.
	h.obs.setRows(entry.Prefix, []routing.SelectedKernelRow{{
		Kind:  routing.SelectedKernelRoute,
		Route: entry.Desired,
	}})
	if _, err := h.sr.retryQuarantinedRole(context.Background(), "primary"); err != nil {
		t.Fatalf("the retry must prove a resolved quarantine: %v", err)
	}
	if !h.sr.roleState("primary").integrityQuarantined {
		t.Fatal("the read-only proof must leave quarantine until recovery is accepted")
	}
	if !h.sr.roleState("primary").frozen {
		t.Fatal("the role must stay frozen until the recovery owns the Unfreeze")
	}
}

// TestRetireRecordPreservesParkUntilExactCleanup: §37.6/§44.
func TestRetireRecordPreservesParkUntilExactCleanup(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)

	park := routing.SelectedParkIdentity{
		Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
		Protocol: 4, Metric: routing.ManagedParkMetric,
	}
	if err := h.sr.registry.ReservePark("primary", entry.Prefix, park, false); err != nil {
		t.Fatal(err)
	}
	if err := h.sr.registry.MarkParkApplying("primary", entry.Prefix); err != nil {
		t.Fatal(err)
	}
	if err := h.sr.registry.MarkParkActive("primary", entry.Prefix, park); err != nil {
		t.Fatal(err)
	}

	// The fake's park surface reports the exact park present.
	h.fake.parkRows[entry.Prefix.String()] = park

	state := h.sr.roleState("primary")
	state.applyMu.Lock()
	err := h.sr.retireRecordLocked(context.Background(), "primary", entry.Prefix)
	state.applyMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if remaining := h.sr.RegistrySnapshot("primary"); len(remaining) != 0 {
		t.Fatalf("the registry entry must be gone after the retirement: %#v", remaining)
	}
	// The park transaction completed before the registry removal.
	if calls := h.fake.parkRemoves; calls != 1 {
		t.Fatalf("the exact park removal must run once: %d", calls)
	}
}

// TestInterfaceInvalidationRequestsRecovery: §37.9/§44 — an interface
// invalidation requests the full managed recovery for every affected role.
func TestInterfaceInvalidationRequestsRecovery(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	seedActive(t, h, "203.0.113.10/32", 5)

	// The recovery request path requires a driver; inject a recording one.
	driver := &managedSequenceDriver{manager: h.manager}
	h.manager.SetRecoveryDriver(driver)
	h.manager.selectedRoutes.roleRuntime = func(string) (core.RoleRuntime, bool) {
		return readyRuntime("primary", true, true), true
	}
	h.manager.mu.Lock()
	if r, ok := h.manager.roles["primary"]; ok {
		r.enabled = true
		r.process = &fakeProcess{done: make(chan error, 1)}
		h.manager.roles["primary"] = r
	}
	h.manager.mu.Unlock()
	if err := h.manager.product.SetRoleDesired(context.Background(), "primary", true); err != nil {
		t.Fatal(err)
	}
	h.manager.applyUnderlayChange(netstate.Change{
		Snapshot: netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}},
		Reason:   netstate.ChangeInitial,
	})
	drift := toadctl.Snapshot{
		Generation: 10, Revision: 2, State: "degraded", RouteReady: false,
		InterfaceName: "kkprimary", IfIndex: 7, MTU: 1380,
		Addresses:    []string{"10.0.0.1/24"},
		Capabilities: toadctl.Capabilities{Validate: true, RestartTransportKeepingTUN: true},
	}
	if live, accepted := h.manager.observeToadSnapshotForProcess("primary", h.manager.roles["primary"].process, drift); !live || !accepted {
		t.Fatalf("drift snapshot rejected: live=%v accepted=%v", live, accepted)
	}
	if !h.manager.product.SetRecovery("primary", core.RecoveryState{}, core.RoleRecovering, "fixture route-target loss") {
		t.Fatal("the role must enter recovering")
	}

	h.sr.handleInterfaceInvalidation(context.Background(), 7)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(driver.recordedSteps()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	steps := driver.recordedSteps()
	if len(steps) == 0 {
		t.Fatal("an interface invalidation must request the managed recovery")
	}
	if steps[0] != core.RecoveryFreezeSelected {
		t.Fatalf("the managed sequence must start with freeze-selected: %v", steps)
	}
}

// snapshotRows exposes the observation rows for one-shot proofs.
func (f *fakeObservationSource) snapshotRows() map[netip.Prefix][]routing.SelectedKernelRow {
	out := make(map[netip.Prefix][]routing.SelectedKernelRow, len(f.rows))
	for prefix, list := range f.rows {
		out[prefix] = append(out[prefix], list...)
	}
	return out
}

func (f *fakeObservationSource) currentSequence() uint64 {
	f.mu.mu.Lock()
	defer f.mu.mu.Unlock()
	return f.sequence
}

func (f *fakeObservationSource) snapshotCount() int {
	f.mu.mu.Lock()
	defer f.mu.mu.Unlock()
	return f.snapshots
}

// sessionCountingFake counts native subscriptions and closes the channel on
// cancellation — the Linux NotifyRouteChange2/RouteSubscribe contract.
type sessionCountingFake struct {
	observationFake
	registers   int
	unregisters int
	closed      chan struct{}
	mu          sync.Mutex
}

// subscribeCountingFake routes Subscribe through the counting register so
// the session test observes the exact native subscription count.
type subscribeCountingFake struct {
	sessionCountingFake
}

func (s *subscribeCountingFake) SubscribeSelectedRouteInvalidations(context.Context) (<-chan routing.SelectedRouteInvalidation, error) {
	out := make(chan routing.SelectedRouteInvalidation, 8)
	s.mu.Lock()
	s.registers++
	s.mu.Unlock()
	return out, nil
}

// ctxClosingFake models the platform subscription contract: the returned
// stream closes when the subscription context is canceled.
type ctxClosingFake struct {
	observationFake
	out chan routing.SelectedRouteInvalidation
}

func (f *ctxClosingFake) SubscribeSelectedRouteInvalidations(ctx context.Context) (<-chan routing.SelectedRouteInvalidation, error) {
	f.out = make(chan routing.SelectedRouteInvalidation)
	go func() {
		<-ctx.Done()
		close(f.out)
	}()
	return f.out, nil
}

// TestFailedProofCancelsRetainedSubscription: §47.1 — a proof that fails
// after subscribing must tear the subscription down; the event channel is
// never discarded and left advancing the sequence.
func TestFailedProofCancelsRetainedSubscription(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	seedActive(t, h, "203.0.113.10/32", 5)
	h.obs.snapErr = errors.New("snapshot unavailable")
	sub := &ctxClosingFake{observationFake: observationFake{
		selectedRoutesFake: h.fake,
		source:             h.obs,
	}}
	h.rec.routes = sub

	if _, err := h.rec.initialAuthorityProof(context.Background()); err == nil {
		t.Fatal("a failing snapshot must fail the initial proof")
	}
	select {
	case _, ok := <-sub.out:
		if ok {
			t.Fatal("the failed proof must close its subscription, not discard it")
		}
	case <-time.After(time.Second):
		t.Fatal("the failed proof left its subscription alive")
	}
}

// TestOneObserverSessionPerStartup: §47.1 — the proof subscribes once and
// the retained session is the one the loop consumes; no discarded channels.
func TestOneObserverSessionPerStartup(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	seedActive(t, h, "203.0.113.10/32", 5)
	api := &subscribeCountingFake{sessionCountingFake: sessionCountingFake{
		observationFake: observationFake{
			selectedRoutesFake: h.fake,
			source:             h.obs,
		},
	}}
	h.rec.routes = api

	session, err := h.rec.initialAuthorityProof(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if api.registers != 1 {
		t.Fatalf("the proof must subscribe exactly once: %d", api.registers)
	}
	if session == nil || session.Events == nil {
		t.Fatal("the retained session must carry the event channel")
	}
	if h.sr.authorityReady.Load() != true {
		t.Fatal("a successful proof must open the gate")
	}
}

// TestObserverLossClosesAuthority: §47.2 — loss closes the gate immediately;
// a failed replacement keeps it closed; a successful re-proof reopens.
func TestObserverLossClosesAuthority(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	seedActive(t, h, "203.0.113.10/32", 5)

	// Successful startup proof opens the gate.
	session, err := h.rec.initialAuthorityProof(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !h.sr.authorityReady.Load() {
		t.Fatal("the gate must be open after a successful proof")
	}

	// Observer loss: the gate closes BEFORE the replacement proof.
	h.rec.closeAuthorityGate("route observer lost / reinitializing")
	if h.sr.authorityReady.Load() {
		t.Fatal("observer loss must close the gate immediately")
	}
	_ = session

	// A failed re-proof keeps the gate closed.
	h.rec.routes = nil
	if _, err := h.rec.initialAuthorityProof(context.Background()); err == nil {
		t.Fatal("the replacement proof must fail without a writer")
	}
	if h.sr.authorityReady.Load() {
		t.Fatal("a failed replacement must keep the gate closed")
	}

	// A successful re-proof reopens.
	h.rec.routes = newSelectedRoutesFake()
	if _, err := h.rec.initialAuthorityProof(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !h.sr.authorityReady.Load() {
		t.Fatal("a successful re-proof must reopen the gate")
	}
}

func startupRestoreRuntime(entry routing.SelectedRoute) core.RoleRuntime {
	runtime := readyRuntime(entry.Zone, true, false)
	runtime.State = core.RoleReady
	runtime.ValidatedEpoch = 1
	runtime.ToadGeneration = entry.ToadGeneration
	runtime.Toad = toadctl.Snapshot{
		Generation:    entry.ToadGeneration,
		State:         "ready",
		InterfaceName: entry.Interface,
		IfIndex:       entry.Desired.IfIndex,
		RouteReady:    true,
	}
	runtime.Publication = leshy.PublicationState{
		Published:  true,
		Zone:       entry.Zone,
		Interface:  entry.Interface,
		Generation: 2,
		Families:   runtime.Validation.Families,
	}
	return runtime
}

func prepareStartupRestoreForTest(t *testing.T, h *reconcilerHarness, checkpointRouteGeneration uint64) {
	t.Helper()
	fence, ok := h.sr.activationFenceFor("primary")
	if !ok {
		t.Fatal("the test role must have a committed activation fence")
	}
	h.sr.mu.Lock()
	state := h.sr.roleState("primary")
	state.routeGeneration = checkpointRouteGeneration + 1
	state.frozen = true
	state.restorePending = true
	state.startupFence = fence
	state.startupRouteGeneration = state.routeGeneration
	state.startupFenceSet = true
	h.sr.mu.Unlock()
}

func TestFullInvalidationReverifiesRestoredRoutesBeforeOpeningStartupGate(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)
	runtime := startupRestoreRuntime(entry)
	h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		return runtime, role == "primary"
	}
	prepareStartupRestoreForTest(t, h, entry.RouteGeneration)
	h.sr.SetRouteAuthorityReady()

	intent := LeshyRouteIntent{Zone: entry.Zone, Prefix: entry.Prefix.String(), Source: LeshyRouteDNS}
	if _, err := h.sr.Ensure(context.Background(), intent); err == nil {
		t.Fatal("Ensure must remain denied before a fresh startup snapshot")
	}
	mutationsBefore := h.fake.reconcileCount()
	sequence := h.obs.advance()
	if err := h.rec.processBatch(context.Background(), routing.SelectedRouteInvalidation{
		Kind: routing.SelectedInvalidateFull, Sequence: sequence,
	}); err != nil {
		t.Fatalf("Full invalidation startup audit: %v", err)
	}

	h.sr.mu.Lock()
	state := h.sr.roles["primary"]
	opened := !state.frozen && !state.restorePending
	token, hasToken := state.verification[entry.Prefix]
	h.sr.mu.Unlock()
	if !opened {
		t.Fatal("an exact fresh snapshot must complete startup restore")
	}
	if !hasToken || token.RouteGeneration != entry.RouteGeneration+1 || token.Identity != entry.Desired {
		t.Fatalf("startup proof missing or stale: present=%t routeGeneration=%d", hasToken, token.RouteGeneration)
	}
	if got := h.fake.reconcileCount(); got != mutationsBefore {
		t.Fatalf("startup audit mutated the kernel: reconcile calls %d -> %d", mutationsBefore, got)
	}
	result, err := h.sr.Ensure(context.Background(), intent)
	if err != nil || result.State != "already-applied" {
		t.Fatalf("Ensure after exact startup proof = %#v, %v", result, err)
	}
	if got := h.fake.reconcileCount(); got != mutationsBefore {
		t.Fatalf("the verified Ensure fast path mutated the kernel: %d -> %d", mutationsBefore, got)
	}
}

func TestPrefixInvalidationCompletesStartupRestoreAfterRecoveryEvent(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)
	runtime := startupRestoreRuntime(entry)
	h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		return runtime, role == "primary"
	}
	prepareStartupRestoreForTest(t, h, entry.RouteGeneration)
	h.sr.SetRouteAuthorityReady()

	intent := LeshyRouteIntent{Zone: entry.Zone, Prefix: entry.Prefix.String(), Source: LeshyRouteDNS}
	if _, err := h.sr.Ensure(context.Background(), intent); err == nil {
		t.Fatal("Ensure must remain denied until the recovery event triggers a fresh startup snapshot")
	}
	mutationsBefore := h.fake.reconcileCount()
	sequence := h.obs.advance()
	if err := h.rec.processBatch(context.Background(), routing.SelectedRouteInvalidation{
		Kind: routing.SelectedInvalidatePrefix, Prefix: entry.Prefix, Sequence: sequence,
	}); err != nil {
		t.Fatalf("prefix invalidation startup audit: %v", err)
	}

	h.sr.mu.Lock()
	state := h.sr.roles["primary"]
	opened := !state.frozen && !state.restorePending
	token, hasToken := state.verification[entry.Prefix]
	h.sr.mu.Unlock()
	if !opened {
		t.Fatal("a prefix event after recovery must complete the read-only startup proof")
	}
	if !hasToken || token.RouteGeneration != entry.RouteGeneration+1 || token.Identity != entry.Desired {
		t.Fatalf("startup proof missing or stale: present=%t routeGeneration=%d", hasToken, token.RouteGeneration)
	}
	if got := h.fake.reconcileCount(); got != mutationsBefore {
		t.Fatalf("startup audit mutated the kernel: reconcile calls %d -> %d", mutationsBefore, got)
	}
	result, err := h.sr.Ensure(context.Background(), intent)
	if err != nil || result.State != "already-applied" {
		t.Fatalf("Ensure after the recovery-event proof = %#v, %v", result, err)
	}
}

func TestManagedRestoreRunsFreshStartupProof(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)
	runtime := startupRestoreRuntime(entry)
	h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		return runtime, role == "primary"
	}
	prepareStartupRestoreForTest(t, h, entry.RouteGeneration)
	h.sr.ClearAllVerification()
	h.sr.SetRouteAuthorityReady()

	intent := LeshyRouteIntent{Zone: entry.Zone, Prefix: entry.Prefix.String(), Source: LeshyRouteDNS}
	if _, err := h.sr.Ensure(context.Background(), intent); err == nil {
		t.Fatal("Ensure must remain denied until managed restoration completes its fresh proof")
	}

	snapshotsBefore := h.obs.snapshotCount()
	mutationsBefore := h.fake.reconcileCount()
	driver := &recoveryDriver{manager: h.manager}
	if err := driver.observeRegisteredRestoration(context.Background(), "primary"); err != nil {
		t.Fatalf("observe managed restoration: %v", err)
	}

	h.sr.mu.Lock()
	state := h.sr.roles["primary"]
	opened := !state.frozen && !state.restorePending
	token, hasToken := state.verification[entry.Prefix]
	h.sr.mu.Unlock()
	if !opened {
		t.Fatal("successful managed restoration must trigger the full startup proof")
	}
	if !hasToken || token.RouteGeneration != entry.RouteGeneration+1 || token.Identity != entry.Desired {
		t.Fatalf("startup proof missing or stale: present=%t routeGeneration=%d", hasToken, token.RouteGeneration)
	}
	if got := h.obs.snapshotCount(); got <= snapshotsBefore {
		t.Fatalf("managed restoration did not take a fresh route snapshot: %d -> %d", snapshotsBefore, got)
	}
	if got := h.fake.reconcileCount(); got != mutationsBefore {
		t.Fatalf("startup proof mutated the kernel: reconcile calls %d -> %d", mutationsBefore, got)
	}
	result, err := h.sr.Ensure(context.Background(), intent)
	if err != nil || result.State != "already-applied" {
		t.Fatalf("Ensure after managed restoration proof = %#v, %v", result, err)
	}
}

func TestRestoreRebindsCheckpointToadGenerationBeforeStartupProof(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)
	h.fake.mu.Lock()
	h.fake.rows[keyFor(entry.Prefix)] = []routing.SelectedKernelRow{{
		Kind:  routing.SelectedKernelRoute,
		Route: entry.Desired,
	}}
	h.fake.mu.Unlock()
	newToadGeneration := entry.ToadGeneration + 1
	runtime := startupRestoreRuntime(entry)
	runtime.ToadGeneration = newToadGeneration
	runtime.Toad.Generation = newToadGeneration
	h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		return runtime, role == "primary"
	}
	prepareStartupRestoreForTest(t, h, entry.RouteGeneration)
	h.sr.ClearAllVerification()
	h.sr.SetRouteAuthorityReady()

	intent := LeshyRouteIntent{Zone: entry.Zone, Prefix: entry.Prefix.String(), Source: LeshyRouteDNS}
	if _, err := h.sr.Ensure(context.Background(), intent); err == nil {
		t.Fatal("Ensure must remain denied until the restored checkpoint is rebound and audited")
	}

	mutationsBefore := h.fake.kernelMutationCount()
	if err := h.sr.Restore(context.Background(), "primary", true, true); err != nil {
		t.Fatalf("restore routes under the current Toad generation: %v", err)
	}
	entries := h.sr.RegistrySnapshot("primary")
	if len(entries) != 1 || entries[0].State != routing.SelectedActive || entries[0].Park != nil ||
		entries[0].ToadGeneration != newToadGeneration || entries[0].RouteGeneration != entry.RouteGeneration+1 ||
		entries[0].Owned == nil || *entries[0].Owned != entries[0].Desired {
		t.Fatalf("checkpoint was not rebound to the current Toad generation: %#v", entries)
	}
	if got := h.fake.kernelMutationCount(); got != mutationsBefore {
		t.Fatalf("exact restored route was mutated during generation rebind: %d -> %d", mutationsBefore, got)
	}
	if _, err := h.sr.Ensure(context.Background(), intent); err == nil {
		t.Fatal("rebinding alone must not open the startup gate before a fresh audit")
	}
	if err := h.rec.auditAfterStartupRestore(context.Background(), "primary"); err != nil {
		t.Fatalf("prove rebound route after recovery: %v", err)
	}
	result, err := h.sr.Ensure(context.Background(), intent)
	if err != nil || result.State != "already-applied" {
		t.Fatalf("Ensure after the current-generation proof = %#v, %v", result, err)
	}
}

func TestStartupRestoreAuditScopesRoleButRejectsSamePrefixForeignPark(t *testing.T) {
	t.Run("another role's confirmed park does not block this restore", func(t *testing.T) {
		h := newReconcilerHarness(t, "primary")
		primary := seedActive(t, h, "203.0.113.10/32", 5)
		runtime := startupRestoreRuntime(primary)
		h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
			return runtime, role == "primary"
		}
		prepareStartupRestoreForTest(t, h, primary.RouteGeneration)

		activateManagedRoleForTest(h.manager, "secondary")
		secondaryPrefix := netip.MustParsePrefix("203.0.113.20/32")
		secondaryIdentity, err := h.fake.NormalizeSelectedRoute(context.Background(), routing.SelectedRouteDesired{
			Role: "secondary", Prefix: secondaryPrefix, IfIndex: 6,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.sr.registry.Reserve("secondary", "secondary", secondaryPrefix, routing.SelectedDNS, 1, 1, "kk1", secondaryIdentity); err != nil {
			t.Fatal(err)
		}
		if err := h.sr.registry.MarkApplying("secondary", secondaryPrefix); err != nil {
			t.Fatal(err)
		}
		if err := h.sr.registry.MarkActive("secondary", secondaryPrefix, secondaryIdentity); err != nil {
			t.Fatal(err)
		}
		park := routing.SelectedParkIdentity{
			Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
			Protocol: 4, Metric: routing.ManagedParkMetric,
		}
		if err := h.sr.registry.ReservePark("secondary", secondaryPrefix, park, false); err != nil {
			t.Fatal(err)
		}
		if err := h.sr.registry.MarkParkApplying("secondary", secondaryPrefix); err != nil {
			t.Fatal(err)
		}
		if err := h.sr.registry.MarkParkActive("secondary", secondaryPrefix, park); err != nil {
			t.Fatal(err)
		}
		secondaryFence, ok := h.sr.activationFenceFor("secondary")
		if !ok {
			t.Fatal("secondary must have a committed activation fence")
		}
		h.sr.mu.Lock()
		secondaryState := h.sr.roleState("secondary")
		secondaryState.routeGeneration = 2
		secondaryState.frozen = true
		secondaryState.restorePending = true
		secondaryState.startupFence = secondaryFence
		secondaryState.startupRouteGeneration = 2
		secondaryState.startupFenceSet = true
		h.sr.mu.Unlock()
		h.obs.setRows(secondaryPrefix, []routing.SelectedKernelRow{
			{Kind: routing.SelectedKernelRoute, Route: secondaryIdentity},
			{Kind: routing.SelectedKernelPark, Park: park},
		})

		if err := h.rec.auditAfterStartupRestore(context.Background(), "primary"); err != nil {
			t.Fatalf("unrelated secondary park blocked primary restore: %v", err)
		}
		if h.rec.startupRestorePending("primary") {
			t.Fatal("primary startup gate stayed closed after its exact route proof")
		}
		if !h.rec.startupRestorePending("secondary") {
			t.Fatal("primary's audit completed the unrelated secondary restore")
		}
		secondary, ok := h.sr.registryEntry("secondary", secondaryPrefix)
		if !ok || secondary.Park == nil || h.fake.kernelMutationCount() != 0 {
			t.Fatalf("primary's proof mutated the secondary park: entry=%#v mutations=%d", secondary, h.fake.kernelMutationCount())
		}
	})

	t.Run("global audit still checks other roles", func(t *testing.T) {
		h := newReconcilerHarness(t, "primary")
		seedActive(t, h, "203.0.113.10/32", 5)
		activateManagedRoleForTest(h.manager, "secondary")
		secondaryPrefix := netip.MustParsePrefix("203.0.113.20/32")
		secondaryIdentity, err := h.fake.NormalizeSelectedRoute(context.Background(), routing.SelectedRouteDesired{
			Role: "secondary", Prefix: secondaryPrefix, IfIndex: 6,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.sr.registry.Reserve("secondary", "secondary", secondaryPrefix, routing.SelectedDNS, 1, 1, "kk1", secondaryIdentity); err != nil {
			t.Fatal(err)
		}
		if err := h.sr.registry.MarkApplying("secondary", secondaryPrefix); err != nil {
			t.Fatal(err)
		}
		if err := h.sr.registry.MarkActive("secondary", secondaryPrefix, secondaryIdentity); err != nil {
			t.Fatal(err)
		}
		park := routing.SelectedParkIdentity{
			Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
			Protocol: 4, Metric: routing.ManagedParkMetric,
		}
		h.obs.setRows(secondaryPrefix, []routing.SelectedKernelRow{
			{Kind: routing.SelectedKernelRoute, Route: secondaryIdentity},
			{Kind: routing.SelectedKernelPark, Park: park},
		})

		if err := h.rec.auditSnapshot(context.Background()); err == nil {
			t.Fatal("global audit ignored an unauthorized secondary same-prefix park")
		}
	})

	t.Run("same-prefix foreign park keeps the gate closed", func(t *testing.T) {
		h := newReconcilerHarness(t, "primary")
		primary := seedActive(t, h, "203.0.113.10/32", 5)
		runtime := startupRestoreRuntime(primary)
		h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
			return runtime, role == "primary"
		}
		prepareStartupRestoreForTest(t, h, primary.RouteGeneration)
		park := routing.SelectedParkIdentity{
			Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
			Protocol: 4, Metric: routing.ManagedParkMetric,
		}
		h.obs.setRows(primary.Prefix, []routing.SelectedKernelRow{
			{Kind: routing.SelectedKernelRoute, Route: primary.Desired},
			{Kind: routing.SelectedKernelPark, Park: park},
		})

		if err := h.rec.auditAfterStartupRestore(context.Background(), "primary"); err == nil {
			t.Fatal("same-prefix foreign park was accepted by startup proof")
		}
		if !h.rec.startupRestorePending("primary") {
			t.Fatal("same-prefix foreign park opened the primary startup gate")
		}
		if calls := h.fake.kernelMutationCount(); calls != 0 {
			t.Fatalf("same-prefix foreign park was mutated during proof: %d kernel mutations", calls)
		}
	})
}

func TestStartupRestoreRejectsChangedActivationOrPublication(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*reconcilerHarness, *core.RoleRuntime)
	}{
		{
			name: "activation fence changed",
			mutate: func(h *reconcilerHarness, _ *core.RoleRuntime) {
				h.manager.mu.Lock()
				h.manager.managedActivationID = "abcdef0123456789abcdef0123456789"
				h.manager.mu.Unlock()
			},
		},
		{
			name: "published zone changed",
			mutate: func(_ *reconcilerHarness, runtime *core.RoleRuntime) {
				runtime.Publication.Zone = "other-zone"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReconcilerHarness(t, "primary")
			entry := seedActive(t, h, "203.0.113.10/32", 5)
			runtime := startupRestoreRuntime(entry)
			prepareStartupRestoreForTest(t, h, entry.RouteGeneration)
			tc.mutate(h, &runtime)
			h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
				return runtime, role == "primary"
			}
			sequence := h.obs.advance()
			if err := h.rec.processBatch(context.Background(), routing.SelectedRouteInvalidation{
				Kind: routing.SelectedInvalidateFull, Sequence: sequence,
			}); err != nil {
				t.Fatalf("Full invalidation startup audit: %v", err)
			}
			h.sr.mu.Lock()
			state := h.sr.roles["primary"]
			frozen, pending := state.frozen, state.restorePending
			tokens := len(state.verification)
			h.sr.mu.Unlock()
			if !frozen || !pending || tokens != 0 {
				t.Fatalf("changed proof opened startup gate or minted tokens: frozen=%t pending=%t tokens=%d", frozen, pending, tokens)
			}
			if calls := h.fake.reconcileCount(); calls != 0 {
				t.Fatalf("failed startup proof mutated the kernel: %d reconciles", calls)
			}
		})
	}
}

type startupRestoreRecoveryStopper struct {
	*managedSequenceDriver
	entered     chan struct{}
	enteredOnce sync.Once
	release     chan struct{}
}

func (d *startupRestoreRecoveryStopper) stopRecoveryAtFirstStep() error {
	d.enteredOnce.Do(func() { close(d.entered) })
	<-d.release
	return errors.New("stop test recovery before route mutation")
}

func (d *startupRestoreRecoveryStopper) FreezeSelected(context.Context, string) error {
	return d.stopRecoveryAtFirstStep()
}

func (d *startupRestoreRecoveryStopper) Validate(context.Context, string) error {
	return d.stopRecoveryAtFirstStep()
}

func (d *startupRestoreRecoveryStopper) ObserveRoutes(context.Context, string) error {
	return d.stopRecoveryAtFirstStep()
}

func installStartupRestoreRecoveryStopper(t *testing.T, h *reconcilerHarness) *startupRestoreRecoveryStopper {
	t.Helper()
	driver := &startupRestoreRecoveryStopper{
		managedSequenceDriver: &managedSequenceDriver{manager: h.manager},
		entered:               make(chan struct{}),
		release:               make(chan struct{}),
	}
	h.manager.SetRecoveryDriver(driver)
	h.manager.mu.Lock()
	current := h.manager.roles["primary"]
	current.enabled = true
	current.process = &fakeProcess{done: make(chan error, 1)}
	h.manager.roles["primary"] = current
	h.manager.mu.Unlock()
	if err := h.manager.product.SetRoleDesired(context.Background(), "primary", true); err != nil {
		t.Fatalf("set product role desired for recovery: %v", err)
	}
	h.manager.applyUnderlayChange(netstate.Change{
		Snapshot: netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}},
		Reason:   netstate.ChangeInitial,
	})
	t.Cleanup(func() { h.manager.SetRecoveryDriver(nil) })
	return driver
}

func releaseStartupRestoreRecoveryOnCleanup(t *testing.T, driver *startupRestoreRecoveryStopper) func() {
	t.Helper()
	var once sync.Once
	release := func() { once.Do(func() { close(driver.release) }) }
	t.Cleanup(release)
	return release
}

func waitStartupRestoreRecoveryFinished(t *testing.T, h *reconcilerHarness) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		h.manager.mu.Lock()
		inFlight := h.manager.roles["primary"].recoveryInFlight
		h.manager.mu.Unlock()
		if !inFlight {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the stopped startup recovery did not finish")
}

func TestStartupRestoreRequestsRecoveryWithoutMutatingOnIncompleteSnapshot(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	first := seedActive(t, h, "203.0.113.10/32", 5)
	second := seedActive(t, h, "203.0.113.11/32", 5)
	runtime := startupRestoreRuntime(first)
	h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		return runtime, role == "primary"
	}
	prepareStartupRestoreForTest(t, h, first.RouteGeneration)
	h.obs.setRows(second.Prefix, nil)
	driver := installStartupRestoreRecoveryStopper(t, h)
	releaseRecovery := releaseStartupRestoreRecoveryOnCleanup(t, driver)
	mutationsBefore := h.fake.reconcileCount()
	sequence := h.obs.advance()
	if err := h.rec.processBatch(context.Background(), routing.SelectedRouteInvalidation{
		Kind: routing.SelectedInvalidateFull, Sequence: sequence,
	}); err != nil {
		t.Fatalf("Full invalidation startup audit: %v", err)
	}
	select {
	case <-driver.entered:
	case <-time.After(time.Second):
		t.Fatal("an incomplete startup snapshot must request managed recovery")
	}

	h.sr.mu.Lock()
	state := h.sr.roles["primary"]
	frozen, pending := state.frozen, state.restorePending
	_, firstVerified := state.verification[first.Prefix]
	_, secondVerified := state.verification[second.Prefix]
	h.sr.mu.Unlock()
	if !frozen || !pending || !firstVerified || secondVerified {
		t.Fatalf("partial startup proof state: frozen=%t pending=%t first=%t second=%t", frozen, pending, firstVerified, secondVerified)
	}
	if got := h.fake.reconcileCount(); got != mutationsBefore {
		t.Fatalf("incomplete startup audit mutated the kernel: %d -> %d", mutationsBefore, got)
	}
	releaseRecovery()
	waitStartupRestoreRecoveryFinished(t, h)
}

func TestStartupRestoreRequestsRecoveryWhenSnapshotIsUnstable(t *testing.T) {
	h := newReconcilerHarness(t, "primary")
	entry := seedActive(t, h, "203.0.113.10/32", 5)
	runtime := startupRestoreRuntime(entry)
	h.sr.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		return runtime, role == "primary"
	}
	prepareStartupRestoreForTest(t, h, entry.RouteGeneration)
	h.obs.snapErr = errors.New("snapshot unavailable")
	driver := installStartupRestoreRecoveryStopper(t, h)
	releaseRecovery := releaseStartupRestoreRecoveryOnCleanup(t, driver)
	mutationsBefore := h.fake.reconcileCount()
	sequence := h.obs.advance()
	if err := h.rec.processBatch(context.Background(), routing.SelectedRouteInvalidation{
		Kind: routing.SelectedInvalidateFull, Sequence: sequence,
	}); err == nil {
		t.Fatal("an unavailable route snapshot must fail the audit")
	}
	select {
	case <-driver.entered:
	case <-time.After(time.Second):
		t.Fatal("an unstable startup snapshot must request managed recovery")
	}
	h.sr.mu.Lock()
	state := h.sr.roles["primary"]
	frozen, pending, tokens := state.frozen, state.restorePending, len(state.verification)
	h.sr.mu.Unlock()
	if !frozen || !pending || tokens != 0 {
		t.Fatalf("unstable startup snapshot changed the gate: frozen=%t pending=%t tokens=%d", frozen, pending, tokens)
	}
	if got := h.fake.reconcileCount(); got != mutationsBefore {
		t.Fatalf("unstable startup audit mutated the kernel: %d -> %d", mutationsBefore, got)
	}
	releaseRecovery()
	waitStartupRestoreRecoveryFinished(t, h)
}
