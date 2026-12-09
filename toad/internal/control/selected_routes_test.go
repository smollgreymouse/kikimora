package control

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

// selectedRoutesFake is the fake platform writer: it records reconciles and
// simulates a kernel that always lands the desired row (exact read-back).
type selectedRoutesFake struct {
	mu               sync.Mutex
	reconciles       []routing.SelectedRouteDesired
	kernelMutations  int
	removes          []routing.SelectedRoute
	applies          []routing.Transaction
	rows             map[string][]routing.SelectedKernelRow
	applyErr         error
	failReserve      bool
	parkRows         map[string]routing.SelectedParkIdentity
	parkRemoves      int
	handoverFences   map[string]routing.HandoverParkAuthorization
	handoverHolds    map[string]routing.SelectedRouteHandoverHold
	lastHoldPrevious *routing.SelectedRouteHandoverHold
}

func newSelectedRoutesFake() *selectedRoutesFake {
	return &selectedRoutesFake{rows: make(map[string][]routing.SelectedKernelRow), parkRows: make(map[string]routing.SelectedParkIdentity), handoverFences: make(map[string]routing.HandoverParkAuthorization), handoverHolds: make(map[string]routing.SelectedRouteHandoverHold)}
}

func (f *selectedRoutesFake) ArmSelectedRouteHandoverFence(_ context.Context, auth routing.HandoverParkAuthorization) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := auth.OperationID + "/" + auth.Prefix.String()
	f.handoverFences[key] = auth
	return nil
}

func (f *selectedRoutesFake) ReleaseSelectedRouteHandoverFence(_ context.Context, operationID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, auth := range f.handoverFences {
		if auth.OperationID == operationID {
			delete(f.handoverFences, key)
		}
	}
	return nil
}

func (f *selectedRoutesFake) SetSelectedRouteHandoverHold(_ context.Context, previous *routing.SelectedRouteHandoverHold, next routing.SelectedRouteHandoverHold) error {
	if err := next.Validate(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if previous != nil {
		copy := *previous
		copy.Entries = append([]routing.SelectedRouteHandoverHoldEntry(nil), previous.Entries...)
		f.lastHoldPrevious = &copy
		for i := range previous.Entries {
			oldKey := previous.OperationID + "/" + previous.Entries[i].Prefix.String()
			if hold, ok := f.handoverHolds[oldKey]; ok && !sameControlTestHandoverHold(hold, *previous) {
				return fmt.Errorf("previous hold changed")
			}
			delete(f.handoverHolds, oldKey)
		}
	} else {
		f.lastHoldPrevious = nil
	}
	for _, entry := range next.Entries {
		f.handoverHolds[next.OperationID+"/"+entry.Prefix.String()] = next
		for key, auth := range f.handoverFences {
			if auth.OperationID == next.OperationID && auth.Prefix == entry.Prefix {
				delete(f.handoverFences, key)
			}
		}
	}
	return nil
}

func (f *selectedRoutesFake) ReleaseSelectedRouteHandoverHold(_ context.Context, hold routing.SelectedRouteHandoverHold) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, entry := range hold.Entries {
		key := hold.OperationID + "/" + entry.Prefix.String()
		current, ok := f.handoverHolds[key]
		if !ok || !sameControlTestHandoverHold(current, hold) {
			return fmt.Errorf("hold identity changed")
		}
	}
	for _, entry := range hold.Entries {
		delete(f.handoverHolds, hold.OperationID+"/"+entry.Prefix.String())
	}
	return nil
}

func sameControlTestHandoverHold(left, right routing.SelectedRouteHandoverHold) bool {
	if left.OperationID != right.OperationID || left.OriginOperationID != right.OriginOperationID ||
		left.StopRequestID != right.StopRequestID || left.Revision != right.Revision ||
		left.ActivationID != right.ActivationID || left.ModeGeneration != right.ModeGeneration ||
		left.Zone != right.Zone || left.SourceZone != right.SourceZone || left.SourceRole != right.SourceRole ||
		left.TargetKind != right.TargetKind || left.TargetRole != right.TargetRole || len(left.Entries) != len(right.Entries) {
		return false
	}
	for i := range left.Entries {
		if left.Entries[i] != right.Entries[i] {
			return false
		}
	}
	return true
}

func (f *selectedRoutesFake) WithdrawHandoverSourceRoute(_ context.Context, record routing.SelectedRoute, auth routing.HandoverParkAuthorization) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if auth.WriteAction != routing.HandoverWriteSourceWithdraw || auth.OperationID == "" {
		return fmt.Errorf("source withdrawal lacks the exact handover permit")
	}
	f.removes = append(f.removes, record)
	key := keyFor(record.Prefix)
	kept := f.rows[key][:0]
	for _, row := range f.rows[key] {
		if row.Kind == routing.SelectedKernelRoute && row.Route == auth.SourceIdentity {
			continue
		}
		kept = append(kept, row)
	}
	f.rows[key] = kept
	return nil
}

func (f *selectedRoutesFake) RestoreHandoverSourceRoute(_ context.Context, desired routing.SelectedRouteDesired, record *routing.SelectedRoute, auth routing.HandoverParkAuthorization) (routing.SelectedReconcileResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	restoreIdentity := auth.CommittedOwnerRestoreIdentity()
	if record == nil || auth.WriteAction != routing.HandoverWriteSourceRestore ||
		(!auth.RollbackPending && auth.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner) ||
		record.Desired != restoreIdentity || desired.IfIndex != restoreIdentity.IfIndex ||
		(auth.RestoreToadGeneration != 0 && record.ToadGeneration != auth.RestoreToadGeneration) {
		return routing.SelectedReconcileResult{}, fmt.Errorf("source restore lacks the exact rollback permit")
	}
	key := keyFor(desired.Prefix)
	for _, row := range f.rows[key] {
		if row.Kind == routing.SelectedKernelRoute && row.Route == restoreIdentity {
			return routing.SelectedReconcileResult{Verified: restoreIdentity}, nil
		}
	}
	f.rows[key] = append(f.rows[key], routing.SelectedKernelRow{Kind: routing.SelectedKernelRoute, Route: restoreIdentity})
	return routing.SelectedReconcileResult{Mutated: true, Verified: restoreIdentity}, nil
}

func (f *selectedRoutesFake) RemoveHandoverTargetRoute(_ context.Context, record routing.SelectedRoute, auth routing.HandoverParkAuthorization) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if auth.WriteAction != routing.HandoverWriteTargetRemove || !auth.RollbackPending {
		return fmt.Errorf("target removal lacks the exact rollback permit")
	}
	key := keyFor(record.Prefix)
	kept := f.rows[key][:0]
	for _, row := range f.rows[key] {
		if row.Kind == routing.SelectedKernelRoute && row.Route == auth.TargetIdentity {
			continue
		}
		kept = append(kept, row)
	}
	f.rows[key] = kept
	return nil
}

func keyFor(prefix netip.Prefix) string { return prefix.String() }

func (f *selectedRoutesFake) ReconcileSelectedRoute(_ context.Context, desired routing.SelectedRouteDesired, record *routing.SelectedRoute) (routing.SelectedReconcileResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.applyErr != nil {
		return routing.SelectedReconcileResult{}, f.applyErr
	}
	f.reconciles = append(f.reconciles, desired)
	// Simulate the exact kernel landing unless a pre-seeded row is foreign
	// under the shared planner's exact rules.
	key := keyFor(desired.Prefix)
	if _, err := routing.PlanSelectedRoute(f.rows[key], record); err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	identity, _ := f.NormalizeSelectedRoute(context.Background(), desired)
	mutated := true
	for _, row := range f.rows[key] {
		if row.Kind == routing.SelectedKernelRoute && row.Route == identity {
			mutated = false
		}
	}
	f.rows[key] = []routing.SelectedKernelRow{{
		Kind:  routing.SelectedKernelRoute,
		Route: identity,
	}}
	if mutated {
		f.kernelMutations++
	}
	return routing.SelectedReconcileResult{Mutated: mutated, Verified: identity}, nil
}

func (f *selectedRoutesFake) kernelMutationCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kernelMutations
}

func (f *selectedRoutesFake) PreflightTransferredSelectedRoute(
	ctx context.Context,
	prefix netip.Prefix,
	desired routing.SelectedRouteIdentity,
	record *routing.SelectedRoute,
	auth routing.HandoverParkAuthorization,
) error {
	snapshot, err := f.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return err
	}
	if desired != auth.TargetIdentity || prefix != auth.Prefix {
		return fmt.Errorf("transferred preflight identity does not match authorization")
	}
	_, err = routing.PlanTransferredSelectedRoute(snapshot[prefix], record, auth)
	return err
}

func (f *selectedRoutesFake) ReconcileTransferredSelectedRoute(
	_ context.Context,
	desired routing.SelectedRouteDesired,
	record *routing.SelectedRoute,
	auth routing.HandoverParkAuthorization,
) (routing.SelectedReconcileResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if record == nil || desired.Prefix != auth.Prefix || desired.Role != auth.TargetRole || desired.Prefix != record.Prefix {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred reconcile identity does not match authorization")
	}
	rows := f.rows[keyFor(desired.Prefix)]
	action, err := routing.PlanTransferredSelectedRoute(rows, record, auth)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	mutated := false
	if action == routing.SelectedActionAdd {
		f.rows[keyFor(desired.Prefix)] = append(rows, routing.SelectedKernelRow{
			Kind: routing.SelectedKernelRoute, Route: record.Desired,
		})
		mutated = true
	}
	f.reconciles = append(f.reconciles, desired)
	verified, err := routing.PlanTransferredSelectedRoute(f.rows[keyFor(desired.Prefix)], record, auth)
	if err != nil {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred route read-back failed: %w", err)
	}
	if verified != routing.SelectedActionNone {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred target route was not installed")
	}
	return routing.SelectedReconcileResult{Mutated: mutated, Verified: record.Desired}, nil
}

// NormalizeSelectedRoute mirrors the Linux normalization: the identity the
// kernel will read back for the desired route.
func (f *selectedRoutesFake) NormalizeSelectedRoute(_ context.Context, desired routing.SelectedRouteDesired) (routing.SelectedRouteIdentity, error) {
	identity := routing.SelectedRouteIdentity{
		Table:    routing.ManagedSelectedRouteTable,
		IfIndex:  desired.IfIndex,
		Protocol: 4,
		Scope:    routing.ScopeLink,
	}
	if !desired.Prefix.Addr().Is4() {
		identity.Metric = 1024
	}
	if desired.Gateway.IsValid() {
		identity.NextHop = desired.Gateway.String()
		identity.Scope = routing.ScopeUniverse
	}
	return identity, nil
}

func (f *selectedRoutesFake) RemoveSelectedRoute(_ context.Context, owned routing.SelectedRoute) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, owned)
	candidates := make(map[routing.SelectedRouteIdentity]bool)
	if owned.Owned != nil {
		candidates[*owned.Owned] = true
	}
	switch owned.State {
	case routing.SelectedApplying:
		candidates[owned.Desired] = true
	case routing.SelectedRetiring:
		if owned.RetireDesired {
			candidates[owned.Desired] = true
		}
	}
	key := keyFor(owned.Prefix)
	rows := f.rows[key]
	kept := rows[:0]
	for _, row := range rows {
		if row.Kind == routing.SelectedKernelRoute && candidates[row.Route] {
			continue
		}
		kept = append(kept, row)
	}
	if len(kept) == 0 {
		delete(f.rows, key)
	} else {
		f.rows[key] = kept
	}
	return nil
}

func (f *selectedRoutesFake) reconcileCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reconciles)
}

// Apply records park/delete transactions (the routing.Executor surface the
// provisional managed park path uses).
func (f *selectedRoutesFake) Apply(_ context.Context, transaction routing.Transaction) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies = append(f.applies, transaction)
	return nil
}

func (f *selectedRoutesFake) applyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applies)
}

// PreflightSelectedRoute applies the shared planner rules to the fake
// rows: any unauthorized same-prefix row is a conflict.
func (f *selectedRoutesFake) PreflightSelectedRoute(_ context.Context, prefix netip.Prefix, _ routing.SelectedRouteIdentity, record *routing.SelectedRoute) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := routing.PlanSelectedRoute(f.rows[keyFor(prefix)], record)
	return err
}

// The managed-park surface: the fake simulates a kernel that always lands
// the exact desired park row.
func (f *selectedRoutesFake) NormalizeManagedPark(_ context.Context, prefix netip.Prefix) (routing.SelectedParkIdentity, error) {
	identity := routing.SelectedParkIdentity{
		Kind:     routing.SelectedParkUnreachable,
		Table:    routing.ManagedSelectedRouteTable,
		Protocol: 4,
		Metric:   routing.ManagedParkMetric,
	}
	return identity, identity.Validate(prefix)
}

func (f *selectedRoutesFake) PreflightManagedPark(_ context.Context, prefix netip.Prefix, _ routing.SelectedParkIdentity, record *routing.SelectedRoute) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.rows[keyFor(prefix)] {
		if row.Kind != routing.SelectedKernelPark {
			continue
		}
		if !parkRowFakeAuthorized(row.Park, record != nil && record.Park != nil, record) {
			return fmt.Errorf("park preflight %s: unauthorized park row %v", prefix, row.Park)
		}
	}
	return nil
}

func parkRowFakeAuthorized(row routing.SelectedParkIdentity, hasPark bool, record *routing.SelectedRoute) bool {
	if !hasPark || record == nil || record.Park == nil {
		return false
	}
	park := record.Park
	switch park.State {
	case routing.SelectedParkPending:
		return park.Owned != nil && row.Equal(*park.Owned)
	case routing.SelectedParkApplying:
		return row.Equal(park.Desired) || (park.Owned != nil && row.Equal(*park.Owned))
	case routing.SelectedParkActive:
		return park.Owned != nil && row.Equal(*park.Owned)
	case routing.SelectedParkRetiring:
		return (park.Owned != nil && row.Equal(*park.Owned)) ||
			(park.RetireDesired && row.Equal(park.Desired))
	default:
		return false
	}
}

func (f *selectedRoutesFake) ReconcileManagedPark(_ context.Context, _ string, prefix netip.Prefix, record *routing.SelectedRoute) (routing.SelectedParkReconcileResult, error) {
	if record == nil || record.Park == nil || record.Park.State != routing.SelectedParkApplying {
		return routing.SelectedParkReconcileResult{}, fmt.Errorf("park reconcile requires an applying transaction")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.rows[keyFor(prefix)] {
		if row.Kind == routing.SelectedKernelPark && row.Park == record.Park.Desired {
			return routing.SelectedParkReconcileResult{Verified: record.Park.Desired}, nil
		}
	}
	f.rows[keyFor(prefix)] = append(f.rows[keyFor(prefix)], routing.SelectedKernelRow{
		Kind: routing.SelectedKernelPark,
		Park: record.Park.Desired,
	})
	return routing.SelectedParkReconcileResult{Mutated: true, Verified: record.Park.Desired}, nil
}

func (f *selectedRoutesFake) ObserveManagedPark(_ context.Context, prefix netip.Prefix, expected routing.SelectedParkIdentity) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.parkRows[keyFor(prefix)] == expected {
		return true, nil
	}
	for _, row := range f.rows[keyFor(prefix)] {
		if row.Kind == routing.SelectedKernelPark && row.Park.Equal(expected) {
			return true, nil
		}
	}
	return false, nil
}

func (f *selectedRoutesFake) RemoveManagedPark(_ context.Context, _ string, prefix netip.Prefix, park routing.SelectedPark) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.parkRemoves++
	candidates := make(map[routing.SelectedParkIdentity]bool)
	switch park.State {
	case routing.SelectedParkApplying:
		if park.Owned != nil {
			candidates[*park.Owned] = true
		}
		candidates[park.Desired] = true
	case routing.SelectedParkActive:
		if park.Owned != nil {
			candidates[*park.Owned] = true
		}
	case routing.SelectedParkRetiring:
		if park.Owned != nil {
			candidates[*park.Owned] = true
		}
		if park.RetireDesired {
			candidates[park.Desired] = true
		}
	}
	key := keyFor(prefix)
	if existing, ok := f.parkRows[key]; ok && candidates[existing] {
		delete(f.parkRows, key)
	}
	rows := f.rows[key]
	kept := rows[:0]
	for _, row := range rows {
		if row.Kind == routing.SelectedKernelPark && candidates[row.Park] {
			continue
		}
		kept = append(kept, row)
	}
	if len(kept) == 0 {
		delete(f.rows, key)
	} else {
		f.rows[key] = kept
	}
	return nil
}

func (f *selectedRoutesFake) RemoveHandoverSourceParkAfterRestore(_ context.Context, auth routing.HandoverParkAuthorization) error {
	if auth.WriteAction != routing.HandoverWriteSourceParkRemoveAfterRestore ||
		auth.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner ||
		!auth.SourceRouteConfirmed || !auth.ParkRemovalAfterRestorePending {
		return fmt.Errorf("source park removal lacks the exact committed-owner proof")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := keyFor(auth.Prefix)
	restoreIdentity := auth.CommittedOwnerRestoreIdentity()
	rows := f.rows[key]
	sourcePresent, targetPresent, parkPresent := false, false, false
	for _, row := range rows {
		if row.Kind == routing.SelectedKernelRoute {
			sourcePresent = sourcePresent || row.Route == restoreIdentity
			targetPresent = targetPresent || row.Route == auth.TargetIdentity
		}
		if row.Kind == routing.SelectedKernelPark && row.Park == auth.ParkIdentity {
			parkPresent = true
		}
	}
	if !sourcePresent || targetPresent || !parkPresent {
		return fmt.Errorf("source park removal lacks exact source, target, or park rows")
	}
	kept := rows[:0]
	for _, row := range rows {
		if row.Kind == routing.SelectedKernelPark && row.Park == auth.ParkIdentity {
			continue
		}
		kept = append(kept, row)
	}
	f.rows[key] = kept
	return nil
}

func (f *selectedRoutesFake) SnapshotSelectedRoutes(context.Context) (map[netip.Prefix][]routing.SelectedKernelRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[netip.Prefix][]routing.SelectedKernelRow, len(f.rows))
	for key, rows := range f.rows {
		prefix, err := netip.ParsePrefix(key)
		if err != nil {
			continue
		}
		out[prefix] = append(out[prefix], rows...)
	}
	return out, nil
}

func (f *selectedRoutesFake) SubscribeSelectedRouteInvalidations(context.Context) (<-chan routing.SelectedRouteInvalidation, error) {
	ch := make(chan routing.SelectedRouteInvalidation)
	close(ch)
	return ch, nil
}

// The remaining platform.RouteManager methods are unused by this surface.
func (f *selectedRoutesFake) ReconcileEndpointPolicy(context.Context, endpoint.Policy) error {
	return nil
}
func (f *selectedRoutesFake) RemoveEndpointPolicy(context.Context, endpoint.Policy) error { return nil }
func (f *selectedRoutesFake) ApplyParking(context.Context, parking.DesiredState) error    { return nil }
func (f *selectedRoutesFake) Snapshot(context.Context) (routing.KernelState, error) {
	return routing.KernelState{}, nil
}

// readyRuntime is the authoritative product role the manager snapshots.
func readyRuntime(zone string, v4Ready, v6Ready bool) core.RoleRuntime {
	runtime := core.RoleRuntime{Desired: true, ToadGeneration: 1}
	if zone != "" {
		runtime.Publication = leshy.PublicationState{Published: true, Zone: zone}
	}
	runtime.Validation = toadctl.ValidationResult{
		Healthy: true,
		State:   "ready",
		Families: toadctl.RouteFamilies{
			IPv4: toadctl.FamilyReadiness{Configured: true, Ready: v4Ready},
			IPv6: toadctl.FamilyReadiness{Configured: v6Ready, Ready: v6Ready},
		},
	}
	runtime.Toad = toadctl.Snapshot{InterfaceName: "kk-awg0", IfIndex: 7}
	return runtime
}

// testActivationFence is the deterministic unit-test fence (D7R §6.2): every
// checkpoint a unit test writes is fenced to one fixed activation.
func testActivationFence(string) (selectedActivationFence, bool) {
	return selectedActivationFence{
		ActivationID:   "0123456789abcdef0123456789abcdef",
		ModeGeneration: 1,
	}, true
}

// activateManagedRoleForTest arms the role's managed state with a
// deterministic activation so Manager-wired checkpoint writes carry the fence
// without staging a full schema2 transaction. A manager whose constructor
// already applied a marker keeps that marker's activation.
func activateManagedRoleForTest(manager *Manager, role string) {
	manager.SetManagedSelectedRole(role, true)
	manager.mu.Lock()
	if manager.managedActivationID == "" {
		manager.managedActivationID = "0123456789abcdef0123456789abcdef"
		manager.managedSocket = "/run/kk-test.sock"
		manager.modeGeneration = 1
		manager.activationIDFingerprint = activationIDFingerprint(manager.managedActivationID)
	}
	manager.mu.Unlock()
}

// armPrivilegedAuthForTest installs a deterministic service credential and
// returns the wire token (D8 §8.3: v2 requests always carry the token).
func armPrivilegedAuthForTest(t *testing.T, manager *Manager) string {
	t.Helper()
	key := make([]byte, privilegedAuthKeyBytes)
	for i := range key {
		key[i] = byte(i + 1)
	}
	manager.SetPrivilegedAuth(key)
	return encodePrivilegedAuthKey(key)
}

// fencedIntent builds a v2 request intent carrying the manager's active
// activation fence (D8 §8.1/§8.4): the exact wire shape a managed Leshy sends.
func fencedIntent(manager *Manager, zone, prefix string, source LeshyRouteSource) *LeshyRouteIntent {
	activation, generation := manager.activeActivationFenceSnapshot()
	return &LeshyRouteIntent{
		Zone: zone, Prefix: prefix, Source: source,
		ActivationID: activation, ModeGeneration: generation,
	}
}

func newTestSelectedManager(t *testing.T, runtime core.RoleRuntime, fake *selectedRoutesFake) *SelectedRouteManager {
	t.Helper()
	manager := NewSelectedRouteManager(
		routing.NewMemorySelectedRegistry(),
		fake,
		func(string) (core.RoleRuntime, bool) { return runtime, true },
		map[string][]string{"primary": {"primary"}},
		func(string) (string, bool) { return t.TempDir(), true },
	)
	manager.SetActivationFence(testActivationFence)
	manager.SetManagedRoleCheck(func(string) bool { return true })
	return manager
}

func TestRetryQuarantinedRoleRequiresExactParkOwnership(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)
	prefix := netip.MustParsePrefix("203.0.113.10/32")
	desired := routing.SelectedRouteIdentity{
		Table:    routing.ManagedSelectedRouteTable,
		IfIndex:  7,
		Protocol: 4,
		Scope:    routing.ScopeLink,
	}
	if err := manager.registry.Reserve("primary", "primary", prefix, routing.SelectedDNS, 1, 1, "kk-awg0", desired); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkApplying("primary", prefix); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkActive("primary", prefix, desired); err != nil {
		t.Fatal(err)
	}

	unownedPark := routing.SelectedParkIdentity{
		Kind:     routing.SelectedParkUnreachable,
		Table:    routing.ManagedSelectedRouteTable,
		Protocol: 4,
		Metric:   routing.ManagedParkMetric,
	}
	key := keyFor(prefix)
	fake.mu.Lock()
	fake.rows[key] = []routing.SelectedKernelRow{
		{Kind: routing.SelectedKernelRoute, Route: desired, Description: "exact selected route"},
		{Kind: routing.SelectedKernelPark, Park: unownedPark, Description: "unowned unreachable park"},
	}
	fake.mu.Unlock()

	manager.mu.Lock()
	state := manager.roleState("primary")
	state.frozen = true
	state.integrityQuarantined = true
	state.integrityReason = "unowned park row"
	manager.mu.Unlock()

	_, err := manager.retryQuarantinedRole(context.Background(), "primary")
	if err == nil || !strings.Contains(err.Error(), "unauthorized park row") {
		t.Fatalf("unowned park row must retain quarantine, got %v", err)
	}
	manager.mu.Lock()
	state = manager.roleState("primary")
	quarantined, frozen, reason := state.integrityQuarantined, state.frozen, state.integrityReason
	manager.mu.Unlock()
	if !quarantined || !frozen || reason != "unowned park row" {
		t.Fatalf("conflicting park changed quarantine state: quarantined=%t frozen=%t reason=%q", quarantined, frozen, reason)
	}
	if fake.kernelMutationCount() != 0 {
		t.Fatalf("quarantine retry must not mutate the kernel, got %d mutations", fake.kernelMutationCount())
	}

	// Simulate the conflict disappearing outside the retry path. A fresh exact
	// snapshot may prove recovery is safe, but must leave quarantine and freeze
	// intact until Manager accepts the managed recovery reservation.
	fake.mu.Lock()
	fake.rows[key] = []routing.SelectedKernelRow{{
		Kind: routing.SelectedKernelRoute, Route: desired, Description: "exact selected route",
	}}
	fake.mu.Unlock()
	proof, err := manager.retryQuarantinedRole(context.Background(), "primary")
	if err != nil {
		t.Fatalf("clean exact snapshot should produce a read-only proof: %v", err)
	}
	if proof.Role != "primary" || proof.ActivationID == "" || proof.ModeGeneration != 1 ||
		proof.SelectedRouteGeneration != 1 || proof.ToadGeneration != 1 {
		t.Fatalf("clean snapshot returned incomplete recovery identity: %#v", proof)
	}
	manager.mu.Lock()
	state = manager.roleState("primary")
	quarantined, frozen, reason = state.integrityQuarantined, state.frozen, state.integrityReason
	manager.mu.Unlock()
	if !quarantined || !frozen || reason != "unowned park row" {
		t.Fatalf("read-only proof must leave quarantine and freeze intact: quarantined=%t frozen=%t reason=%q", quarantined, frozen, reason)
	}
	if fake.kernelMutationCount() != 0 {
		t.Fatalf("quarantine retry must not mutate the kernel, got %d mutations", fake.kernelMutationCount())
	}
}

func TestManagedRecoveryFreezeStaysClosedUntilPublicationGenerationIsStored(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)
	stateDir := t.TempDir()
	manager.stateDir = func(string) (string, bool) { return stateDir, true }
	reservation := &managedRecoveryReservation{identity: managedRecoveryIdentity{
		Role: "primary", ActivationID: "0123456789abcdef0123456789abcdef", ModeGeneration: 1,
		SelectedRouteGeneration: 7, ToadGeneration: 1, Operation: 1, UnderlayEpoch: 1,
	}}
	manager.mu.Lock()
	state := manager.roleState("primary")
	state.frozen = true
	state.routeGeneration = reservation.identity.SelectedRouteGeneration
	state.recoveryOwner = reservation
	manager.mu.Unlock()
	prefix := netip.MustParsePrefix("203.0.113.10/32")
	desired := routing.SelectedRouteIdentity{
		Table: routing.ManagedSelectedRouteTable, IfIndex: 7,
		Protocol: 4, Scope: routing.ScopeLink,
	}
	if err := manager.registry.Reserve("primary", "primary", prefix, routing.SelectedDNS, 1, 7, "kk-awg0", desired); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkApplying("primary", prefix); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkActive("primary", prefix, desired); err != nil {
		t.Fatal(err)
	}
	initialEntries := manager.RegistrySnapshot("primary")
	if len(initialEntries) != 1 || initialEntries[0].State != routing.SelectedActive || initialEntries[0].RouteGeneration != 7 {
		t.Fatalf("expected one active route at generation 7, got %#v", initialEntries)
	}
	if err := manager.writeCheckpoint("primary", 7); err != nil {
		t.Fatalf("write initial recovery checkpoint: %v", err)
	}

	generation, valid := manager.nextRecoveryGeneration("primary", reservation)
	if !valid || generation != 8 {
		t.Fatalf("expected owned recovery to propose generation 8, got generation=%d valid=%t", generation, valid)
	}
	if opened := manager.OpenPublication("primary"); opened != reservation.identity.SelectedRouteGeneration {
		t.Fatalf("OpenPublication changed the frozen generation: got %d want %d", opened, reservation.identity.SelectedRouteGeneration)
	}
	if opened := manager.Unfreeze("primary"); opened != reservation.identity.SelectedRouteGeneration {
		t.Fatalf("Unfreeze changed the generation while recovery owned the freeze: got %d want %d", opened, reservation.identity.SelectedRouteGeneration)
	}
	manager.mu.Lock()
	state = manager.roleState("primary")
	currentGeneration, frozen, owner := state.routeGeneration, state.frozen, state.recoveryOwner
	manager.mu.Unlock()
	if !frozen || owner != reservation {
		t.Fatalf("recovery admission opened before publication generation was stored: frozen=%t owner=%p", frozen, owner)
	}
	beforeFailure := true
	manager.SetFailpoint(func(point, role string, _ netip.Prefix) error {
		if point == "selected-recovery-checkpoint-before-write" && role == "primary" && beforeFailure {
			beforeFailure = false
			return errors.New("injected failure before checkpoint write")
		}
		return nil
	})
	if manager.finalizeRecovery("primary", reservation, generation, func() bool { return true }, func() bool { return true }) {
		t.Fatal("checkpoint write failure must keep the recovery freeze closed")
	}
	manager.SetFailpoint(nil)
	routeCheckpointPath := filepath.Join(stateDir, "selected-routes.json")
	checkpoint, err := routing.ReadSelectedRoutesCheckpoint(routeCheckpointPath)
	if err != nil {
		t.Fatalf("read checkpoint after pre-write failure: %v", err)
	}
	if checkpoint.RouteGeneration != 7 || len(checkpoint.Entries) != 1 || checkpoint.Entries[0].RouteGeneration != 7 {
		t.Fatalf("pre-write failure changed the durable checkpoint: %#v", checkpoint)
	}
	manager.mu.Lock()
	state = manager.roleState("primary")
	currentGeneration, frozen, owner = state.routeGeneration, state.frozen, state.recoveryOwner
	manager.mu.Unlock()
	if currentGeneration != 7 || !frozen || owner != reservation {
		t.Fatalf("pre-write failure changed live recovery state: generation=%d frozen=%t owner=%p", currentGeneration, frozen, owner)
	}

	afterWriteFailure := true
	manager.SetFailpoint(func(point, role string, _ netip.Prefix) error {
		if point == "selected-recovery-checkpoint-after-write" && role == "primary" && afterWriteFailure {
			afterWriteFailure = false
			return errors.New("injected failure after checkpoint rename")
		}
		return nil
	})
	if manager.finalizeRecovery("primary", reservation, generation, func() bool { return true }, func() bool { return false }) {
		t.Fatal("failed publication commit must leave the freeze and generation untouched")
	}
	manager.SetFailpoint(nil)
	checkpoint, err = routing.ReadSelectedRoutesCheckpoint(routeCheckpointPath)
	if err != nil {
		t.Fatalf("read prepared checkpoint after post-write failure: %v", err)
	}
	if checkpoint.RouteGeneration != 8 || len(checkpoint.Entries) != 1 || checkpoint.Entries[0].RouteGeneration != 8 {
		t.Fatalf("post-write retry must persist the same generation 8: %#v", checkpoint)
	}
	manager.mu.Lock()
	state = manager.roleState("primary")
	currentGeneration, frozen, owner = state.routeGeneration, state.frozen, state.recoveryOwner
	manager.mu.Unlock()
	if currentGeneration != reservation.identity.SelectedRouteGeneration || !frozen || owner != reservation {
		t.Fatalf("failed commit changed recovery state: generation=%d frozen=%t owner=%p", currentGeneration, frozen, owner)
	}
	if got := manager.RegistrySnapshot("primary"); len(got) != 1 || got[0].State != routing.SelectedActive || got[0].RouteGeneration != 7 || got[0].Owned == nil || *got[0].Owned != desired {
		t.Fatalf("failed publication commit changed active route evidence: %#v", got)
	}
	if !manager.finalizeRecovery("primary", reservation, generation, func() bool { return true }, func() bool { return true }) {
		t.Fatal("owned recovery should finalize after publication generation is stored")
	}
	manager.mu.Lock()
	state = manager.roleState("primary")
	currentGeneration, frozen, owner = state.routeGeneration, state.frozen, state.recoveryOwner
	manager.mu.Unlock()
	if currentGeneration != generation || frozen || owner != nil {
		t.Fatalf("owned recovery did not commit generation and release freeze: generation=%d frozen=%t owner=%p", currentGeneration, frozen, owner)
	}
	finalEntries := manager.RegistrySnapshot("primary")
	if len(finalEntries) != 1 || finalEntries[0].State != routing.SelectedActive || finalEntries[0].RouteGeneration != generation ||
		finalEntries[0].Desired != desired || finalEntries[0].Owned == nil || *finalEntries[0].Owned != desired ||
		finalEntries[0].ToadGeneration != initialEntries[0].ToadGeneration || finalEntries[0].Interface != initialEntries[0].Interface {
		t.Fatalf("finalization did not preserve the exact active ownership identity: %#v", finalEntries)
	}
	checkpoint, err = routing.ReadSelectedRoutesCheckpoint(routeCheckpointPath)
	if err != nil {
		t.Fatalf("read final recovery checkpoint: %v", err)
	}
	if checkpoint.RouteGeneration != generation || len(checkpoint.Entries) != 1 || checkpoint.Entries[0].RouteGeneration != generation ||
		checkpoint.Entries[0].State != routing.SelectedActive || checkpoint.Entries[0].Owned == nil || *checkpoint.Entries[0].Owned != desired {
		t.Fatalf("final checkpoint does not match the published generation and active identity: %#v", checkpoint)
	}
	if got := fake.kernelMutationCount(); got != 0 {
		t.Fatalf("recovery generation commit must not mutate kernel routes, got %d mutations", got)
	}
}

func TestPersistRecoveryCheckpointWritesEmptyEntriesAsPresentArray(t *testing.T) {
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), newSelectedRoutesFake())
	stateDir := t.TempDir()
	manager.stateDir = func(string) (string, bool) { return stateDir, true }
	reservation := &managedRecoveryReservation{identity: managedRecoveryIdentity{
		Role: "primary", ActivationID: "0123456789abcdef0123456789abcdef", ModeGeneration: 1,
		SelectedRouteGeneration: 7, ToadGeneration: 1, Operation: 1, UnderlayEpoch: 1,
	}}

	oldCheckpoint, preparedCheckpoint, err := manager.persistRecoveryCheckpoint("primary", reservation, 7, 8)
	if err != nil {
		t.Fatalf("persist empty recovery checkpoint: %v", err)
	}
	if oldCheckpoint.Entries == nil || preparedCheckpoint.Entries == nil || len(oldCheckpoint.Entries) != 0 || len(preparedCheckpoint.Entries) != 0 {
		t.Fatalf("empty inventories must remain present empty arrays: old=%#v prepared=%#v", oldCheckpoint.Entries, preparedCheckpoint.Entries)
	}
	checkpoint, err := routing.ReadSelectedRoutesCheckpoint(filepath.Join(stateDir, "selected-routes.json"))
	if err != nil {
		t.Fatalf("read persisted empty recovery checkpoint: %v", err)
	}
	if checkpoint.RouteGeneration != 8 || checkpoint.Entries == nil || len(checkpoint.Entries) != 0 {
		t.Fatalf("persisted checkpoint must carry generation 8 and an empty entries array: %#v", checkpoint)
	}
}

func TestEnsureAppliesAReadyV4HostIntent(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)

	result, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "applied" || result.Role != "primary" || result.Family != 4 || result.Generation != 1 {
		t.Fatalf("unexpected verdict: %#v", result)
	}
	if fake.reconcileCount() != 1 {
		t.Fatalf("one reconcile expected, got %d", fake.reconcileCount())
	}
	if fake.reconciles[0].IfIndex != 7 {
		t.Fatalf("desired must derive from the toad snapshot: %#v", fake.reconciles[0])
	}
	snapshot := manager.RegistrySnapshot("primary")
	if len(snapshot) != 1 || snapshot[0].State != routing.SelectedActive {
		t.Fatalf("the destination must be active after the ack: %#v", snapshot)
	}
}

func TestDuplicateEnsureCausesOneMutation(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)
	intent := LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS}
	for i := 0; i < 10; i++ {
		if _, err := manager.Ensure(context.Background(), intent); err != nil {
			t.Fatal(err)
		}
	}
	if fake.reconcileCount() != 1 {
		t.Fatalf("duplicate ensures must coalesce to one mutation, got %d", fake.reconcileCount())
	}
}

func TestConcurrentDuplicateEnsureCoalesces(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)
	intent := LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS}

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := manager.Ensure(context.Background(), intent); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if fake.reconcileCount() != 1 {
		t.Fatalf("concurrent duplicate ensures must coalesce, got %d", fake.reconcileCount())
	}
}

func TestNonReadyFamilyIsDenied(t *testing.T) {
	fake := newSelectedRoutesFake()
	// IPv4 ready, IPv6 not: the AAAA intent is denied, the A intent passes.
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)

	result, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "2001:db8::10/128", Source: LeshyRouteDNS,
	})
	var denied *SelectedRouteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("a non-ready family must be denied: %v", err)
	}
	if result.State != "denied" {
		t.Fatalf("the verdict must be denied: %#v", result)
	}
	if fake.reconcileCount() != 0 {
		t.Fatal("a denied intent must not touch the kernel")
	}

	if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	}); err != nil {
		t.Fatalf("the ready family must pass: %v", err)
	}
}

func TestEnsureCannotSelectAnArbitraryInterface(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	// The wire type has no interface fields; the derived target comes from
	// the controller's own snapshot, so a crafted request cannot name one.
	result, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "10.0.0.99/32", Source: LeshyRouteDNS,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.reconciles[0].IfIndex != 7 || fake.reconciles[0].Gateway.IsValid() {
		t.Fatalf("the target must come from the controller snapshot: %#v", fake.reconciles[0])
	}
	_ = result
}

func TestUnhealthyValidationDeniesEveryFamily(t *testing.T) {
	fake := newSelectedRoutesFake()
	runtime := readyRuntime("primary", true, true)
	runtime.Validation.Healthy = false
	runtime.Validation.Reason = "backend validation failed"
	manager := newTestSelectedManager(t, runtime, fake)

	for _, prefix := range []string{"203.0.113.10/32", "2001:db8::10/128"} {
		_, err := manager.Ensure(context.Background(), LeshyRouteIntent{
			Zone: "primary", Prefix: prefix, Source: LeshyRouteDNS,
		})
		if !errors.As(err, new(*SelectedRouteDeniedError)) {
			t.Fatalf("%s must be denied on an unhealthy validation: %v", prefix, err)
		}
	}
	if fake.reconcileCount() != 0 {
		t.Fatal("denied intents must not mutate the kernel")
	}
}

func TestForeignRowConflicts(t *testing.T) {
	fake := newSelectedRoutesFake()
	fake.mu.Lock()
	fake.rows["203.0.113.10/32"] = []routing.SelectedKernelRow{{
		Kind:        routing.SelectedKernelRoute,
		Route:       routing.SelectedRouteIdentity{Table: routing.ManagedSelectedRouteTable, IfIndex: 2, Protocol: 2},
		Description: "foreign row with a different identity",
	}}
	fake.mu.Unlock()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)

	result, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	})
	var conflict *SelectedRouteConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("a foreign row must conflict: %v", err)
	}
	if result.State != "conflict" {
		t.Fatalf("the verdict must be conflict: %#v", result)
	}
}

func TestReserveHappensBeforeTheKernelApply(t *testing.T) {
	// Failure injection: the kernel apply fails after the Reserve. The
	// registry must keep the Pending ownership so recovery can park the
	// destination, and the checkpoint must exist.
	fake := newSelectedRoutesFake()
	fake.applyErr = errors.New("netlink unavailable")
	dir := t.TempDir()
	manager := NewSelectedRouteManager(
		routing.NewMemorySelectedRegistry(),
		fake,
		func(string) (core.RoleRuntime, bool) { return readyRuntime("primary", true, false), true },
		map[string][]string{"primary": {"primary"}},
		func(string) (string, bool) { return dir, true },
	)
	manager.SetActivationFence(testActivationFence)
	manager.SetManagedRoleCheck(func(string) bool { return true })

	_, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	})
	if err == nil {
		t.Fatal("the failed apply must surface an error")
	}
	snapshot := manager.RegistrySnapshot("primary")
	if len(snapshot) != 1 || snapshot[0].State != routing.SelectedApplying {
		t.Fatalf("an authorized interrupted apply keeps the Applying evidence: %#v", snapshot)
	}
	if _, err := routing.ReadSelectedRoutesCheckpoint(dir + "/selected-routes.json"); err != nil {
		t.Fatalf("the reserved ownership must be checkpointed: %v", err)
	}
}

func TestCapacityDeniesTheLastUniqueIntent(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	manager.capacity = 2
	if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.1/32", Source: LeshyRouteDNS}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.2/32", Source: LeshyRouteDNS}); err != nil {
		t.Fatal(err)
	}
	_, err := manager.Ensure(context.Background(), LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.3/32", Source: LeshyRouteDNS})
	if !errors.As(err, new(*SelectedRouteDeniedError)) || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("over-capacity must be a safety denial: %v", err)
	}
	// Existing intents keep reconciling: a refresh is never denied.
	if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.1/32", Source: LeshyRouteDNS}); err != nil {
		t.Fatalf("refreshing an existing intent must be allowed: %v", err)
	}
	// Static intents do not consume the dynamic quota.
	if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{Zone: "primary", Prefix: "10.0.0.0/24", Source: LeshyRouteStatic}); err != nil {
		t.Fatalf("static intents bypass the dynamic quota: %v", err)
	}
}

func TestFreezeBlocksNewEnsuresAndUnfreezeBumpsGeneration(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)

	owned, generation, err := manager.Freeze(context.Background(), "primary")
	if err != nil || generation != 1 || len(owned) != 0 {
		t.Fatalf("freeze on a fresh role seeds generation 1: %v %d %#v", err, generation, owned)
	}
	_, err = manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	})
	if !errors.As(err, new(*SelectedRouteDeniedError)) || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("a frozen role must deny new intents: %v", err)
	}
	newGeneration := manager.Unfreeze("primary")
	if newGeneration != 2 {
		t.Fatalf("unfreeze must bump the seeded route generation: %d", newGeneration)
	}
	if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := manager.RegistrySnapshot("primary")
	if snapshot[0].RouteGeneration != 2 {
		t.Fatalf("the intent must carry the new generation: %#v", snapshot[0])
	}
}

func TestRestoreOnlyReappliesReadyFamilies(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)
	for _, prefix := range []string{"203.0.113.10/32", "2001:db8::10/128"} {
		desired := routing.SelectedRouteDesired{Role: "primary", Prefix: netip.MustParsePrefix(prefix), IfIndex: 7}
		identity, err := fake.NormalizeSelectedRoute(context.Background(), desired)
		if err != nil {
			t.Fatal(err)
		}
		if err := manager.registry.Reserve("primary", "primary", netip.MustParsePrefix(prefix), routing.SelectedDNS, 1, 1, "kk-awg0", identity); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.Restore(context.Background(), "primary", true, false); err != nil {
		t.Fatal(err)
	}
	if fake.reconcileCount() != 1 {
		t.Fatalf("only the ready family is restored: %d", fake.reconcileCount())
	}
	if fake.reconciles[0].Prefix.String() != "203.0.113.10/32" {
		t.Fatalf("the wrong family was restored: %#v", fake.reconciles[0])
	}
}

// §47.3 explicit exception: WithdrawSelected removes the exact selected
// identity while the park is the winning protection; it deliberately does NOT
// run the retirement transaction (no MarkRetiring, no registry removal, no
// selected Owned clear, no park mutation). This is the one production caller
// of RemoveSelectedRoute outside selected_transactions.go and is covered
// here.
func TestWithdrawSelectedRemovesExactRowsWithoutRegistryMutation(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	prefix := netip.MustParsePrefix("203.0.113.10/32")
	desired := routing.SelectedRouteDesired{Role: "primary", Prefix: prefix, IfIndex: 7}
	identity, err := fake.NormalizeSelectedRoute(context.Background(), desired)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.Reserve("primary", "primary", prefix, routing.SelectedDNS, 1, 1, "kk-awg0", identity); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkApplying("primary", prefix); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkActive("primary", prefix, identity); err != nil {
		t.Fatal(err)
	}
	park := routing.SelectedParkIdentity{
		Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
		Protocol: 4, Metric: routing.ManagedParkMetric,
	}
	if err := manager.registry.ReservePark("primary", prefix, park, false); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkParkApplying("primary", prefix); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkParkActive("primary", prefix, park); err != nil {
		t.Fatal(err)
	}
	fake.parkRows[keyFor(prefix)] = park
	if _, _, err := manager.Freeze(context.Background(), "primary"); err != nil {
		t.Fatal(err)
	}

	if err := manager.WithdrawSelected(context.Background(), "primary"); err != nil {
		t.Fatal(err)
	}
	if len(fake.removes) != 1 || fake.removes[0].Prefix != prefix {
		t.Fatalf("withdraw must remove exactly the recorded identity: %#v", fake.removes)
	}
	entries := manager.RegistrySnapshot("primary")
	if len(entries) != 1 {
		t.Fatalf("withdraw must not erase registry ownership: %#v", entries)
	}
	if entries[0].State != routing.SelectedActive || entries[0].Park == nil ||
		entries[0].Park.State != routing.SelectedParkActive {
		t.Fatalf("withdraw must preserve the active selected record and park: %#v", entries[0])
	}
}

// §7.5 plain-restart regression: after WithdrawSelected the record stays
// Active with Owned==Desired on the same interface, but the exact row is
// gone from the kernel and the park cleanup cannot prove restoration until
// Restore re-applies it. A record carrying a park transaction must never be
// treated as already verified.
func TestRestoreReappliesParkedRecordOnSameInterface(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	prefix := netip.MustParsePrefix("203.0.113.10/32")
	desired := routing.SelectedRouteDesired{Role: "primary", Prefix: prefix, IfIndex: 7}
	identity, err := fake.NormalizeSelectedRoute(context.Background(), desired)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.Reserve("primary", "primary", prefix, routing.SelectedDNS, 1, 1, "kk-awg0", identity); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkApplying("primary", prefix); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkActive("primary", prefix, identity); err != nil {
		t.Fatal(err)
	}
	park := routing.SelectedParkIdentity{
		Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
		Protocol: 4, Metric: routing.ManagedParkMetric,
	}
	if err := manager.registry.ReservePark("primary", prefix, park, false); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkParkApplying("primary", prefix); err != nil {
		t.Fatal(err)
	}
	if err := manager.registry.MarkParkActive("primary", prefix, park); err != nil {
		t.Fatal(err)
	}
	fake.parkRows[keyFor(prefix)] = park
	if _, _, err := manager.Freeze(context.Background(), "primary"); err != nil {
		t.Fatal(err)
	}
	if err := manager.WithdrawSelected(context.Background(), "primary"); err != nil {
		t.Fatal(err)
	}
	if fake.reconcileCount() != 0 {
		t.Fatalf("the withdraw must not reconcile: %d", fake.reconcileCount())
	}

	if err := manager.Restore(context.Background(), "primary", true, true); err != nil {
		t.Fatal(err)
	}
	if fake.reconcileCount() != 1 {
		t.Fatalf("the parked record must be re-applied on the same interface, got %d reconciles", fake.reconcileCount())
	}
	entries := manager.RegistrySnapshot("primary")
	if len(entries) != 1 || entries[0].State != routing.SelectedActive ||
		entries[0].Owned == nil || *entries[0].Owned != entries[0].Desired {
		t.Fatalf("the re-applied record must be Active with the verified identity: %#v", entries)
	}
	if entries[0].Park == nil || entries[0].Park.State != routing.SelectedParkActive {
		t.Fatalf("Restore must not touch the park transaction: %#v", entries[0].Park)
	}
}

// movingIdentityFake keeps the platform rows and records but lets a test move
// the normalized identity under a stable integer ifindex — the Windows LUID
// case (§47.4).
type movingIdentityFake struct {
	*selectedRoutesFake
	identity routing.SelectedRouteIdentity
	active   bool
}

func (f *movingIdentityFake) NormalizeSelectedRoute(ctx context.Context, desired routing.SelectedRouteDesired) (routing.SelectedRouteIdentity, error) {
	if f.active {
		return f.identity, nil
	}
	return f.selectedRoutesFake.NormalizeSelectedRoute(ctx, desired)
}

// §47.4 Windows regression: the same ifindex with a different LUID must never
// receive a fast ACK from an old token.
func TestFastPathRejectsSameIfIndexDifferentLUID(t *testing.T) {
	fake := newSelectedRoutesFake()
	moving := &movingIdentityFake{selectedRoutesFake: fake}
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	manager.SetRoutes(moving)
	manager.SetRouteAuthorityReady()

	intent := LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS}
	if _, err := manager.Ensure(context.Background(), intent); err != nil {
		t.Fatal(err)
	}
	base, err := fake.NormalizeSelectedRoute(context.Background(), routing.SelectedRouteDesired{
		Role: "primary", Prefix: netip.MustParsePrefix("203.0.113.10/32"), IfIndex: 7,
	})
	if err != nil {
		t.Fatal(err)
	}
	moving.identity = base
	moving.identity.InterfaceLuid = 9999
	moving.active = true

	// The old token still proves the previous LUID. The current Desired must
	// be normalized before the zero-I/O decision and must not match, so the
	// call re-drives the canonical transaction instead of answering from the
	// stale token.
	_, _ = manager.Ensure(context.Background(), intent)
	entries := manager.RegistrySnapshot("primary")
	if len(entries) != 1 {
		t.Fatalf("one record expected: %#v", entries)
	}
	if entries[0].Desired.InterfaceLuid != 9999 {
		t.Fatalf("the fast path must not ACK an old token across an LUID change: %#v", entries[0].Desired)
	}
}

func TestForgetRemovesOnlyTheNamedIntent(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	for _, prefix := range []string{"203.0.113.10/32", "203.0.113.11/32"} {
		if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{Zone: "primary", Prefix: prefix, Source: LeshyRouteDNS}); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.Forget(context.Background(), LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS}); err != nil {
		t.Fatal(err)
	}
	if len(fake.removes) != 1 || fake.removes[0].Prefix.String() != "203.0.113.10/32" {
		t.Fatalf("forget must remove exactly the named row: %#v", fake.removes)
	}
	if got := len(manager.RegistrySnapshot("primary")); got != 1 {
		t.Fatalf("one entry must remain: %d", got)
	}
}

func TestUnknownZoneIsAHardError(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	_, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "unknown", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	})
	if !errors.As(err, new(*SelectedRouteDeniedError)) {
		t.Fatalf("an unknown zone must be a hard denial: %v", err)
	}
	if fake.reconcileCount() != 0 {
		t.Fatal("an unknown zone must not mutate anything")
	}
}

func TestAPIEnsureEndToEndVerdictMapping(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	activateManagedRoleForTest(manager, "primary")
	manager.selectedRoutes.SetRouteAuthorityReady()
	token := armPrivilegedAuthForTest(t, manager)
	if manager.selectedRoutes == nil {
		t.Fatal("the manager must wire the selected-route surface")
	}
	fake := newSelectedRoutesFake()
	manager.selectedRoutes.SetRoutes(fake)
	runtime := readyRuntime("primary", true, true)
	manager.selectedRoutes.roleRuntime = func(string) (core.RoleRuntime, bool) {
		return runtime, true
	}

	response := manager.Handle(context.Background(), Request{
		Version: 3, ID: "t", Method: "EnsureLeshyRoute", Role: "primary",
		PrivilegedAuth: token,
		LeshyRoute:     fencedIntent(manager, "primary", "203.0.113.10/32", LeshyRouteDNS),
	})
	if !response.OK || response.LeshyRoute == nil || response.LeshyRoute.State != "applied" {
		t.Fatalf("e2e ensure must be applied: %#v (%v)", response, response.Error)
	}
	if response.LeshyRoute.ActivationID == "" || response.LeshyRoute.ModeGeneration == 0 {
		t.Fatalf("a v2 verdict must echo the active fence: %#v", response.LeshyRoute)
	}
	if fake.reconcileCount() != 1 {
		t.Fatalf("the e2e path must mutate once: %d", fake.reconcileCount())
	}
}

func TestAPIDeniedVerdictIsAnOKResponse(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	fake := newSelectedRoutesFake()
	manager.selectedRoutes.SetRoutes(fake)
	manager.selectedRoutes.roleRuntime = func(string) (core.RoleRuntime, bool) {
		return core.RoleRuntime{Desired: false}, true
	}
	activateManagedRoleForTest(manager, "primary")
	manager.selectedRoutes.SetRouteAuthorityReady()
	token := armPrivilegedAuthForTest(t, manager)

	response := manager.Handle(context.Background(), Request{
		Version: 3, ID: "t", Method: "EnsureLeshyRoute", Role: "primary",
		PrivilegedAuth: token,
		LeshyRoute:     fencedIntent(manager, "primary", "203.0.113.10/32", LeshyRouteDNS),
	})
	if !response.OK || response.LeshyRoute == nil {
		t.Fatalf("a denial must be an OK response with a verdict: %#v", response)
	}
	if response.LeshyRoute.State == "" {
		t.Fatalf("the verdict state must be set: %#v", response.LeshyRoute)
	}
}

func TestConfiguredZoneMustMapToExactlyOneRole(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	// The single-role install maps the primary zone to exactly one role; a
	// second role on the same zone would make Ensure fail hard.
	if got := manager.selectedRoutes.zoneRoles["primary"]; len(got) != 1 {
		t.Fatalf("the primary zone must map to exactly one role: %#v", got)
	}
}

func TestCustomZoneSwapKeepsRendererAndRouteResolverAligned(t *testing.T) {
	configDir := t.TempDir()
	officePath := writeConfigWithZone(t, configDir, "office", "amneziawg2", "vpn-office")
	studioPath := writeConfigWithZone(t, configDir, "studio", "amneziawg2", "vpn-studio")
	paths := hermeticRuntimePaths(t)
	for role, content := range map[string]string{
		"office": "office.dev\n",
		"studio": "studio.dev\n",
	} {
		if err := config.WriteRoutingList(paths.RoutingDir, role, content); err != nil {
			t.Fatalf("write %s routing list: %v", role, err)
		}
	}

	readTargets := func(configPath string) map[string]string {
		t.Helper()
		zones, err := config.ReadLeshyZones(configPath)
		if err != nil {
			t.Fatalf("read generated Leshy zones: %v", err)
		}
		targets := make(map[string]string, len(zones))
		for _, zone := range zones {
			targets[zone.Name] = zone.RouteTarget
		}
		return targets
	}

	before, err := NewManager([]string{officePath, studioPath}, &fakeLauncher{}, controlTestSocket(t, configDir))
	if err != nil {
		t.Fatal(err)
	}
	beforeClosed := false
	t.Cleanup(func() {
		if !beforeClosed {
			before.Close()
		}
	})
	if err := before.SetRuntimePaths(paths); err != nil {
		t.Fatal(err)
	}
	if err := before.RegenerateLeshyConfig(); err != nil {
		t.Fatalf("generate the original custom-zone policy: %v", err)
	}
	beforeTargets := readTargets(paths.LeshyConfig)
	if len(beforeTargets) != 2 || beforeTargets["vpn-office"] != config.RoleZoneTarget(paths.LeshyPublication, "office") ||
		beforeTargets["vpn-studio"] != config.RoleZoneTarget(paths.LeshyPublication, "studio") {
		t.Fatalf("original custom-zone targets = %#v", beforeTargets)
	}
	if got := before.selectedRoutes.zoneRoles["vpn-office"]; len(got) != 1 || got[0] != "office" {
		t.Fatalf("original vpn-office route owner = %v, want office", got)
	}

	before.Close()
	beforeClosed = true
	officePath = writeConfigWithZone(t, configDir, "office", "amneziawg2", "vpn-studio")
	studioPath = writeConfigWithZone(t, configDir, "studio", "amneziawg2", "vpn-office")
	manager, err := NewManager([]string{officePath, studioPath}, &fakeLauncher{}, controlTestSocket(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	if err := manager.SetRuntimePaths(paths); err != nil {
		t.Fatal(err)
	}
	if err := manager.RegenerateLeshyConfig(); err != nil {
		t.Fatalf("regenerate the swapped custom-zone policy: %v", err)
	}
	afterTargets := readTargets(paths.LeshyConfig)
	if len(afterTargets) != len(beforeTargets) || afterTargets["vpn-office"] != config.RoleZoneTarget(paths.LeshyPublication, "studio") ||
		afterTargets["vpn-studio"] != config.RoleZoneTarget(paths.LeshyPublication, "office") {
		t.Fatalf("swapped custom-zone targets = %#v; original zone set = %#v", afterTargets, beforeTargets)
	}
	if got := manager.selectedRoutes.zoneRoles["vpn-office"]; len(got) != 1 || got[0] != "studio" {
		t.Fatalf("swapped vpn-office route owner = %v, want studio", got)
	}

	for _, role := range []string{"office", "studio"} {
		activateManagedRoleForTest(manager, role)
	}
	manager.selectedRoutes.SetRouteAuthorityReady()
	fake := newSelectedRoutesFake()
	manager.selectedRoutes.SetRoutes(fake)
	manager.selectedRoutes.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		zone, ok := map[string]string{"office": "vpn-studio", "studio": "vpn-office"}[role]
		if !ok {
			return core.RoleRuntime{}, false
		}
		return readyRuntime(zone, true, true), true
	}
	token := armPrivilegedAuthForTest(t, manager)
	response := manager.Handle(context.Background(), Request{
		Version: 3, ID: "custom-zone-swap", Method: "EnsureLeshyRoute", Role: "studio",
		PrivilegedAuth: token,
		LeshyRoute:     fencedIntent(manager, "vpn-office", "203.0.113.10/32", LeshyRouteDNS),
	})
	if !response.OK || response.LeshyRoute == nil || response.LeshyRoute.State != "applied" ||
		response.LeshyRoute.Role != "studio" || response.LeshyRoute.Zone != "vpn-office" {
		t.Fatalf("Ensure(vpn-office) after the role swap = %#v (%v), want an applied route through studio", response, response.Error)
	}
	if fake.reconcileCount() != 1 {
		t.Fatalf("the swapped zone must reconcile once through its resolved owner, got %d", fake.reconcileCount())
	}
}

func TestManagedModeGateRequiresSocketAndVerifiedLeshy(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableManagedSelectedRoutes("", true); err == nil {
		t.Fatal("managed mode without a socket must be refused")
	}
	if err := manager.EnableManagedSelectedRoutes("/run/kikimora/core.sock", false); err == nil {
		t.Fatal("managed mode without a verified Leshy must be refused")
	}
	// Nothing flipped: the install stays in legacy-file mode.
	if manager.managedSocketForGeneration() != "" {
		t.Fatal("a refused activation must not leave managed state behind")
	}
	if manager.managedSelected("primary") {
		t.Fatal("no role may run the managed sequence after a refused activation")
	}
}

func TestManagedModeActivationGeneratesTheManagedConfig(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	manager.routingDir = filepath.Join(dir, "routes")
	configPath := filepath.Join(dir, "leshy", "config.toml")
	manager.leshyConfigPath = configPath
	enableManagedForTest(t, manager, dir, "/run/kikimora/core.sock")
	generated, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(generated)
	if !strings.Contains(content, "routing_backend = \"kikimora\"") ||
		!strings.Contains(content, "kikimora_socket = \"/run/kikimora/core.sock\"") {
		t.Fatalf("the generated config must select the managed backend:\n%s", content)
	}
	if !manager.managedSelected("primary") {
		t.Fatal("the role must run the managed recovery sequence")
	}
	// The marker persists: a restarted core re-arms the mode.
	restarted, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	restarted.configDir = dir
	restarted.SetStateDir(dir)
	restarted.routingDir = manager.routingDir
	restarted.bypassConfigPath = manager.bypassConfigPath
	restarted.bypassMode = ""
	restarted.bypassModeLoaded = false
	restarted.leshyConfigPath = configPath
	if !restarted.managedSelected("primary") || restarted.managedSocketForGeneration() != "/run/kikimora/core.sock" {
		t.Fatalf("the marker must re-arm the managed mode at boot: %#v", restarted.managedSelectedRoles)
	}
	// Regeneration after the restart keeps the managed backend.
	if err := restarted.RegenerateLeshyConfig(); err != nil {
		t.Fatal(err)
	}
	regenerated, _ := os.ReadFile(configPath)
	if !strings.Contains(string(regenerated), "routing_backend = \"kikimora\"") {
		t.Fatalf("the regenerated config lost the managed backend:\n%s", regenerated)
	}
}

func TestManagedModeDisableIsOneExplicitTransaction(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	manager.routingDir = filepath.Join(dir, "routes")
	configPath := filepath.Join(dir, "leshy", "config.toml")
	manager.leshyConfigPath = configPath
	enableManagedForTest(t, manager, dir, "/run/kikimora/core.sock")
	if err := manager.DisableManagedSelectedRoutes(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), "routing_backend") {
		t.Fatalf("the rollback must remove the managed backend keys:\n%s", content)
	}
	if manager.managedSelected("primary") || manager.managedSocketForGeneration() != "" {
		t.Fatal("the rollback must clear the managed state")
	}
	if _, err := os.Stat(manager.managedMarkerPath()); !os.IsNotExist(err) {
		t.Fatal("the marker must be gone after the rollback")
	}
}

func TestGeneratedManagedConfigRequiresTheSocket(t *testing.T) {
	dir := t.TempDir()
	server := config.LeshyServer{RoutingBackend: "kikimora", KikimoraSocket: ""}
	if err := config.WriteLeshyConfig(filepath.Join(dir, "config.toml"), server, nil); err == nil {
		t.Fatal("a managed config without a socket must not be written")
	}
	valid := config.LeshyServer{
		RoutingBackend:         "kikimora",
		KikimoraSocket:         "/run/kikimora/core.sock",
		KikimoraAuthFile:       "/run/kikimora/control-route-auth.key",
		KikimoraActivationID:   "0123456789abcdef0123456789abcdef",
		KikimoraModeGeneration: 1,
	}
	path := filepath.Join(dir, "config.toml")
	if err := config.WriteLeshyConfig(path, valid, nil); err != nil {
		t.Fatal(err)
	}
	readBack := config.ReadLeshyServer(path)
	if readBack.RoutingBackend != "kikimora" || readBack.KikimoraSocket != "/run/kikimora/core.sock" {
		t.Fatalf("managed fields round-trip: %#v", readBack)
	}
}

func TestDiagnosticsCounters(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	intent := LeshyRouteIntent{Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS}
	if _, err := manager.Ensure(context.Background(), intent); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := manager.Ensure(context.Background(), intent); err != nil {
			t.Fatal(err)
		}
	}
	// A new unique intent over the (tightened) capacity is a denial.
	manager.capacity = 1
	if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.99/32", Source: LeshyRouteDNS,
	}); !errors.As(err, new(*SelectedRouteDeniedError)) {
		t.Fatal("setup: a denial was expected")
	}
	stats := manager.Diagnostics("primary")
	if stats.Ensures != 7 || stats.KernelMutations != 1 || stats.DuplicateHits != 5 || stats.Denials != 1 {
		t.Fatalf("counters mismatch: %#v", stats)
	}
	if stats.Registered != 1 || stats.Active != 1 {
		t.Fatalf("registry counts mismatch: %#v", stats)
	}
}

func TestSoakTenThousandDuplicateEnsuresStayFlat(t *testing.T) {
	// Deterministic fake-kernel soak (08D K10): 10k DNS classifications over
	// 100 unique destinations. After convergence the kernel mutation count
	// must stay flat, duplicates must be accepted through the fast path,
	// and the registry must stay bounded by the capacity.
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)

	const unique = 100
	for i := 0; i < unique; i++ {
		intent := LeshyRouteIntent{
			Zone:   "primary",
			Prefix: fmt.Sprintf("203.0.%d.%d/32", i/256, i%256),
			Source: LeshyRouteDNS,
		}
		if _, err := manager.Ensure(context.Background(), intent); err != nil {
			t.Fatal(err)
		}
	}
	if fake.reconcileCount() != unique {
		t.Fatalf("convergence: %d mutations for %d unique intents", fake.reconcileCount(), unique)
	}

	for i := 0; i < 10_000; i++ {
		intent := LeshyRouteIntent{
			Zone:   "primary",
			Prefix: fmt.Sprintf("203.0.%d.%d/32", (i%unique)/256, (i%unique)%256),
			Source: LeshyRouteDNS,
		}
		if _, err := manager.Ensure(context.Background(), intent); err != nil {
			t.Fatal(err)
		}
	}
	if fake.reconcileCount() != unique {
		t.Fatalf("replayed classifications mutated the kernel: %d", fake.reconcileCount())
	}
	stats := manager.Diagnostics("primary")
	if stats.KernelMutations != unique {
		t.Fatalf("kernel mutations drifted: %#v", stats)
	}
	if stats.DuplicateHits != 10_000 {
		t.Fatalf("duplicate hits: %#v", stats)
	}
	if stats.Registered != unique {
		t.Fatalf("the registry must stay bounded by the workload: %#v", stats)
	}
	// Family snapshots stay split for diagnostics.
	if len(manager.registry.SnapshotFamily("primary", 4)) != unique {
		t.Fatal("family snapshot mismatch")
	}
}

func TestRoleSnapshotCarriesSelectedRouteDiagnostics(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	fake := newSelectedRoutesFake()
	activateManagedRoleForTest(manager, "primary")
	manager.selectedRoutes.SetRouteAuthorityReady()
	manager.selectedRoutes.SetRoutes(fake)
	manager.selectedRoutes.roleRuntime = func(string) (core.RoleRuntime, bool) {
		return readyRuntime("primary", true, true), true
	}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := manager.Snapshot()
	var role *RoleSnapshot
	for i := range snapshot.Roles {
		if snapshot.Roles[i].ID == "primary" {
			role = &snapshot.Roles[i]
		}
	}
	if role == nil || role.SelectedRoutes == nil {
		t.Fatalf("role diagnostics missing: %#v", snapshot.Roles)
	}
	if role.SelectedRoutes.Active != 1 || role.SelectedRoutes.KernelMutations != 1 {
		t.Fatalf("snapshot diagnostics mismatch: %#v", role.SelectedRoutes)
	}
}

func TestRoleIPv6DefaultOnAndPerRoleToggle(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "amneziawg2")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	// The role needs a routing list, otherwise the generator emits no zone.
	// Hermetic (08D1 §39.1): the list directory is redirected before any
	// write — no ordinary unit test touches the host /etc tree.
	manager.routingDir = filepath.Join(dir, "leshy", "domains")
	if err := os.MkdirAll(manager.routingDir, 0o750); err != nil {
		t.Fatal(err)
	}
	routingDir := manager.routingDirectory()
	if err := config.WriteRoutingList(manager.routingDirectory(), "primary", "example.com\n"); err != nil {
		t.Fatal(err)
	}
	manager.bypassConfigPath = filepath.Join(dir, "leshy", "bypass.json")
	configPath := filepath.Join(dir, "leshy", "config.toml")
	manager.leshyConfigPath = configPath
	// AUD2B: a successful SetRoleIPv6 reloads Leshy exactly once; the stub
	// keeps the test hermetic and counts the reloads.
	var reloads int
	manager.reloadHook = func(context.Context) error {
		reloads++
		return nil
	}

	// Default: dual-stack on.
	if err := manager.RegenerateLeshyConfig(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "ipv6 = true") {
		t.Fatalf("IPv6 must default to enabled:\n%s", content)
	}

	// The UI toggle flips the policy per role and regenerates.
	response := manager.Handle(context.Background(), Request{
		Version: APIVersion, ID: "t", Method: "SetRoleIPv6", Role: "primary", Enabled: boolPtr(false),
	})
	if !response.OK {
		t.Fatalf("SetRoleIPv6 failed: %#v", response)
	}
	if reloads != 1 {
		t.Fatalf("a successful SetRoleIPv6 reloaded Leshy %d times, want exactly 1", reloads)
	}
	if manager.RoleIPv6("primary") {
		t.Fatal("the toggle must persist off")
	}
	content, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "ipv6 = false") {
		t.Fatalf("the regenerated zone must carry the disabled policy:\n%s", content)
	}

	// The snapshot exposes the policy for the UI.
	snapshot := manager.Snapshot()
	for _, role := range snapshot.Roles {
		if role.ID == "primary" && role.LeshyIPv6 {
			t.Fatalf("snapshot must reflect the disabled policy: %#v", role)
		}
	}

	// An unknown role is refused.
	response = manager.Handle(context.Background(), Request{
		Version: APIVersion, ID: "t", Method: "SetRoleIPv6", Role: "nope", Enabled: boolPtr(true),
	})
	if response.OK {
		t.Fatal("an unknown role must be refused")
	}

	// Back on: the toggle is per role, nothing else changes.
	if err := manager.SetRoleIPv6("primary", true); err != nil {
		t.Fatal(err)
	}
	if !manager.RoleIPv6("primary") {
		t.Fatal("the toggle must persist on")
	}
	_ = routingDir
}

func boolPtr(v bool) *bool { return &v }

func TestFlushZoneRemovesEveryRegisteredIntentOfTheZone(t *testing.T) {
	fake := newSelectedRoutesFake()
	manager := newTestSelectedManager(t, readyRuntime("primary", true, true), fake)
	for _, prefix := range []string{"203.0.113.10/32", "2001:db8::10/128"} {
		if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{
			Zone: "primary", Prefix: prefix, Source: LeshyRouteDNS,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.FlushZone(context.Background(), "primary"); err != nil {
		t.Fatal(err)
	}
	if got := len(manager.RegistrySnapshot("primary")); got != 0 {
		t.Fatalf("the zone must be flushed: %d entries left", got)
	}
	if len(fake.removes) != 2 {
		t.Fatalf("both kernel rows must be forgotten: %#v", fake.removes)
	}
	// An unknown zone is a hard denial, not a silent success.
	if err := manager.FlushZone(context.Background(), "nope"); !errors.As(err, new(*SelectedRouteDeniedError)) {
		t.Fatalf("an unknown zone must be denied: %v", err)
	}
}

func TestSetSelectedRouteWriterDeniesUntilWired(t *testing.T) {
	// A manager constructed without a writer denies everything fail-closed;
	// SetRoutes flips it live.
	manager := NewSelectedRouteManager(
		routing.NewMemorySelectedRegistry(),
		nil,
		func(string) (core.RoleRuntime, bool) { return readyRuntime("primary", true, true), true },
		map[string][]string{"primary": {"primary"}},
		func(string) (string, bool) { return t.TempDir(), true },
	)
	manager.SetActivationFence(testActivationFence)
	manager.SetManagedRoleCheck(func(string) bool { return true })
	_, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	})
	if !errors.As(err, new(*SelectedRouteDeniedError)) || !strings.Contains(err.Error(), "no selected-route writer") {
		t.Fatalf("an unwired writer must deny: %v", err)
	}
	fake := newSelectedRoutesFake()
	manager.SetRoutes(fake)
	if _, err := manager.Ensure(context.Background(), LeshyRouteIntent{
		Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
	}); err != nil {
		t.Fatalf("after SetRoutes the intent must apply: %v", err)
	}
}

func TestCanonicalIntentPrefixRejectsBadShapes(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
		source LeshyRouteSource
	}{
		{"non-canonical v4", "203.0.113.10/24", LeshyRouteDNS},
		{"mapped ipv6", "::ffff:203.0.113.10/128", LeshyRouteDNS},
		{"dns non-host", "10.0.0.0/8", LeshyRouteDNS},
		{"unknown source", "203.0.113.10/32", "carrier-pigeon"},
	}
	for _, tc := range cases {
		_, err := canonicalIntentPrefix(LeshyRouteIntent{Zone: "primary", Prefix: tc.prefix, Source: tc.source})
		if err == nil {
			t.Fatalf("%s must be rejected", tc.name)
		}
	}
	// Static intents may be non-host, canonical only.
	prefix, err := canonicalIntentPrefix(LeshyRouteIntent{Zone: "primary", Prefix: "10.0.0.0/24", Source: LeshyRouteStatic})
	if err != nil {
		t.Fatal(err)
	}
	if prefix.String() != "10.0.0.0/24" {
		t.Fatalf("static prefix: %v", prefix)
	}
}

func TestConflictErrorImplementsTheContract(t *testing.T) {
	err := &SelectedRouteConflictError{Role: "primary", Zone: "primary", Prefix: "10.0.0.1/32"}
	if !isConflictErr(err) {
		t.Fatal("isConflictErr must recognize the typed conflict")
	}
	if err.Error() != "route 10.0.0.1/32 conflicts with a foreign row for role \"primary\"" {
		t.Fatalf("conflict message: %s", err.Error())
	}
}
