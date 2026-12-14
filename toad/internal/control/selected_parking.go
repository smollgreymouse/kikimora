package control

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/platform"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

// Managed parking, selected withdrawal and exact restoration live in the
// SelectedRouteManager (08D1 §7): the registry/checkpoint is the single
// authority, parking.Manager is never consulted on the managed path, and
// every park kernel mutation is bracketed by a durable Pending/Applying/
// Retiring record.

// ParkingState derives the product parking view from the registry (§7.1):
// it reports proven protection only — ParkActive/Retiring records with an
// exact Owned identity — never a park transaction that has not been read
// back.
func (m *SelectedRouteManager) ParkingState(role string) parking.State {
	return m.parkingState(m.registry.Snapshot(role))
}

func (m *SelectedRouteManager) parkingState(entries []routing.SelectedRoute) parking.State {
	state := parking.State{}
	allProven := len(entries) > 0
	for _, entry := range entries {
		if entry.Park != nil && entry.Park.Owned != nil &&
			(entry.Park.State == routing.SelectedParkActive || entry.Park.State == routing.SelectedParkRetiring) {
			state.Prefixes = append(state.Prefixes, entry.Prefix)
		}
		// Active is true only when every non-Retiring selected record that
		// recovery intends to protect carries an exact ParkActive
		// Owned==Desired.
		if entry.State == routing.SelectedRetiring {
			continue
		}
		if entry.Park == nil || entry.Park.State != routing.SelectedParkActive ||
			entry.Park.Owned == nil || *entry.Park.Owned != entry.Park.Desired {
			allProven = false
		}
	}
	state.Count = len(state.Prefixes)
	state.Active = allProven && state.Count == len(entries)
	return state
}

// ParkRegistered installs and verifies the fail-closed protection for every
// non-Retiring registered record while the old selected rows still exist
// (§7.2). Precondition: the role is frozen. Every transition that changes
// park state or identity is checkpointed before the next kernel mutation.
// A later prefix failure leaves earlier Active parks checkpointed; recovery
// stays frozen and a retry resumes by state.
func (m *SelectedRouteManager) ParkRegistered(ctx context.Context, role string) error {
	m.mu.Lock()
	state := m.roleState(role)
	frozen := state.frozen
	m.mu.Unlock()
	if !frozen {
		return fmt.Errorf("ParkRegistered for role %q requires a frozen role", role)
	}
	if !m.routesResolved {
		return fmt.Errorf("this platform has no managed-park writer")
	}
	state.applyMu.Lock()
	defer state.applyMu.Unlock()

	// Stable registry snapshot in canonical prefix order.
	entries := m.registry.Snapshot(role)
	for _, entry := range entries {
		if entry.State == routing.SelectedRetiring {
			// Retirement owns their cleanup (§7.2).
			continue
		}
		if err := m.parkOne(ctx, role, entry); err != nil {
			return err
		}
	}
	return nil
}

// parkOne resumes one record's park transaction by its persisted state
// (§7.2).
func (m *SelectedRouteManager) parkOne(ctx context.Context, role string, entry routing.SelectedRoute) error {
	prefix := entry.Prefix
	parkDesired, err := m.routes.NormalizeManagedPark(ctx, prefix)
	if err != nil {
		return err
	}

	switch parkStateOf(entry) {
	case parkStateNone:
		return m.runParkTransaction(ctx, role, prefix, parkDesired, entry.Park == nil)

	case parkStatePending:
		current := entry
		if current.Park == nil || current.Park.Desired != parkDesired {
			// The platform park identity changed: re-reserve with
			// forcePending, preserving the previous Owned (§7.2).
			if err := m.registry.ReservePark(role, prefix, parkDesired, true); err != nil {
				return err
			}
			if err := m.writeCheckpoint(role, m.routeGenerationLocked(role)); err != nil {
				return err
			}
			updated, _ := m.registryEntry(role, prefix)
			current = *updated
		}
		if err := m.routes.PreflightManagedPark(ctx, prefix, parkDesired, &current); err != nil {
			return err
		}
		return m.applyParkTransaction(ctx, role, prefix, parkDesired, &current)

	case parkStateApplying:
		// The mutation was already authorized: no Pending preflight again
		// (§7.2). Reconcile with the Applying record.
		return m.applyParkTransaction(ctx, role, prefix, parkDesired, &entry)

	case parkStateActive:
		if entry.Park != nil && entry.Park.Desired == parkDesired && entry.Park.Owned != nil {
			present, err := m.routes.ObserveManagedPark(ctx, prefix, *entry.Park.Owned)
			if err != nil {
				return err
			}
			if present {
				// Exact proof: zero mutation (§7.2).
				return nil
			}
		}
		// The exact Active park is missing or the current identity changed:
		// re-reserve with forcePending. The platform creates/verifies the
		// new Desired before deleting the stale exact old Owned, so the
		// ifindex change never opens a protection hole.
		if err := m.registry.ReservePark(role, prefix, parkDesired, true); err != nil {
			return err
		}
		if err := m.writeCheckpoint(role, m.routeGenerationLocked(role)); err != nil {
			return err
		}
		refreshed, _ := m.registryEntry(role, prefix)
		if err := m.routes.PreflightManagedPark(ctx, prefix, parkDesired, refreshed); err != nil {
			return err
		}
		return m.applyParkTransaction(ctx, role, prefix, parkDesired, refreshed)

	case parkStateRetiring:
		// Complete the interrupted retirement first, then start the
		// nil-Park transaction because this recovery still requires
		// protection before WithdrawSelected (§7.2).
		if err := m.resumeParkRetirement(ctx, role, prefix, *entry.Park); err != nil {
			return err
		}
		return m.runParkTransaction(ctx, role, prefix, parkDesired, true)
	}
	return fmt.Errorf("park %s has an unknown state", prefix)
}

type parkTransactionState int

const (
	parkStateNone parkTransactionState = iota
	parkStatePending
	parkStateApplying
	parkStateActive
	parkStateRetiring
)

func parkStateOf(entry routing.SelectedRoute) parkTransactionState {
	if entry.Park == nil {
		return parkStateNone
	}
	switch entry.Park.State {
	case routing.SelectedParkPending:
		return parkStatePending
	case routing.SelectedParkApplying:
		return parkStateApplying
	case routing.SelectedParkActive:
		return parkStateActive
	case routing.SelectedParkRetiring:
		return parkStateRetiring
	}
	return parkStateNone
}

// runParkTransaction runs the full nil-Park transaction (§7.2): Reserve →
// Pending checkpoint → Preflight → Applying checkpoint → Reconcile →
// Active checkpoint.
func (m *SelectedRouteManager) runParkTransaction(ctx context.Context, role string, prefix netip.Prefix, parkDesired routing.SelectedParkIdentity, preflight bool) error {
	if err := m.registry.ReservePark(role, prefix, parkDesired, false); err != nil {
		return err
	}
	if err := m.writeCheckpoint(role, m.routeGenerationLocked(role)); err != nil {
		return err
	}
	if err := m.runFailpoint("park.after_pending_checkpoint", role, prefix); err != nil {
		return err
	}
	record, _ := m.registryEntry(role, prefix)
	if preflight {
		if err := m.routes.PreflightManagedPark(ctx, prefix, parkDesired, record); err != nil {
			return err
		}
		if err := m.runFailpoint("park.after_preflight", role, prefix); err != nil {
			return err
		}
	}
	latest, _ := m.registryEntry(role, prefix)
	return m.applyParkTransaction(ctx, role, prefix, parkDesired, latest)
}

// applyParkTransaction authorizes and executes the park mutation: MarkPark
// Applying → Applying checkpoint → Reconcile → MarkParkActive → Active
// checkpoint.
func (m *SelectedRouteManager) applyParkTransaction(ctx context.Context, role string, prefix netip.Prefix, parkDesired routing.SelectedParkIdentity, record *routing.SelectedRoute) error {
	if err := m.registry.MarkParkApplying(role, prefix); err != nil {
		return err
	}
	if err := m.writeCheckpoint(role, m.routeGenerationLocked(role)); err != nil {
		return err
	}
	if err := m.runFailpoint("park.after_applying_checkpoint", role, prefix); err != nil {
		return err
	}
	result, err := m.routes.ReconcileManagedPark(ctx, role, prefix, record)
	if err != nil {
		return err
	}
	if err := m.runFailpoint("park.after_kernel_reconcile", role, prefix); err != nil {
		return err
	}
	if result.Verified != parkDesired {
		return fmt.Errorf("park reconcile verified %v but the desired identity is %v", result.Verified, parkDesired)
	}
	if err := m.registry.MarkParkActive(role, prefix, result.Verified); err != nil {
		return err
	}
	if err := m.runFailpoint("park.after_mark_active", role, prefix); err != nil {
		return err
	}
	if err := m.writeCheckpoint(role, m.routeGenerationLocked(role)); err != nil {
		return err
	}
	return m.runFailpoint("park.after_active_checkpoint", role, prefix)
}

// resumeParkRetirement completes an interrupted park retirement (§7.5
// ParkRetiring): exact RemoveManagedPark, absent is success, then ClearPark
// with a checkpoint.
func (m *SelectedRouteManager) resumeParkRetirement(ctx context.Context, role string, prefix netip.Prefix, park routing.SelectedPark) error {
	if err := m.routes.RemoveManagedPark(ctx, role, prefix, park); err != nil {
		return err
	}
	if err := m.runFailpoint("park.after_kernel_delete", role, prefix); err != nil {
		return err
	}
	if err := m.registry.ClearPark(role, prefix); err != nil {
		return err
	}
	return m.writeCheckpoint(role, m.routeGenerationLocked(role))
}

// WithdrawSelected removes only the exact registered selected identities
// after every record's protection is proven (§5.7/§7.3): the park is then
// the winning same-prefix protection, and the step succeeds only when the
// selected identities are absent and the exact persisted parks are present.
// It does not MarkRetiring, remove registry ownership, clear selected Owned
// or mutate the park transaction.
//
// §47.3 explicit exception: this is the only production caller of
// RemoveSelectedRoute outside selected_transactions.go. It is not a
// retirement — the record and its ownership evidence must survive so the
// later Restore/ObserveRestoration can prove the exact row. The exception is
// covered by TestWithdrawSelectedRemovesExactRowsWithoutRegistryMutation.
func (m *SelectedRouteManager) WithdrawSelected(ctx context.Context, role string) error {
	m.mu.Lock()
	state := m.roleState(role)
	frozen := state.frozen
	m.mu.Unlock()
	if !frozen {
		return fmt.Errorf("WithdrawSelected for role %q requires a frozen role", role)
	}
	if !m.routesResolved {
		return fmt.Errorf("this platform has no selected-route writer")
	}
	state.applyMu.Lock()
	defer state.applyMu.Unlock()

	entries := m.registry.Snapshot(role)
	// Validate all records and exact Park.Owned observations BEFORE deleting
	// any selected row: recovery must never create a window with neither a
	// selected route nor a verified park (§5.7).
	type protected struct {
		record routing.SelectedRoute
		park   routing.SelectedParkIdentity
	}
	plan := make([]protected, 0, len(entries))
	for _, entry := range entries {
		if entry.State == routing.SelectedRetiring {
			continue
		}
		if entry.Park == nil || entry.Park.State != routing.SelectedParkActive ||
			entry.Park.Owned == nil || *entry.Park.Owned != entry.Park.Desired {
			return fmt.Errorf("withdraw %s: record %s has no exact Active park", role, entry.Prefix)
		}
		present, err := m.routes.ObserveManagedPark(ctx, entry.Prefix, *entry.Park.Owned)
		if err != nil {
			return err
		}
		if !present {
			return fmt.Errorf("withdraw %s: the recorded park for %s is missing", role, entry.Prefix)
		}
		plan = append(plan, protected{record: entry, park: *entry.Park.Owned})
	}
	// Remove each exact selected identity.
	for _, item := range plan {
		if err := m.routes.RemoveSelectedRoute(ctx, item.record); err != nil {
			// Failure deleting any selected identity stops recovery before
			// the legacy publication withdrawal and before Quiesce (§7.3).
			return err
		}
	}
	// After all removals, verify every Park.Owned still exists.
	for _, item := range plan {
		present, err := m.routes.ObserveManagedPark(ctx, item.record.Prefix, item.park)
		if err != nil {
			return err
		}
		if !present {
			return fmt.Errorf("withdraw %s: the park for %s vanished during the withdrawal", role, item.record.Prefix)
		}
	}
	return nil
}

// ObserveRestoration proves the restored selected identity wins and retires
// the park exactly (§7.5). It returns parking.ErrRoutesStillParked while
// any entry still carries a park transaction.
func (m *SelectedRouteManager) ObserveRestoration(ctx context.Context, role string) error {
	if !m.routesResolved {
		return fmt.Errorf("this platform has no managed-park writer")
	}
	state := m.roleState(role)
	state.applyMu.Lock()
	defer state.applyMu.Unlock()

	entries := m.registry.Snapshot(role)
	for _, entry := range entries {
		if entry.Park == nil {
			continue
		}
		switch entry.Park.State {
		case routing.SelectedParkPending, routing.SelectedParkApplying:
			// Protection setup was interrupted: the next recovery retry
			// returns through ParkRegistered first (§7.5). Never clear or
			// skip them.
			return parking.ErrRoutesStillParked
		case routing.SelectedParkActive:
			// A not-yet-proven park stays; the role keeps recovering and a
			// later pass re-runs the proof (§7.5).
			if err := m.retireProvenPark(ctx, role, entry); err != nil && !errors.Is(err, errParkNotProven) {
				return err
			}
		case routing.SelectedParkRetiring:
			if err := m.resumeParkRetirement(ctx, role, entry.Prefix, *entry.Park); err != nil {
				return err
			}
		}
	}
	// ErrRoutesStillParked while any entry still carries a park transaction.
	for _, entry := range m.registry.Snapshot(role) {
		if entry.Park != nil {
			return parking.ErrRoutesStillParked
		}
	}
	return nil
}

// errParkNotProven marks a ParkActive record whose restoration is not yet
// proven; the park stays and the role keeps recovering.
var errParkNotProven = errors.New("parked restoration is not proven yet")

// errRestorationNotWinning is the typed §31.25 failure: the selected row
// does not beat the park under the effective-metric proof, so the park
// stays Active and the role stays frozen.
var errRestorationNotWinning = errors.New("restored selected route does not win over the park")

// selectedWinningProver is the Windows effective-metric proof surface
// (08D1 §31.25); platforms without it use the absolute metric comparison.
type selectedWinningProver interface {
	SelectedWinsOverPark(ctx context.Context, prefix netip.Prefix, selected routing.SelectedRouteIdentity, park routing.SelectedParkIdentity) (bool, error)
}

// retireProvenPark runs the exact unpark (§7.5): all seven conditions must
// hold before MarkParkRetiring, then RemoveManagedPark, then ClearPark.
func (m *SelectedRouteManager) retireProvenPark(ctx context.Context, role string, entry routing.SelectedRoute) error {
	prefix := entry.Prefix
	park := entry.Park
	if entry.State != routing.SelectedActive || entry.Owned == nil || *entry.Owned != entry.Desired {
		// The exact selected identity is not proven; a missing expected park
		// would then be an integrity failure (§7.5).
		return errParkNotProven
	}
	if park.Owned == nil || *park.Owned != park.Desired {
		return errParkNotProven
	}
	present, err := m.routes.ObserveManagedPark(ctx, prefix, *park.Owned)
	if err != nil {
		return err
	}
	if present {
		// No foreign same-prefix row may exist and the selected identity
		// must win: observe the full prefix rows once.
		rows, err := m.routes.SnapshotSelectedRoutes(ctx)
		if err != nil {
			return err
		}
		selectedPresent := false
		for _, row := range rows[prefix] {
			switch {
			case row.Kind == routing.SelectedKernelForeign:
				return fmt.Errorf("unpark %s: foreign row %s", prefix, row.Description)
			case row.Kind == routing.SelectedKernelPark && !row.Park.Equal(*park.Owned):
				return fmt.Errorf("unpark %s: unexpected park row %v", prefix, row.Park)
			case row.Kind == routing.SelectedKernelRoute && routing.SelectedRowMatchesIdentity(row, entry.Desired):
				selectedPresent = true
			}
		}
		if !selectedPresent {
			return errParkNotProven
		}
		// Condition 7 (§7.5) with the Windows effective-metric proof
		// (§31.25): selected route offset + interface metric must beat the
		// park's. A platform without the prover falls back to the absolute
		// Linux metric comparison.
		wins := entry.Desired.Metric < park.Owned.Metric
		if prover, ok := m.routes.(selectedWinningProver); ok {
			wins, err = prover.SelectedWinsOverPark(ctx, prefix, entry.Desired, *park.Owned)
			if err != nil {
				return err
			}
		}
		if !wins {
			// §31.25: keep ParkActive, keep the role frozen and report the
			// typed restoration-not-winning failure; never delete the park
			// to recover connectivity.
			return fmt.Errorf("unpark %s: %w (selected %d vs park %d)",
				prefix, errRestorationNotWinning, entry.Desired.Metric, park.Owned.Metric)
		}
	}
	// MarkParkRetiring + checkpoint before the unpark syscall (§7.5).
	if err := m.registry.MarkParkRetiring(role, prefix); err != nil {
		return err
	}
	if err := m.writeCheckpoint(role, m.routeGenerationLocked(role)); err != nil {
		return err
	}
	if err := m.runFailpoint("park.after_retiring_checkpoint", role, prefix); err != nil {
		return err
	}
	if err := m.routes.RemoveManagedPark(ctx, role, prefix, *park); err != nil {
		return err
	}
	if err := m.runFailpoint("park.after_kernel_delete", role, prefix); err != nil {
		return err
	}
	// The exact selected identity must remain; the persisted park must be
	// absent before ownership is forgotten (§7.5).
	after, err := m.routes.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return err
	}
	selectedPresent := false
	for _, row := range after[prefix] {
		if row.Kind == routing.SelectedKernelRoute && routing.SelectedRowMatchesIdentity(row, entry.Desired) {
			selectedPresent = true
		}
		if row.Kind == routing.SelectedKernelPark && row.Park.Equal(*park.Owned) {
			return fmt.Errorf("unpark %s: the persisted park identity is still present after the delete", prefix)
		}
	}
	if !selectedPresent {
		return fmt.Errorf("unpark %s: the exact selected identity vanished during the unpark", prefix)
	}
	if err := m.registry.ClearPark(role, prefix); err != nil {
		return err
	}
	return m.writeCheckpoint(role, m.routeGenerationLocked(role))
}

// BypassHandoverIntent is one protected catch-all prefix carried across a
// default-route owner switch (PC8B §2.2, 2026-11-17 post-X1 audit).
type BypassHandoverIntent struct {
	Prefix                netip.Prefix
	Source                routing.SelectedRouteSource
	SourceIdentity        routing.SelectedRouteIdentity
	ExpectedPark          routing.SelectedParkIdentity
	TargetIdentity        routing.SelectedRouteIdentity
	RestoreIdentity       routing.SelectedRouteIdentity
	RestoreToadGeneration uint64
}

func committedOwnerRestoreIdentity(intent BypassHandoverIntent) routing.SelectedRouteIdentity {
	if intent.RestoreIdentity != (routing.SelectedRouteIdentity{}) {
		return intent.RestoreIdentity
	}
	return intent.SourceIdentity
}

// PrepareBypassHandover captures exact source, park and target identities
// before any route mutation. A missing source ownership proof fails closed.
func (m *SelectedRouteManager) PrepareBypassHandover(
	ctx context.Context,
	sourceRole string,
	targetRole string,
) ([]BypassHandoverIntent, error) {
	if !m.routesResolved {
		return nil, fmt.Errorf("this platform has no selected-route writer")
	}
	if sourceRole == "" || targetRole == "" || sourceRole == targetRole {
		return nil, fmt.Errorf("the bypass handover needs distinct source and target roles")
	}
	sourceEntries := m.registry.Snapshot(sourceRole)
	targetRuntime, ok := m.roleRuntime(targetRole)
	if !ok || targetRuntime.Toad.IfIndex <= 0 {
		return nil, fmt.Errorf("bypass target %q has no managed interface", targetRole)
	}
	out := make([]BypassHandoverIntent, 0, len(sourceEntries))
	for _, entry := range sourceEntries {
		if entry.Zone != config.BypassList || entry.State == routing.SelectedRetiring {
			continue
		}
		if entry.State != routing.SelectedActive || entry.Owned == nil {
			return nil, fmt.Errorf("source bypass prefix %s has no active exact route ownership", entry.Prefix)
		}
		parkIdentity, err := m.routes.NormalizeManagedPark(ctx, entry.Prefix)
		if err != nil {
			return nil, fmt.Errorf("normalize source park for %s: %w", entry.Prefix, err)
		}
		if entry.Park != nil {
			if entry.Park.State != routing.SelectedParkActive || entry.Park.Owned == nil || !entry.Park.Owned.Equal(entry.Park.Desired) {
				return nil, fmt.Errorf("source bypass prefix %s has an incomplete existing park transaction", entry.Prefix)
			}
			parkIdentity = *entry.Park.Owned
		}
		targetIdentity, err := m.routes.NormalizeSelectedRoute(ctx, routing.SelectedRouteDesired{
			Role: targetRole, Prefix: entry.Prefix, IfIndex: targetRuntime.Toad.IfIndex,
		})
		if err != nil {
			return nil, fmt.Errorf("normalize target route for %s on %q: %w", entry.Prefix, targetRole, err)
		}
		if *entry.Owned == targetIdentity {
			return nil, fmt.Errorf("source and target route identities for %s are indistinguishable", entry.Prefix)
		}
		out = append(out, BypassHandoverIntent{
			Prefix: entry.Prefix, Source: entry.Source, SourceIdentity: *entry.Owned,
			ExpectedPark: parkIdentity, TargetIdentity: targetIdentity,
		})
	}
	return out, nil
}

// PrepareBypassDirectHandover captures the source identities and exact parks
// for a protected owner-to-direct drain. Direct has no target role or route;
// the source activation fences the durable journal instead.
func (m *SelectedRouteManager) PrepareBypassDirectHandover(
	ctx context.Context,
	sourceRole string,
) ([]BypassHandoverIntent, error) {
	if !m.routesResolved {
		return nil, fmt.Errorf("this platform has no selected-route writer")
	}
	if sourceRole == "" {
		return nil, fmt.Errorf("the direct bypass drain needs an explicit source role")
	}
	if _, ok := m.roleRuntime(sourceRole); !ok {
		return nil, fmt.Errorf("bypass source %q is not configured in the product state", sourceRole)
	}
	out := make([]BypassHandoverIntent, 0)
	for _, entry := range m.registry.Snapshot(sourceRole) {
		if entry.Zone != config.BypassList || entry.State == routing.SelectedRetiring {
			continue
		}
		if entry.State != routing.SelectedActive || entry.Owned == nil || *entry.Owned != entry.Desired {
			return nil, fmt.Errorf("source bypass prefix %s has no active exact route ownership", entry.Prefix)
		}
		parkIdentity, err := m.routes.NormalizeManagedPark(ctx, entry.Prefix)
		if err != nil {
			return nil, fmt.Errorf("normalize source park for %s: %w", entry.Prefix, err)
		}
		if entry.Park != nil {
			if entry.Park.State != routing.SelectedParkActive || entry.Park.Owned == nil ||
				!entry.Park.Owned.Equal(entry.Park.Desired) {
				return nil, fmt.Errorf("source bypass prefix %s has an incomplete existing park transaction", entry.Prefix)
			}
			parkIdentity = *entry.Park.Owned
		}
		out = append(out, BypassHandoverIntent{
			Prefix: entry.Prefix, Source: entry.Source, SourceIdentity: *entry.Owned,
			ExpectedPark: parkIdentity,
		})
	}
	return out, nil
}

// PrepareCommittedOwnerRestoreIntents rebuilds the exact source identities
// from a restored selected-route checkpoint. It does not declare a direct
// drain or grant any route-write permit.
func (m *SelectedRouteManager) PrepareCommittedOwnerRestoreIntents(
	ctx context.Context,
	sourceRole string,
) ([]BypassHandoverIntent, error) {
	if !m.routesResolved || m.routes == nil {
		return nil, fmt.Errorf("committed-owner restoration has no selected-route writer")
	}
	if sourceRole == "" || m.roleRuntime == nil {
		return nil, fmt.Errorf("committed-owner restoration needs a configured source role")
	}
	runtime, ok := m.roleRuntime(sourceRole)
	if !ok || runtime.Toad.IfIndex <= 0 || runtime.ToadGeneration == 0 {
		return nil, fmt.Errorf("committed-owner source %q has no managed interface", sourceRole)
	}
	entries := m.registry.Snapshot(sourceRole)
	requiresRebind := false
	for _, entry := range entries {
		if entry.Zone != config.BypassList {
			continue
		}
		if entry.ToadGeneration != runtime.ToadGeneration || entry.Desired.IfIndex != runtime.Toad.IfIndex ||
			(entry.Owned != nil && entry.Owned.IfIndex != runtime.Toad.IfIndex) {
			requiresRebind = true
		}
	}
	intents := make([]BypassHandoverIntent, 0, len(entries))
	for _, entry := range entries {
		if entry.Zone != config.BypassList {
			continue
		}
		if entry.State == routing.SelectedRetiring {
			return nil, fmt.Errorf("checkpointed source bypass prefix %s is already retiring", entry.Prefix)
		}
		sourceIdentity := entry.Desired
		if entry.Owned != nil {
			if *entry.Owned != entry.Desired {
				return nil, fmt.Errorf("checkpointed source bypass prefix %s has conflicting desired and owned identities", entry.Prefix)
			}
			sourceIdentity = *entry.Owned
		} else if entry.State != routing.SelectedApplying {
			return nil, fmt.Errorf("checkpointed source bypass prefix %s has no exact route identity", entry.Prefix)
		}
		if err := sourceIdentity.Validate(entry.Prefix); err != nil {
			return nil, fmt.Errorf("checkpointed source route for %s: %w", entry.Prefix, err)
		}
		restoreIdentity := routing.SelectedRouteIdentity{}
		restoreToadGeneration := uint64(0)
		if requiresRebind {
			normalized, err := m.routes.NormalizeSelectedRoute(ctx, routing.SelectedRouteDesired{
				Role: sourceRole, Prefix: entry.Prefix, IfIndex: runtime.Toad.IfIndex,
			})
			if err != nil {
				return nil, fmt.Errorf("normalize current committed-owner restore identity for %s: %w", entry.Prefix, err)
			}
			restoreIdentity = normalized
			restoreToadGeneration = runtime.ToadGeneration
		}
		var parkIdentity routing.SelectedParkIdentity
		var err error
		if entry.Park != nil && entry.Park.Desired != (routing.SelectedParkIdentity{}) {
			parkIdentity = entry.Park.Desired
		} else {
			parkIdentity, err = m.routes.NormalizeManagedPark(ctx, entry.Prefix)
			if err != nil {
				return nil, fmt.Errorf("normalize committed-owner park for %s: %w", entry.Prefix, err)
			}
		}
		if entry.Park != nil {
			if entry.Park.Owned != nil && *entry.Park.Owned != parkIdentity {
				return nil, fmt.Errorf("checkpointed source park for %s has conflicting desired and owned identities", entry.Prefix)
			}
		}
		if err := parkIdentity.Validate(entry.Prefix); err != nil {
			return nil, fmt.Errorf("checkpointed source park for %s: %w", entry.Prefix, err)
		}
		intents = append(intents, BypassHandoverIntent{
			Prefix: entry.Prefix, Source: entry.Source, SourceIdentity: sourceIdentity,
			ExpectedPark: parkIdentity, RestoreIdentity: restoreIdentity,
			RestoreToadGeneration: restoreToadGeneration,
		})
	}
	if len(intents) == 0 {
		return nil, fmt.Errorf("checkpoint-only committed-owner recovery has no exact bypass entries")
	}
	return intents, nil
}

// BeginCommittedOwnerRestoreJournal durably fences checkpoint-derived source
// identities without representing them as a source-to-direct transition.
func (m *SelectedRouteManager) BeginCommittedOwnerRestoreJournal(
	sourceRole string,
	intents []BypassHandoverIntent,
) (string, bool, error) {
	if sourceRole == "" || len(intents) == 0 {
		return "", false, fmt.Errorf("committed-owner restoration needs an exact source route set")
	}
	dir, err := m.handoverJournalDir()
	if err != nil {
		return "", false, err
	}
	if _, exists, err := ReadProfileSwitchJournal(dir); err != nil {
		return "", false, err
	} else if exists {
		return "", false, fmt.Errorf("another durable operation already owns the profile-switch journal")
	}
	fence, ok := m.activationFenceFor(sourceRole)
	if !ok || fence.ActivationID == "" || fence.ModeGeneration == 0 {
		return "", false, fmt.Errorf("committed-owner source %q has no active route activation", sourceRole)
	}
	if m.roleRuntime == nil {
		return "", false, fmt.Errorf("committed-owner source-role runtime is unavailable")
	}
	sourceRuntime, ok := m.roleRuntime(sourceRole)
	if !ok || !sourceRuntime.Publication.Published || sourceRuntime.Publication.Zone == "" {
		return "", false, fmt.Errorf("committed-owner source %q has no verified zone publication", sourceRole)
	}
	if m.owner == nil {
		return "", false, fmt.Errorf("committed-owner restoration has no policy owner")
	}
	m.owner.mu.Lock()
	transition := m.owner.bypassTransition
	m.owner.mu.Unlock()
	if !transition.Active || transition.From != sourceRole || transition.To != sourceRole ||
		transition.ActivationID != fence.ActivationID {
		return "", false, fmt.Errorf("checkpoint-derived restoration has no matching source-to-source policy fence")
	}
	entries := make([]BypassHandoverJournalEntry, 0, len(intents))
	restoreRebind := false
	for _, intent := range intents {
		if !routing.IsHostPrefix(intent.Prefix) || intent.TargetIdentity != (routing.SelectedRouteIdentity{}) {
			return "", false, fmt.Errorf("checkpoint-derived restoration for %s has an invalid source-only identity", intent.Prefix)
		}
		if err := intent.SourceIdentity.Validate(intent.Prefix); err != nil {
			return "", false, err
		}
		if err := intent.ExpectedPark.Validate(intent.Prefix); err != nil {
			return "", false, err
		}
		if intent.RestoreIdentity != (routing.SelectedRouteIdentity{}) {
			if intent.RestoreToadGeneration == 0 || intent.RestoreIdentity.IfIndex != sourceRuntime.Toad.IfIndex ||
				intent.RestoreToadGeneration != sourceRuntime.ToadGeneration {
				return "", false, fmt.Errorf("checkpoint-derived restore identity for %s does not match the current Toad runtime", intent.Prefix)
			}
			if err := intent.RestoreIdentity.Validate(intent.Prefix); err != nil {
				return "", false, err
			}
			restoreRebind = true
		} else if intent.RestoreToadGeneration != 0 {
			return "", false, fmt.Errorf("checkpoint-derived restore generation for %s has no identity", intent.Prefix)
		}
		entries = append(entries, BypassHandoverJournalEntry{
			Prefix: intent.Prefix, Source: intent.Source, SourceIdentity: intent.SourceIdentity,
			ExpectedPark: intent.ExpectedPark, RestoreIdentity: intent.RestoreIdentity,
			RestoreToadGeneration: intent.RestoreToadGeneration,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Prefix.Compare(entries[j].Prefix) < 0 })
	for i := 1; i < len(entries); i++ {
		if entries[i-1].Prefix == entries[i].Prefix {
			return "", false, fmt.Errorf("checkpoint-derived restoration repeats prefix %s", entries[i].Prefix)
		}
	}
	id, err := NewProfileSwitchID()
	if err != nil {
		return "", false, fmt.Errorf("create committed-owner restoration id: %w", err)
	}
	journalSchema := 0
	if restoreRebind {
		journalSchema = ProfileSwitchJournalRestoreRebindSchema
	}
	journal := ProfileSwitchJournal{
		Schema: journalSchema, Operation: BypassModeOperation, Phase: ProfileSwitchBypassInProgress, ID: id,
		FromDefault: sourceRole, ToDefault: sourceRole,
		BypassHandover: &BypassHandoverJournal{
			SourceRole: sourceRole, TargetKind: routing.HandoverTargetRestoreCommittedOwner,
			ActivationID: fence.ActivationID, ModeGeneration: fence.ModeGeneration,
			Zone: config.BypassList, SourceZone: sourceRuntime.Publication.Zone,
			PermitRevision: 1, RecoveryAction: routing.HandoverRecoveryRestoreCommittedOwner,
			RecoveryPhase: BypassHandoverRecoveryPhaseSourceRestorePending, Entries: entries,
		},
	}
	if err := WriteProfileSwitchJournal(dir, journal); err != nil {
		return "", false, fmt.Errorf("persist checkpoint-derived committed-owner restoration: %w", err)
	}
	m.owner.mu.Lock()
	if !m.owner.bypassTransition.Active || m.owner.bypassTransition.From != sourceRole ||
		m.owner.bypassTransition.To != sourceRole || m.owner.bypassTransition.ActivationID != fence.ActivationID {
		m.owner.mu.Unlock()
		return "", false, fmt.Errorf("source-to-source policy fence changed while restoration was persisted")
	}
	m.owner.bypassTransition.OperationID = id
	m.owner.mu.Unlock()
	if err := m.armBypassHandoverFences(journal); err != nil {
		return "", false, fmt.Errorf("arm checkpoint-derived committed-owner writer fences: %w", err)
	}
	return id, true, nil
}

// BeginBypassHandoverJournal durably records the complete transfer set before
// any source park or route mutation. Existing profile-switch journals are
// extended in place; a direct bypass operation gets its own operation record.
// The returned bool reports that this method created a standalone bypass
// journal which the direct caller must remove after a proven completion.
func (m *SelectedRouteManager) BeginBypassHandoverJournal(sourceRole, targetRole string, intents []BypassHandoverIntent) (string, bool, error) {
	if len(intents) == 0 {
		return "", false, fmt.Errorf("cannot create an empty bypass handover journal")
	}
	directTarget := targetRole == config.BypassDirect
	targetKind := routing.HandoverTargetRole
	journalTargetRole := targetRole
	fenceRole := targetRole
	if directTarget {
		targetKind = routing.HandoverTargetDirect
		journalTargetRole = ""
		fenceRole = sourceRole
	}
	dir, err := m.handoverJournalDir()
	if err != nil {
		return "", false, err
	}
	fence, ok := m.activationFenceFor(fenceRole)
	if !ok || fence.ActivationID == "" || fence.ModeGeneration == 0 {
		return "", false, fmt.Errorf("bypass handover role %q has no active route activation", fenceRole)
	}
	if m.roleRuntime == nil {
		return "", false, fmt.Errorf("bypass handover source-role runtime is unavailable")
	}
	sourceRuntime, sourceReady := m.roleRuntime(sourceRole)
	// The product snapshot keeps the configured zone identity after a
	// publication is withdrawn. A direct drain has no role target to receive
	// traffic, so it may rely on that identity plus the exact selected-route
	// journal even when the source peer is recovering. Role-to-role handovers
	// still require the live source publication below.
	if !sourceReady || sourceRuntime.Publication.Zone == "" ||
		(!sourceRuntime.Publication.Published && !directTarget) {
		return "", false, fmt.Errorf("bypass handover source role %q has no verified zone publication", sourceRole)
	}
	bindTransition := func(operationID string) error {
		if m.owner == nil {
			return fmt.Errorf("bypass handover owner is unavailable")
		}
		m.owner.mu.Lock()
		defer m.owner.mu.Unlock()
		transition := &m.owner.bypassTransition
		if !transition.Active || transition.From != sourceRole || transition.To != targetRole {
			return fmt.Errorf("bypass handover journal does not match the active owner transition")
		}
		transition.OperationID = operationID
		transition.ActivationID = fence.ActivationID
		return nil
	}

	entries := make([]BypassHandoverJournalEntry, 0, len(intents))
	for _, intent := range intents {
		if directTarget && intent.TargetIdentity != (routing.SelectedRouteIdentity{}) {
			return "", false, fmt.Errorf("direct handover prefix %s unexpectedly has a target route", intent.Prefix)
		}
		entries = append(entries, BypassHandoverJournalEntry{
			Prefix: intent.Prefix, Source: intent.Source, SourceIdentity: intent.SourceIdentity,
			ExpectedPark: intent.ExpectedPark, TargetIdentity: intent.TargetIdentity,
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Prefix.Compare(entries[j].Prefix) < 0 })
	handover := &BypassHandoverJournal{
		SourceRole: sourceRole, TargetKind: targetKind, TargetRole: journalTargetRole,
		ActivationID: fence.ActivationID, ModeGeneration: fence.ModeGeneration,
		Zone: config.BypassList, SourceZone: sourceRuntime.Publication.Zone,
		PermitRevision: 1, Entries: entries,
	}

	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return "", false, err
	}
	standalone := false
	if !exists {
		id, err := NewProfileSwitchID()
		if err != nil {
			return "", false, fmt.Errorf("create bypass handover operation id: %w", err)
		}
		journal = ProfileSwitchJournal{
			Operation: BypassModeOperation, Phase: ProfileSwitchBypassInProgress, ID: id,
			FromDefault: sourceRole, ToDefault: targetRole, BypassHandover: handover,
		}
		standalone = true
	} else {
		operation := journal.Operation
		if operation == "" && journal.Schema == 1 {
			operation = ProfileSwitchOperation
		}
		if operation != ProfileSwitchOperation && operation != BypassModeOperation {
			return "", false, fmt.Errorf("journal operation %q cannot own a bypass handover", operation)
		}
		if journal.FromDefault != sourceRole || journal.ToDefault != targetRole {
			return "", false, fmt.Errorf("existing journal defaults do not match bypass handover %q to %q", sourceRole, targetRole)
		}
		if journal.BypassHandover != nil {
			if !sameBypassHandoverIntent(journal.BypassHandover, handover) {
				return "", false, fmt.Errorf("an incompatible bypass handover is already journaled")
			}
			if err := bindTransition(journal.ID); err != nil {
				return "", false, err
			}
			if err := m.armBypassHandoverFences(journal); err != nil {
				return "", false, err
			}
			return journal.ID, false, nil
		}
		journal.Operation = operation
		journal.BypassHandover = handover
	}
	if err := WriteProfileSwitchJournal(dir, journal); err != nil {
		return "", false, err
	}
	if err := bindTransition(journal.ID); err != nil {
		return "", false, err
	}
	if err := m.armBypassHandoverFences(journal); err != nil {
		return "", false, err
	}
	return journal.ID, standalone, nil
}

func handoverFenceAuthorization(journal ProfileSwitchJournal, entry BypassHandoverJournalEntry) routing.HandoverParkAuthorization {
	handover := journal.BypassHandover
	return routing.HandoverParkAuthorization{
		OperationID: journal.ID, ActivationID: handover.ActivationID,
		ModeGeneration: handover.ModeGeneration, Zone: handover.Zone, SourceZone: handover.SourceZone,
		RecoveryAction: handover.RecoveryAction, PermitRevision: handover.PermitRevision,
		Prefix: entry.Prefix, LookupDestination: entry.Prefix.Addr(),
		SourceRole: handover.SourceRole, TargetKind: handover.TargetKind, TargetRole: handover.TargetRole,
		SourceIdentity: entry.SourceIdentity, ParkIdentity: entry.ExpectedPark,
		TargetIdentity: entry.TargetIdentity, RestoreIdentity: entry.RestoreIdentity,
		RestoreToadGeneration: entry.RestoreToadGeneration, SourceRouteAbsent: entry.SourceRouteAbsent,
		SourceRouteConfirmed:           entry.SourceRouteConfirmed,
		ParkRemovalAfterRestorePending: entry.ParkRemovalAfterRestorePending,
		RollbackPending:                entry.RollbackPending,
	}
}

func (m *SelectedRouteManager) validateBypassHandoverMarkerBinding(handover *BypassHandoverJournal, activationRole string) error {
	if handover == nil || handover.SourceRole == "" || handover.Zone != config.BypassList ||
		handover.SourceZone == "" || handover.ModeGeneration == 0 || handover.PermitRevision == 0 {
		return fmt.Errorf("the bypass handover has incomplete role/zone/mode binding")
	}
	if m.managedRoleCheck == nil || !m.managedRoleCheck(handover.SourceRole) {
		return fmt.Errorf("the bypass handover source role %q is not marker-managed", handover.SourceRole)
	}
	fence, ok := m.activationFenceFor(activationRole)
	if !ok || fence.ActivationID != handover.ActivationID || fence.ModeGeneration != handover.ModeGeneration {
		return fmt.Errorf("the bypass handover activation or mode generation changed for %q", activationRole)
	}
	return nil
}

func (m *SelectedRouteManager) validateBypassHandoverBinding(handover *BypassHandoverJournal, activationRole string) error {
	if err := m.validateBypassHandoverMarkerBinding(handover, activationRole); err != nil {
		return err
	}
	if m.roleRuntime == nil {
		return fmt.Errorf("the bypass handover source-role runtime is unavailable")
	}
	source, ok := m.roleRuntime(handover.SourceRole)
	// Keep the direct-drain exception narrow at replay time as well: the
	// configured source zone and marker/activation fence must still match, and
	// no unpublished source can authorize a handover to another role.
	if !ok || source.Publication.Zone != handover.SourceZone ||
		(!source.Publication.Published && handover.TargetKind != routing.HandoverTargetDirect) {
		return fmt.Errorf("the bypass handover source role %q no longer has its verified zone publication", handover.SourceRole)
	}
	return nil
}

func (m *SelectedRouteManager) armBypassHandoverFences(journal ProfileSwitchJournal) error {
	if journal.BypassHandover == nil {
		return nil
	}
	fenceRole := journal.BypassHandover.TargetRole
	if journal.BypassHandover.TargetKind.IsSourceOnly() {
		fenceRole = journal.BypassHandover.SourceRole
	}
	if err := m.validateBypassHandoverMarkerBinding(journal.BypassHandover, fenceRole); err != nil {
		return err
	}
	manager, ok := m.routes.(platform.SelectedRouteHandoverManager)
	if !ok {
		return fmt.Errorf("platform does not support durable selected-route handover fences")
	}
	for _, entry := range journal.BypassHandover.Entries {
		if err := manager.ArmSelectedRouteHandoverFence(context.Background(), handoverFenceAuthorization(journal, entry)); err != nil {
			return fmt.Errorf("arm selected-route handover fence for %s: %w", entry.Prefix, err)
		}
	}
	return nil
}

func (m *SelectedRouteManager) ArmBypassHandoverFences(journal ProfileSwitchJournal) error {
	return m.armBypassHandoverFences(journal)
}

func (m *SelectedRouteManager) PrepareCommittedOwnerRouteRestore(ctx context.Context, strictOwner string) (ProfileSwitchJournal, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return ProfileSwitchJournal{}, err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return ProfileSwitchJournal{}, err
	}
	if !exists || journal.BypassHandover == nil || !journal.BypassHandover.TargetKind.IsSourceOnly() {
		return ProfileSwitchJournal{}, fmt.Errorf("the committed-owner route restore has no source-only journal")
	}
	handover := journal.BypassHandover
	if strictOwner == "" {
		strictOwner = handover.SourceRole
	}
	expectedTo := config.BypassDirect
	if handover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
		expectedTo = handover.SourceRole
	}
	if strictOwner != handover.SourceRole || journal.FromDefault != handover.SourceRole || journal.ToDefault != expectedTo {
		return ProfileSwitchJournal{}, fmt.Errorf("the committed-owner route restore does not match the strict source policy")
	}
	if journal.Phase == ProfileSwitchBypassCommitted || journal.Phase == ProfileSwitchDesiredCommitted {
		return ProfileSwitchJournal{}, fmt.Errorf("the journal proves direct was committed; source-owner restoration is forbidden")
	}
	if journal.Operation == ProfileSwitchOperation {
		if !journal.PreviousDesired.Roles[handover.SourceRole] || desiredStateAllOff(journal.PreviousDesired) {
			return ProfileSwitchJournal{}, fmt.Errorf("the previous desired state does not prove source role %q was active", handover.SourceRole)
		}
	} else if journal.Operation != BypassModeOperation {
		return ProfileSwitchJournal{}, fmt.Errorf("journal operation %q cannot restore the committed owner", journal.Operation)
	}
	if handover.RecoveryAction != "" {
		if handover.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner ||
			handover.RecoveryPhase != BypassHandoverRecoveryPhaseSourceRestorePending {
			return ProfileSwitchJournal{}, fmt.Errorf("the source-only journal has a conflicting recovery action")
		}
		changed, err := m.refreshCommittedOwnerRestoreIdentities(ctx, journal)
		if err != nil {
			return ProfileSwitchJournal{}, err
		}
		if changed {
			if handover.PermitRevision == ^uint64(0) {
				return ProfileSwitchJournal{}, fmt.Errorf("the bypass handover writer revision is exhausted")
			}
			handover.PermitRevision++
			if err := WriteProfileSwitchJournal(dir, journal); err != nil {
				return ProfileSwitchJournal{}, fmt.Errorf("persist refreshed committed-owner restore identity before upgrading writer fences: %w", err)
			}
		}
		if err := m.armBypassHandoverFences(journal); err != nil {
			return ProfileSwitchJournal{}, err
		}
		return journal, nil
	}
	if handover.Outcome == BypassHandoverOutcomeDrainedAllOff {
		return ProfileSwitchJournal{}, fmt.Errorf("the all-off drain cannot restore a source owner")
	}
	if handover.PermitRevision == ^uint64(0) {
		return ProfileSwitchJournal{}, fmt.Errorf("the bypass handover writer revision is exhausted")
	}
	handover.RecoveryAction = routing.HandoverRecoveryRestoreCommittedOwner
	handover.RecoveryPhase = BypassHandoverRecoveryPhaseSourceRestorePending
	handover.PermitRevision++
	if _, err := m.refreshCommittedOwnerRestoreIdentities(ctx, journal); err != nil {
		return ProfileSwitchJournal{}, err
	}
	if handover.TargetKind == routing.HandoverTargetDirect {
		for i := range handover.Entries {
			entry := &handover.Entries[i]
			entry.DirectDrainProof = &BypassHandoverDirectDrainProof{
				ParkConfirmed: entry.ParkConfirmed, SourceRouteAbsent: entry.SourceRouteAbsent,
				TargetRouteConfirmed: entry.TargetRouteConfirmed, ParkRemoved: entry.ParkRemoved,
			}
		}
	}
	if err := WriteProfileSwitchJournal(dir, journal); err != nil {
		return ProfileSwitchJournal{}, fmt.Errorf("persist committed-owner route restore before upgrading writer fences: %w", err)
	}
	if err := m.armBypassHandoverFences(journal); err != nil {
		return ProfileSwitchJournal{}, fmt.Errorf("upgrade committed-owner writer fences: %w", err)
	}
	return journal, nil
}

func (m *SelectedRouteManager) refreshCommittedOwnerRestoreIdentities(ctx context.Context, journal ProfileSwitchJournal) (bool, error) {
	if journal.BypassHandover == nil || journal.BypassHandover.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner {
		return false, fmt.Errorf("cannot refresh restore identity outside committed-owner recovery")
	}
	handover := journal.BypassHandover
	if m.roleRuntime == nil {
		return false, fmt.Errorf("committed-owner source-role runtime is unavailable")
	}
	runtime, ok := m.roleRuntime(handover.SourceRole)
	if !ok || runtime.Toad.IfIndex <= 0 || runtime.ToadGeneration == 0 {
		return false, fmt.Errorf("committed-owner source %q has no current Toad identity", handover.SourceRole)
	}
	rebind := false
	for _, entry := range handover.Entries {
		if entry.RestoreIdentity != (routing.SelectedRouteIdentity{}) {
			rebind = true
		}
		if entry.SourceIdentity.IfIndex != runtime.Toad.IfIndex {
			rebind = true
		}
		if checkpoint, exists := m.registryEntry(handover.SourceRole, entry.Prefix); !exists ||
			checkpoint.ToadGeneration != runtime.ToadGeneration {
			rebind = true
		}
	}
	if !rebind {
		return false, nil
	}
	changed := journal.Schema != ProfileSwitchJournalRestoreRebindSchema
	for i := range handover.Entries {
		entry := &handover.Entries[i]
		if entry.RestoreIdentity != (routing.SelectedRouteIdentity{}) &&
			entry.RestoreToadGeneration == runtime.ToadGeneration &&
			entry.RestoreIdentity.IfIndex == runtime.Toad.IfIndex {
			continue
		}
		restored, err := m.routes.NormalizeSelectedRoute(ctx, routing.SelectedRouteDesired{
			Role: handover.SourceRole, Prefix: entry.Prefix, IfIndex: runtime.Toad.IfIndex,
		})
		if err != nil {
			return false, fmt.Errorf("normalize current committed-owner restore identity for %s: %w", entry.Prefix, err)
		}
		if entry.RestoreIdentity != restored || entry.RestoreToadGeneration != runtime.ToadGeneration {
			entry.RestoreIdentity = restored
			entry.RestoreToadGeneration = runtime.ToadGeneration
			changed = true
		}
	}
	if changed {
		journal.Schema = ProfileSwitchJournalRestoreRebindSchema
	}
	return changed, nil
}

func (m *SelectedRouteManager) ReleaseBypassHandoverFences(operationID string) error {
	manager, ok := m.routes.(platform.SelectedRouteHandoverManager)
	if !ok {
		return nil
	}
	return manager.ReleaseSelectedRouteHandoverFence(context.Background(), operationID)
}

func sameBypassHandoverIntent(left, right *BypassHandoverJournal) bool {
	if left == nil || right == nil {
		return false
	}
	leftTargetKind, rightTargetKind := left.TargetKind, right.TargetKind
	if leftTargetKind == "" {
		leftTargetKind = routing.HandoverTargetRole
	}
	if rightTargetKind == "" {
		rightTargetKind = routing.HandoverTargetRole
	}
	if left.SourceRole != right.SourceRole ||
		leftTargetKind != rightTargetKind || left.TargetRole != right.TargetRole || left.ActivationID != right.ActivationID ||
		left.ModeGeneration != right.ModeGeneration || left.Zone != right.Zone || left.SourceZone != right.SourceZone ||
		left.PermitRevision != right.PermitRevision || left.RecoveryAction != right.RecoveryAction ||
		len(left.Entries) != len(right.Entries) {
		return false
	}
	for i := range left.Entries {
		if left.Entries[i].Prefix != right.Entries[i].Prefix ||
			left.Entries[i].Source != right.Entries[i].Source ||
			left.Entries[i].SourceIdentity != right.Entries[i].SourceIdentity ||
			left.Entries[i].ExpectedPark != right.Entries[i].ExpectedPark ||
			left.Entries[i].TargetIdentity != right.Entries[i].TargetIdentity {
			return false
		}
	}
	return true
}

// BypassHandoverIntentsFromJournal reconstructs a replay from durable route
// identities and the source kind captured before any checkpoint may be retired.
func (m *SelectedRouteManager) BypassHandoverIntentsFromJournal() ([]BypassHandoverIntent, string, string, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return nil, "", "", err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return nil, "", "", err
	}
	if !exists || journal.BypassHandover == nil {
		return nil, "", "", fmt.Errorf("the durable bypass handover journal is missing")
	}
	handover := journal.BypassHandover
	intents := make([]BypassHandoverIntent, 0, len(handover.Entries))
	for _, entry := range handover.Entries {
		source := entry.Source
		if source != routing.SelectedDNS && source != routing.SelectedStatic {
			return nil, "", "", fmt.Errorf("handover source kind for %s is absent from the durable journal", entry.Prefix)
		}
		if record, ok := m.registryEntry(handover.SourceRole, entry.Prefix); ok {
			if record.Source != source {
				return nil, "", "", fmt.Errorf("source metadata for %s conflicts with the durable handover", entry.Prefix)
			}
		} else if handover.TargetRole != "" {
			if record, ok := m.registryEntry(handover.TargetRole, entry.Prefix); ok {
				if record.Source != source {
					return nil, "", "", fmt.Errorf("target checkpoint metadata for %s conflicts with the durable handover", entry.Prefix)
				}
			}
		}
		intents = append(intents, BypassHandoverIntent{
			Prefix: entry.Prefix, Source: source, SourceIdentity: entry.SourceIdentity,
			ExpectedPark: entry.ExpectedPark, TargetIdentity: entry.TargetIdentity,
			RestoreIdentity: entry.RestoreIdentity, RestoreToadGeneration: entry.RestoreToadGeneration,
		})
	}
	target := handover.TargetRole
	if handover.TargetKind == routing.HandoverTargetDirect {
		target = config.BypassDirect
	} else if handover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
		target = handover.SourceRole
	}
	return intents, handover.SourceRole, target, nil
}

func (m *SelectedRouteManager) BypassHandoverRollbackPending() (bool, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return false, err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return false, err
	}
	if !exists || journal.BypassHandover == nil {
		return false, nil
	}
	for _, entry := range journal.BypassHandover.Entries {
		if entry.RollbackPending {
			return true, nil
		}
	}
	return false, nil
}

// VerifyBypassHandoverFinalProof re-reads every exact source/target/park row
// before the policy owner retires the durable handover journal or releases its
// writer fences.
func (m *SelectedRouteManager) VerifyBypassHandoverFinalProof(ctx context.Context) error {
	intents, _, _, err := m.BypassHandoverIntentsFromJournal()
	if err != nil {
		return err
	}
	dir, err := m.handoverJournalDir()
	if err != nil {
		return err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return err
	}
	if !exists || journal.BypassHandover == nil || !journal.BypassHandover.Complete() {
		return fmt.Errorf("the bypass handover has no durable completion proof")
	}
	var sourceExpected, targetExpected bool
	switch {
	case journal.BypassHandover.Outcome == BypassHandoverOutcomeDrainedAllOff ||
		journal.BypassHandover.Outcome == BypassHandoverOutcomeDirectDrained:
	case journal.BypassHandover.SourceRestored():
		sourceExpected = true
	case journal.BypassHandover.TargetComplete():
		targetExpected = true
	default:
		return fmt.Errorf("the bypass handover outcome is not recognized")
	}
	for _, intent := range intents {
		if err := m.proveBypassHandoverRows(ctx, intent, sourceExpected, targetExpected, 0); err != nil {
			return fmt.Errorf("fresh final route proof for %s: %w", intent.Prefix, err)
		}
	}
	return nil
}

func (m *SelectedRouteManager) observeBypassHandoverRows(ctx context.Context, intent BypassHandoverIntent) (sourcePresent, targetPresent, parkPresent bool, err error) {
	snapshot, err := m.routes.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return false, false, false, fmt.Errorf("snapshot handover rows for %s: %w", intent.Prefix, err)
	}
	return classifyBypassHandoverRows(snapshot, intent)
}

func classifyBypassHandoverRows(
	snapshot map[netip.Prefix][]routing.SelectedKernelRow,
	intent BypassHandoverIntent,
) (sourcePresent, targetPresent, parkPresent bool, err error) {
	var sourceCount, targetCount, parkCount int
	sourceRouteIdentity := committedOwnerRestoreIdentity(intent)
	for _, row := range snapshot[intent.Prefix] {
		switch row.Kind {
		case routing.SelectedKernelForeign:
			return false, false, false, fmt.Errorf("handover prefix %s has a foreign row: %s", intent.Prefix, row.Description)
		case routing.SelectedKernelPark:
			if !routing.SelectedParkMatchesIdentity(row, intent.ExpectedPark) {
				return false, false, false, fmt.Errorf("handover prefix %s has a replaced park", intent.Prefix)
			}
			parkCount++
		case routing.SelectedKernelRoute:
			switch row.Route {
			case sourceRouteIdentity:
				sourceCount++
			case intent.TargetIdentity:
				targetCount++
			default:
				return false, false, false, fmt.Errorf("handover prefix %s has an unauthorized route", intent.Prefix)
			}
		default:
			return false, false, false, fmt.Errorf("handover prefix %s has an unknown kernel row kind %q", intent.Prefix, row.Kind)
		}
	}
	if sourceCount > 1 || targetCount > 1 || parkCount > 1 {
		return false, false, false, fmt.Errorf("handover prefix %s has duplicate owned rows", intent.Prefix)
	}
	return sourceCount == 1, targetCount == 1, parkCount == 1, nil
}

// DrainBypassHandoverForAllOff removes only the source route, target route and
// park identities named by the durable handover journal. It does not rebuild
// either selected route: the all-off startup decision must remain direct.
// Registry records are removed only after a fresh kernel snapshot proves all
// three identities absent, then checkpoints are durably rewritten.
func (m *SelectedRouteManager) DrainBypassHandoverForAllOff(ctx context.Context) (bool, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return false, err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return false, err
	}
	if !exists || journal.BypassHandover == nil {
		return false, nil
	}
	if !m.routesResolved || m.routes == nil {
		return true, fmt.Errorf("all-off bypass recovery has no selected-route writer")
	}
	handover := *journal.BypassHandover
	directTarget := handover.TargetKind == routing.HandoverTargetDirect
	roles := []string{handover.SourceRole}
	if !directTarget {
		roles = append(roles, handover.TargetRole)
	}
	sort.Strings(roles)
	states := make([]*selectedRoleState, 0, len(roles))
	for _, role := range roles {
		states = append(states, m.roleState(role))
	}
	for _, state := range states {
		state.applyMu.Lock()
	}
	defer func() {
		for i := len(states) - 1; i >= 0; i-- {
			states[i].applyMu.Unlock()
		}
	}()

	for _, role := range roles {
		fence, ok := m.activationFenceFor(role)
		if !ok || fence.ActivationID != handover.ActivationID {
			return true, fmt.Errorf("all-off bypass journal %s does not match role %q activation", journal.ID, role)
		}
	}

	intents := make([]BypassHandoverIntent, 0, len(handover.Entries))
	for _, entry := range handover.Entries {
		if directTarget && entry.TargetIdentity != (routing.SelectedRouteIdentity{}) {
			return true, fmt.Errorf("all-off direct bypass journal %s contains a target route identity", journal.ID)
		}
		if !directTarget && entry.SourceIdentity == entry.TargetIdentity {
			return true, fmt.Errorf("all-off bypass journal %s gives %s the same source and target identity", journal.ID, entry.Prefix)
		}
		intent := BypassHandoverIntent{
			Prefix: entry.Prefix, SourceIdentity: entry.SourceIdentity,
			ExpectedPark: entry.ExpectedPark, TargetIdentity: entry.TargetIdentity,
		}
		if err := m.validateBypassHandoverDrainRecord(handover.SourceRole, intent.Prefix, intent.SourceIdentity, intent.ExpectedPark); err != nil {
			return true, err
		}
		if !directTarget {
			if err := m.validateBypassHandoverDrainRecord(handover.TargetRole, intent.Prefix, intent.TargetIdentity, intent.ExpectedPark); err != nil {
				return true, err
			}
		}
		intents = append(intents, intent)
	}

	initial, err := m.routes.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return true, fmt.Errorf("snapshot the exact all-off bypass identities: %w", err)
	}
	observed := make([]struct{ source, target, park bool }, len(intents))
	for i, intent := range intents {
		source, target, park, observeErr := classifyBypassHandoverRows(initial, intent)
		if observeErr != nil {
			return true, observeErr
		}
		observed[i] = struct{ source, target, park bool }{source, target, park}
	}

	// Remove positive route identities first and leave the park in place until
	// a fresh read confirms both source and target rows are gone.
	for i, intent := range intents {
		if observed[i].source {
			identity := intent.SourceIdentity
			if err := m.routes.RemoveSelectedRoute(ctx, routing.SelectedRoute{
				Role: handover.SourceRole, Zone: config.BypassList, Prefix: intent.Prefix,
				State: routing.SelectedRetiring, Owned: &identity,
			}); err != nil {
				return true, fmt.Errorf("remove exact all-off source route %s: %w", intent.Prefix, err)
			}
		}
		if observed[i].target {
			identity := intent.TargetIdentity
			if err := m.routes.RemoveSelectedRoute(ctx, routing.SelectedRoute{
				Role: handover.TargetRole, Zone: config.BypassList, Prefix: intent.Prefix,
				State: routing.SelectedRetiring, Owned: &identity,
			}); err != nil {
				return true, fmt.Errorf("remove exact all-off target route %s: %w", intent.Prefix, err)
			}
		}
	}

	withoutRoutes, err := m.routes.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return true, fmt.Errorf("verify all-off bypass routes were removed: %w", err)
	}
	for _, intent := range intents {
		source, target, _, observeErr := classifyBypassHandoverRows(withoutRoutes, intent)
		if observeErr != nil {
			return true, observeErr
		}
		if source || target {
			return true, fmt.Errorf("an exact selected route for %s remains during all-off drain", intent.Prefix)
		}
	}

	for i, intent := range intents {
		if !observed[i].park {
			continue
		}
		identity := intent.ExpectedPark
		park := routing.SelectedPark{State: routing.SelectedParkRetiring, Desired: identity, Owned: &identity}
		if err := m.routes.RemoveManagedPark(ctx, handover.SourceRole, intent.Prefix, park); err != nil {
			return true, fmt.Errorf("remove exact all-off bypass park %s: %w", intent.Prefix, err)
		}
	}

	finalSnapshot, err := m.routes.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return true, fmt.Errorf("verify the all-off bypass drain: %w", err)
	}
	for _, intent := range intents {
		source, target, park, observeErr := classifyBypassHandoverRows(finalSnapshot, intent)
		if observeErr != nil {
			return true, observeErr
		}
		if source || target || park {
			return true, fmt.Errorf("an exact source, target or park row for %s remains after all-off drain", intent.Prefix)
		}
	}

	for _, entry := range handover.Entries {
		m.registry.Remove(handover.SourceRole, entry.Prefix)
		if !directTarget {
			m.registry.Remove(handover.TargetRole, entry.Prefix)
		}
	}
	for _, role := range roles {
		if err := m.writeCheckpoint(role, m.routeGenerationLocked(role)); err != nil {
			return true, fmt.Errorf("persist the all-off bypass checkpoint for %q: %w", role, err)
		}
	}
	return true, nil
}

func (m *SelectedRouteManager) validateBypassHandoverDrainRecord(
	role string,
	prefix netip.Prefix,
	identity routing.SelectedRouteIdentity,
	park routing.SelectedParkIdentity,
) error {
	record, ok := m.registryEntry(role, prefix)
	if !ok {
		return nil
	}
	if record.Role != role || record.Prefix != prefix || record.Zone != config.BypassList || record.Desired != identity {
		return fmt.Errorf("all-off bypass checkpoint record %s/%s conflicts with its durable identity", role, prefix)
	}
	if record.Owned != nil && *record.Owned != identity {
		return fmt.Errorf("all-off bypass checkpoint record %s/%s has a conflicting owned route", role, prefix)
	}
	if record.Park != nil && (record.Park.Desired != park ||
		(record.Park.Owned != nil && *record.Park.Owned != park)) {
		return fmt.Errorf("all-off bypass checkpoint record %s/%s has a conflicting park", role, prefix)
	}
	return nil
}

func (m *SelectedRouteManager) verifyBypassHandoverDrained(ctx context.Context, handover BypassHandoverJournal) error {
	if m.routes == nil {
		return fmt.Errorf("all-off bypass recovery has no selected-route writer")
	}
	snapshot, err := m.routes.SnapshotSelectedRoutes(ctx)
	if err != nil {
		return fmt.Errorf("fresh snapshot for all-off bypass proof: %w", err)
	}
	for _, entry := range handover.Entries {
		intent := BypassHandoverIntent{
			Prefix: entry.Prefix, SourceIdentity: entry.SourceIdentity,
			ExpectedPark: entry.ExpectedPark, TargetIdentity: entry.TargetIdentity,
		}
		source, target, park, observeErr := classifyBypassHandoverRows(snapshot, intent)
		if observeErr != nil {
			return observeErr
		}
		if source || target || park {
			return fmt.Errorf("the fresh all-off snapshot still contains an owned bypass identity for %s", entry.Prefix)
		}
	}
	return nil
}

func bypassDrainReceiptHandover(receipt BypassDrainReceipt) BypassHandoverJournal {
	hold := receipt.Hold
	handover := BypassHandoverJournal{
		SourceRole: hold.SourceRole, TargetKind: hold.TargetKind, TargetRole: hold.TargetRole,
		ActivationID: hold.ActivationID, ModeGeneration: hold.ModeGeneration,
		Zone: hold.Zone, SourceZone: hold.SourceZone, PermitRevision: hold.Revision - 1,
		Outcome: BypassHandoverOutcomeDrainedAllOff,
		Entries: make([]BypassHandoverJournalEntry, 0, len(hold.Entries)),
	}
	for _, entry := range hold.Entries {
		handover.Entries = append(handover.Entries, BypassHandoverJournalEntry{
			Prefix: entry.Prefix, Source: entry.Source, SourceIdentity: entry.SourceIdentity,
			ExpectedPark: entry.ParkIdentity, TargetIdentity: entry.TargetIdentity,
		})
	}
	return handover
}

func (m *SelectedRouteManager) installBypassDrainReceiptHold(ctx context.Context, receipt BypassDrainReceipt) error {
	manager, ok := m.routes.(platform.SelectedRouteHandoverManager)
	if !ok {
		return fmt.Errorf("platform does not support deny-only selected-route handover holds")
	}
	next := receipt.Hold
	if next.OperationID == next.OriginOperationID {
		return manager.SetSelectedRouteHandoverHold(ctx, nil, next)
	}
	previous := next
	previous.OperationID = next.OriginOperationID
	return manager.SetSelectedRouteHandoverHold(ctx, &previous, next)
}

func (m *SelectedRouteManager) rebindBypassDrainReceiptHold(
	ctx context.Context,
	previousReceipt BypassDrainReceipt,
	nextReceipt BypassDrainReceipt,
) error {
	manager, ok := m.routes.(platform.SelectedRouteHandoverManager)
	if !ok {
		return fmt.Errorf("platform does not support deny-only selected-route handover holds")
	}
	if err := previousReceipt.Hold.Validate(); err != nil {
		return fmt.Errorf("previous bypass drain receipt hold: %w", err)
	}
	if err := nextReceipt.Hold.Validate(); err != nil {
		return fmt.Errorf("successor bypass drain receipt hold: %w", err)
	}
	if previousReceipt.Hold.OperationID == nextReceipt.Hold.OperationID {
		return fmt.Errorf("successor bypass drain receipt did not advance its operation id")
	}
	if previousReceipt.Version != nextReceipt.Version || len(previousReceipt.CheckpointWitnesses) != len(nextReceipt.CheckpointWitnesses) {
		return fmt.Errorf("successor bypass drain receipt changed its checkpoint proof")
	}
	for i := range previousReceipt.CheckpointWitnesses {
		if previousReceipt.CheckpointWitnesses[i] != nextReceipt.CheckpointWitnesses[i] {
			return fmt.Errorf("successor bypass drain receipt changed its checkpoint proof")
		}
	}
	previous := previousReceipt.Hold
	return manager.SetSelectedRouteHandoverHold(ctx, &previous, nextReceipt.Hold)
}

func (m *SelectedRouteManager) releaseBypassDrainReceiptHold(ctx context.Context, receipt BypassDrainReceipt) error {
	manager, ok := m.routes.(platform.SelectedRouteHandoverManager)
	if !ok {
		return fmt.Errorf("platform does not support deny-only selected-route handover holds")
	}
	return manager.ReleaseSelectedRouteHandoverHold(ctx, receipt.Hold)
}

func (m *SelectedRouteManager) verifyBypassDrainReceipt(
	ctx context.Context,
	journal ProfileSwitchJournal,
	roles []string,
	activationID string,
	modeGeneration uint64,
) error {
	if journal.DrainReceipt == nil {
		return fmt.Errorf("the durable all-off operation has no bypass drain receipt")
	}
	receipt := *journal.DrainReceipt
	if err := m.protectBypassDrainReceiptCheckpoints(journal, roles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("protect the durable all-off checkpoint witnesses: %w", err)
	}
	if err := m.installBypassDrainReceiptHold(ctx, receipt); err != nil {
		return fmt.Errorf("restore the deny-only selected-route hold: %w", err)
	}
	if receipt.Hold.ActivationID != activationID || receipt.Hold.ModeGeneration != modeGeneration {
		return fmt.Errorf("the bypass drain receipt belongs to a different managed activation")
	}
	if err := m.ensureStartupAllOffCheckpointInventory(ctx, roles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("verify the full all-off checkpoint inventory: %w", err)
	}
	witnesses, err := m.startupAllOffCheckpointWitnesses(roles, activationID, modeGeneration)
	if err != nil {
		return err
	}
	if len(witnesses) != len(receipt.CheckpointWitnesses) {
		return fmt.Errorf("the all-off checkpoint inventory changed since its durable drain receipt")
	}
	for i := range witnesses {
		if witnesses[i] != receipt.CheckpointWitnesses[i] {
			return fmt.Errorf("the all-off checkpoint witness for %q changed since its durable drain receipt", witnesses[i].Role)
		}
	}
	if err := m.verifyStartupAllOffBypassAbsence(ctx, roles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("fresh full-inventory route proof for the drain receipt: %w", err)
	}
	if err := m.verifyBypassHandoverDrained(ctx, bypassDrainReceiptHandover(receipt)); err != nil {
		return fmt.Errorf("fresh exact-route proof for the drain receipt: %w", err)
	}
	return nil
}

func (m *SelectedRouteManager) persistBypassDrainReceipt(
	ctx context.Context,
	stateDir string,
	id string,
	roles []string,
	activationID string,
	modeGeneration uint64,
) (ProfileSwitchJournal, error) {
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return ProfileSwitchJournal{}, err
	}
	if !exists || journal.ID != id || journal.StopRequest == nil {
		return ProfileSwitchJournal{}, fmt.Errorf("all-off bypass receipt %s has no matching durable stop request", id)
	}
	if journal.DrainReceipt != nil {
		if err := m.verifyBypassDrainReceipt(ctx, journal, roles, activationID, modeGeneration); err != nil {
			return ProfileSwitchJournal{}, err
		}
		return journal, nil
	}
	handover := journal.BypassHandover
	if handover == nil || handover.Outcome != BypassHandoverOutcomeDrainedAllOff ||
		journal.StopRequest.ID == "" || journal.StopRequest.SwitchID != journal.ID ||
		journal.StopRequest.ActivationID != activationID || journal.StopRequest.ModeGeneration != modeGeneration ||
		handover.ActivationID != activationID || handover.ModeGeneration != modeGeneration {
		return ProfileSwitchJournal{}, fmt.Errorf("all-off bypass receipt %s lacks matching completed route and stop proof", id)
	}
	if err := m.ensureStartupAllOffCheckpointInventory(ctx, roles, activationID, modeGeneration); err != nil {
		return ProfileSwitchJournal{}, fmt.Errorf("establish the complete checkpoint inventory for the drain receipt: %w", err)
	}
	if err := m.verifyStartupAllOffBypassAbsence(ctx, roles, activationID, modeGeneration); err != nil {
		return ProfileSwitchJournal{}, fmt.Errorf("prove the full all-off route inventory before receipt: %w", err)
	}
	if err := m.verifyBypassHandoverDrained(ctx, *handover); err != nil {
		return ProfileSwitchJournal{}, fmt.Errorf("prove the exact handover identities absent before receipt: %w", err)
	}
	witnesses, err := m.startupAllOffCheckpointWitnesses(roles, activationID, modeGeneration)
	if err != nil {
		return ProfileSwitchJournal{}, err
	}
	if handover.PermitRevision == ^uint64(0) {
		return ProfileSwitchJournal{}, fmt.Errorf("all-off bypass permit revision cannot be advanced for a deny-only hold")
	}
	hold := routing.SelectedRouteHandoverHold{
		OperationID: journal.ID, OriginOperationID: journal.ID,
		StopRequestID: journal.StopRequest.ID, Revision: handover.PermitRevision + 1,
		ActivationID: handover.ActivationID, ModeGeneration: handover.ModeGeneration,
		Zone: handover.Zone, SourceZone: handover.SourceZone,
		SourceRole: handover.SourceRole, TargetKind: handover.TargetKind, TargetRole: handover.TargetRole,
		Entries: make([]routing.SelectedRouteHandoverHoldEntry, 0, len(handover.Entries)),
	}
	for _, entry := range handover.Entries {
		hold.Entries = append(hold.Entries, routing.SelectedRouteHandoverHoldEntry{
			Prefix: entry.Prefix, Source: entry.Source, SourceIdentity: entry.SourceIdentity,
			ParkIdentity: entry.ExpectedPark, TargetIdentity: entry.TargetIdentity,
		})
	}
	receipt := BypassDrainReceipt{Version: 1, Hold: hold, CheckpointWitnesses: witnesses}
	journal.DrainReceipt = &receipt
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		return ProfileSwitchJournal{}, fmt.Errorf("persist the completed bypass drain receipt: %w", err)
	}
	if err := m.protectBypassDrainReceiptCheckpoints(journal, roles, activationID, modeGeneration); err != nil {
		return ProfileSwitchJournal{}, fmt.Errorf("protect the newly persisted all-off checkpoint witnesses: %w", err)
	}
	if err := m.installBypassDrainReceiptHold(ctx, receipt); err != nil {
		return ProfileSwitchJournal{}, fmt.Errorf("install the deny-only hold from the durable drain receipt: %w", err)
	}
	return journal, nil
}

func (m *SelectedRouteManager) completeBypassHandoverAllOff(stateDir, id string) error {
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return err
	}
	if !exists || journal.ID != id || journal.BypassHandover == nil {
		return fmt.Errorf("all-off bypass journal %s changed before its durable completion", id)
	}
	journal.BypassHandover.Outcome = BypassHandoverOutcomeDrainedAllOff
	for i := range journal.BypassHandover.Entries {
		entry := &journal.BypassHandover.Entries[i]
		entry.ParkConfirmed = false
		entry.SourceRouteAbsent = false
		entry.TargetRouteConfirmed = false
		entry.ParkRemovalPending = false
		entry.ParkRestorePending = false
		entry.SourceRouteConfirmed = false
		entry.RolledBack = false
		entry.ParkRemoved = false
	}
	return WriteProfileSwitchJournal(stateDir, journal)
}

func (m *SelectedRouteManager) proveBypassHandoverRows(ctx context.Context, intent BypassHandoverIntent, sourceExpected, targetExpected bool, expectedParkCount int) error {
	sourcePresent, targetPresent, parkPresent, err := m.observeBypassHandoverRows(ctx, intent)
	if err != nil {
		return err
	}
	if sourcePresent != sourceExpected {
		return fmt.Errorf("handover source route %s presence does not match the durable proof", intent.Prefix)
	}
	if targetPresent != targetExpected {
		return fmt.Errorf("handover target route %s presence does not match the durable proof", intent.Prefix)
	}
	if expectedParkCount >= 0 && parkPresent != (expectedParkCount == 1) {
		return fmt.Errorf("handover park %s presence does not match the durable proof", intent.Prefix)
	}
	return nil
}

func (m *SelectedRouteManager) handoverJournalDir() (string, error) {
	m.mu.Lock()
	resolve := m.handoverJournalStateDir
	m.mu.Unlock()
	if resolve == nil {
		return "", fmt.Errorf("the core state directory for bypass handover journaling is unavailable")
	}
	dir := resolve()
	if dir == "" {
		return "", fmt.Errorf("a durable bypass handover requires the core state directory")
	}
	return dir, nil
}

func (m *SelectedRouteManager) updateBypassHandoverJournal(
	prefix netip.Prefix,
	update func(*BypassHandoverJournal, *BypassHandoverJournalEntry) error,
) error {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return err
	}
	if !exists || journal.BypassHandover == nil {
		return fmt.Errorf("the route handover journal for %s is missing", prefix)
	}
	for i := range journal.BypassHandover.Entries {
		entry := &journal.BypassHandover.Entries[i]
		if entry.Prefix != prefix {
			continue
		}
		if err := update(journal.BypassHandover, entry); err != nil {
			return err
		}
		return WriteProfileSwitchJournal(dir, journal)
	}
	return fmt.Errorf("the route handover journal does not contain prefix %s", prefix)
}

func (m *SelectedRouteManager) bypassHandoverJournalEntry(prefix netip.Prefix) (BypassHandoverJournalEntry, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return BypassHandoverJournalEntry{}, err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return BypassHandoverJournalEntry{}, err
	}
	if !exists || journal.BypassHandover == nil {
		return BypassHandoverJournalEntry{}, fmt.Errorf("the durable bypass handover journal is missing")
	}
	for _, entry := range journal.BypassHandover.Entries {
		if entry.Prefix == prefix {
			return entry, nil
		}
	}
	return BypassHandoverJournalEntry{}, fmt.Errorf("the durable bypass handover omits prefix %s", prefix)
}

func (m *SelectedRouteManager) bypassHandoverSourceRole() (string, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return "", err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return "", err
	}
	if !exists || journal.BypassHandover == nil || journal.BypassHandover.SourceRole == "" {
		return "", fmt.Errorf("the durable bypass handover source role is missing")
	}
	return journal.BypassHandover.SourceRole, nil
}

// bypassHandoverAuditDeferred reports whether one exact source or target
// bypass record is still owned by an unfinished durable handover. The audit
// must not run the ordinary planner for that record until park removal is
// durably proven.
func (m *SelectedRouteManager) bypassHandoverAuditDeferred(role string, record routing.SelectedRoute) (bool, error) {
	if record.Role != role || record.Zone != config.BypassList || record.Prefix == (netip.Prefix{}) {
		return false, nil
	}
	dir, err := m.handoverJournalDir()
	if err != nil {
		return false, err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return false, err
	}
	if !exists || journal.BypassHandover == nil {
		return false, nil
	}
	handover := journal.BypassHandover
	directSource := handover.TargetKind == routing.HandoverTargetDirect &&
		handover.SourceRole == role && handover.TargetRole == ""
	roleSource := handover.SourceRole == role && handover.TargetRole != "" &&
		!handover.TargetKind.IsSourceOnly()
	sourceRecord := directSource || roleSource
	targetRecord := handover.TargetRole == role
	if !sourceRecord && !targetRecord {
		return false, nil
	}
	for _, entry := range handover.Entries {
		if entry.Prefix != record.Prefix {
			continue
		}
		if sourceRecord {
			if record.Source != entry.Source || record.Desired != entry.SourceIdentity ||
				(record.Owned != nil && *record.Owned != entry.SourceIdentity) {
				return false, fmt.Errorf("source bypass record %s does not match the durable handover identity", record.Prefix)
			}
			if record.Park != nil && (record.Park.Desired != entry.ExpectedPark ||
				(record.Park.Owned != nil && *record.Park.Owned != entry.ExpectedPark)) {
				return false, fmt.Errorf("source bypass park %s does not match the durable handover identity", record.Prefix)
			}
		} else if record.Desired != entry.TargetIdentity {
			return false, fmt.Errorf("target bypass record %s does not match the durable handover identity", record.Prefix)
		}
		if m.owner == nil {
			return false, fmt.Errorf("bypass handover audit cannot verify the transition owner")
		}
		m.owner.mu.Lock()
		transition := m.owner.bypassTransition
		currentOwner, available := m.owner.bypassOwnerLocked()
		m.owner.mu.Unlock()
		transitionMatches := transition.Active && transition.From == handover.SourceRole &&
			transition.OperationID == journal.ID && transition.ActivationID == handover.ActivationID
		if directSource {
			transitionMatches = transitionMatches && transition.To == config.BypassDirect
		} else if roleSource {
			// The target activation fences the durable handover. While its
			// transition is active, the source record is owned by this journal
			// even before the target becomes the published bypass owner.
			transitionMatches = transitionMatches && transition.To == handover.TargetRole
		} else {
			transitionMatches = transitionMatches && transition.To == handover.TargetRole &&
				available && currentOwner == role
		}
		if !transitionMatches {
			return false, fmt.Errorf("durable bypass handover %s does not match the active owner transition", journal.ID)
		}
		fenceRole := handover.TargetRole
		if directSource {
			fenceRole = handover.SourceRole
		}
		fence, ok := m.activationFenceFor(fenceRole)
		if !ok || fence.ActivationID != handover.ActivationID || fence.ModeGeneration != handover.ModeGeneration {
			return false, fmt.Errorf("durable bypass handover %s has a stale role activation", journal.ID)
		}
		// A historical ParkRemoved bit is not a fresh route proof. Keep the
		// exact handover row out of ordinary audit until recovery has compared
		// the live kernel snapshot and durably retired this journal.
		return true, nil
	}
	return false, nil
}

func (m *SelectedRouteManager) handoverAuthorization(
	targetRole string,
	record *routing.SelectedRoute,
) (routing.HandoverParkAuthorization, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return routing.HandoverParkAuthorization{}, err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return routing.HandoverParkAuthorization{}, err
	}
	if !exists || journal.BypassHandover == nil {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the durable bypass handover journal is missing")
	}
	handover := journal.BypassHandover
	if handover.TargetKind == routing.HandoverTargetDirect || handover.TargetRole != targetRole ||
		record == nil || handover.TargetRole != record.Role || record.Zone != config.BypassList {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover journal does not authorize target role %q", targetRole)
	}
	if m.owner == nil {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover owner is unavailable")
	}
	m.owner.mu.Lock()
	currentOwner, available := m.owner.bypassOwnerLocked()
	transition := m.owner.bypassTransition
	m.owner.mu.Unlock()
	if !transition.Active || transition.From != handover.SourceRole || transition.To != handover.TargetRole ||
		transition.OperationID != journal.ID || transition.ActivationID != handover.ActivationID ||
		!available || currentOwner != targetRole {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover target is not the fenced strict owner")
	}
	if m.activationFence == nil {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the active route activation fence is unavailable")
	}
	fence, ok := m.activationFence(targetRole)
	if !ok || fence.ActivationID != handover.ActivationID || fence.ModeGeneration != handover.ModeGeneration {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover activation or mode generation changed")
	}
	if err := m.validateBypassHandoverBinding(handover, targetRole); err != nil {
		return routing.HandoverParkAuthorization{}, err
	}
	for _, entry := range handover.Entries {
		if entry.Prefix != record.Prefix {
			continue
		}
		if !entry.ParkConfirmed || !entry.SourceRouteAbsent || entry.ParkRemoved || entry.ParkRemovalPending || entry.ParkRestorePending || entry.RollbackPending {
			return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover proof for %s is incomplete", record.Prefix)
		}
		if entry.TargetIdentity != record.Desired {
			return routing.HandoverParkAuthorization{}, fmt.Errorf("the target identity for %s differs from its durable handover proof", record.Prefix)
		}
		authorization := handoverFenceAuthorization(journal, entry)
		authorization.WriteAction = routing.HandoverWriteTargetInstall
		return authorization, nil
	}
	return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover proof does not contain prefix %s", record.Prefix)
}

func (m *SelectedRouteManager) handoverWriteAuthorization(prefix netip.Prefix, action routing.HandoverRouteWriteAction) (routing.HandoverParkAuthorization, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return routing.HandoverParkAuthorization{}, err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return routing.HandoverParkAuthorization{}, err
	}
	if !exists || journal.BypassHandover == nil {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the durable bypass handover journal is missing")
	}
	handover := journal.BypassHandover
	if m.owner == nil {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover owner is unavailable")
	}
	m.owner.mu.Lock()
	transition := m.owner.bypassTransition
	currentOwner, available := m.owner.bypassOwnerLocked()
	m.owner.mu.Unlock()
	transitionTarget := handover.TargetRole
	fenceRole := handover.TargetRole
	if handover.TargetKind.IsSourceOnly() {
		transitionTarget = config.BypassDirect
		fenceRole = handover.SourceRole
		if handover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
			transitionTarget = handover.SourceRole
		}
	}
	if !transition.Active || transition.From != handover.SourceRole || transition.To != transitionTarget ||
		transition.OperationID != journal.ID || transition.ActivationID != handover.ActivationID {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover writer permit is outside its active operation")
	}
	if handover.TargetKind.IsSourceOnly() {
		if handover.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner &&
			handover.RecoveryPhase != BypassHandoverRecoveryPhaseSourceRestorePending {
			return routing.HandoverParkAuthorization{}, fmt.Errorf("committed-owner restoration is not in its durable source-restore phase")
		}
		if action != routing.HandoverWriteSourceWithdraw && action != routing.HandoverWriteSourceRestore &&
			action != routing.HandoverWriteSourceParkRemoveAfterRestore {
			return routing.HandoverParkAuthorization{}, fmt.Errorf("source-only handover does not authorize target-route writes")
		}
		if handover.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner &&
			action != routing.HandoverWriteSourceRestore && action != routing.HandoverWriteSourceParkRemoveAfterRestore {
			return routing.HandoverParkAuthorization{}, fmt.Errorf("committed-owner recovery authorizes only exact source restoration and its proven park removal")
		}
		if (action == routing.HandoverWriteSourceRestore || action == routing.HandoverWriteSourceParkRemoveAfterRestore) &&
			handover.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner {
			return routing.HandoverParkAuthorization{}, fmt.Errorf("source restoration has no durable committed-owner recovery action")
		}
		if !available || currentOwner != handover.SourceRole {
			return routing.HandoverParkAuthorization{}, fmt.Errorf("the source route is not the committed owner for source-only handover")
		}
	}
	if m.activationFence == nil {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the active route activation fence is unavailable")
	}
	fence, ok := m.activationFence(fenceRole)
	if !ok || fence.ActivationID != handover.ActivationID || fence.ModeGeneration != handover.ModeGeneration {
		return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover activation or mode generation changed for %q", fenceRole)
	}
	if err := m.validateBypassHandoverBinding(handover, fenceRole); err != nil {
		return routing.HandoverParkAuthorization{}, err
	}
	for _, entry := range handover.Entries {
		if entry.Prefix != prefix {
			continue
		}
		if !entry.ParkConfirmed || entry.ParkRemoved || entry.ParkRemovalPending || entry.ParkRestorePending {
			return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover park proof for %s is incomplete", prefix)
		}
		if action == routing.HandoverWriteSourceRestore || action == routing.HandoverWriteSourceParkRemoveAfterRestore {
			identity := entry.SourceIdentity
			if entry.RestoreIdentity != (routing.SelectedRouteIdentity{}) {
				identity = entry.RestoreIdentity
			}
			if m.roleRuntime == nil {
				return routing.HandoverParkAuthorization{}, fmt.Errorf("the current source Toad runtime is unavailable")
			}
			runtime, ok := m.roleRuntime(handover.SourceRole)
			if !ok || runtime.Toad.IfIndex != identity.IfIndex ||
				(entry.RestoreIdentity != (routing.SelectedRouteIdentity{}) && runtime.ToadGeneration != entry.RestoreToadGeneration) {
				return routing.HandoverParkAuthorization{}, fmt.Errorf("restore identity for %s is stale for the current Toad runtime", prefix)
			}
		}
		switch action {
		case routing.HandoverWriteSourceWithdraw:
			if entry.RollbackPending || entry.SourceRouteAbsent {
				return routing.HandoverParkAuthorization{}, fmt.Errorf("source withdrawal for %s is outside its durable phase", prefix)
			}
		case routing.HandoverWriteTargetInstall:
			if !available || currentOwner != handover.TargetRole || !entry.SourceRouteAbsent || entry.RollbackPending {
				return routing.HandoverParkAuthorization{}, fmt.Errorf("target installation for %s is outside its durable phase", prefix)
			}
		case routing.HandoverWriteTargetRemove:
			if !entry.RollbackPending || entry.TargetRouteAbsent {
				return routing.HandoverParkAuthorization{}, fmt.Errorf("target removal for %s has no durable rollback phase", prefix)
			}
		case routing.HandoverWriteSourceRestore:
			committedRestore := handover.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner &&
				entry.ParkConfirmed && !entry.SourceRouteConfirmed && !entry.TargetRouteConfirmed
			if (!entry.RollbackPending || !entry.TargetRouteAbsent || entry.TargetRouteConfirmed) && !committedRestore {
				return routing.HandoverParkAuthorization{}, fmt.Errorf("source restoration for %s has no durable rollback phase", prefix)
			}
		case routing.HandoverWriteSourceParkRemoveAfterRestore:
			if handover.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner ||
				!entry.SourceRouteConfirmed || !entry.ParkRemovalAfterRestorePending || entry.TargetRouteConfirmed {
				return routing.HandoverParkAuthorization{}, fmt.Errorf("source park removal for %s has no durable route proof and removal intent", prefix)
			}
		default:
			return routing.HandoverParkAuthorization{}, fmt.Errorf("unknown bypass handover write action %q", action)
		}
		authorization := handoverFenceAuthorization(journal, entry)
		authorization.WriteAction = action
		return authorization, nil
	}
	return routing.HandoverParkAuthorization{}, fmt.Errorf("the bypass handover proof does not contain prefix %s", prefix)
}

// SnapshotBypassIntents captures the Zone=="bypass" records of one owner
// (prefix + DNS/static source) as the protected set for the handover.
func (m *SelectedRouteManager) SnapshotBypassIntents(owner string) ([]BypassHandoverIntent, error) {
	if owner == "" {
		return nil, fmt.Errorf("the bypass handover needs an explicit owner")
	}
	out := make([]BypassHandoverIntent, 0, 8)
	for _, entry := range m.registry.Snapshot(owner) {
		if entry.Zone != config.BypassList || entry.State == routing.SelectedRetiring {
			continue
		}
		out = append(out, BypassHandoverIntent{Prefix: entry.Prefix, Source: entry.Source})
	}
	return out, nil
}

// ParkAndWithdrawBypass installs proven managed parks on the owner's
// Zone=="bypass" records and then removes the owner's exact selected rows,
// retaining the registry + park evidence (PC8B §2.2 steps 3-4). The caller
// holds the role's admission frozen via the bypass transition fence.
func (m *SelectedRouteManager) ParkAndWithdrawBypass(ctx context.Context, owner string) error {
	if owner == "" {
		return fmt.Errorf("the bypass handover needs an explicit owner")
	}
	// PC8B §2.2: the ZONE-SCOPED fence is the caller's armed bypass
	// transition (external bypass Ensure/Forget/Flush denied by
	// resolveZoneRole), NOT a role-wide freeze — the role may simultaneously
	// own ordinary role-zone routes that must stay live.
	m.mu.Lock()
	transitionArmed := m.owner != nil && m.owner.bypassTransitionActive()
	m.mu.Unlock()
	if !transitionArmed {
		return fmt.Errorf("ParkAndWithdrawBypass for role %q requires an armed bypass transition", owner)
	}
	// An all-off receipt can keep this checkpoint immutable while startup
	// reapplies the already-committed direct owner. If the restored registry
	// has no drainable bypass record, this handover has no route mutation or
	// ownership state to persist; avoid manufacturing a generation-only write.
	hasDrainableRecord := false
	for _, entry := range m.registry.Snapshot(owner) {
		if entry.Zone == config.BypassList && entry.State != routing.SelectedRetiring {
			hasDrainableRecord = true
			break
		}
	}
	if !hasDrainableRecord {
		return nil
	}
	// Fence semantics: park every bypass record, then withdraw only the exact
	// selected rows for the bypass zone. Ordinary role-zone routes stay live.
	if err := m.parkBypassRecords(ctx, owner); err != nil {
		return err
	}
	return m.withdrawBypassRows(ctx, owner)
}

// parkBypassRecords parks the owner's Zone=="bypass" records to ParkActive.
func (m *SelectedRouteManager) parkBypassRecords(ctx context.Context, owner string) error {
	entries := m.registry.Snapshot(owner)
	for _, entry := range entries {
		if entry.Zone != config.BypassList || entry.State == routing.SelectedRetiring {
			continue
		}
		if err := m.parkOne(ctx, owner, entry); err != nil {
			return err
		}
		latest, ok := m.registryEntry(owner, entry.Prefix)
		if !ok || latest.Park == nil || latest.Park.State != routing.SelectedParkActive ||
			latest.Park.Owned == nil || !latest.Park.Owned.Equal(latest.Park.Desired) {
			return fmt.Errorf("bypass park %s was not proven active after reconciliation", entry.Prefix)
		}
		if err := m.updateBypassHandoverJournal(entry.Prefix, func(h *BypassHandoverJournal, proof *BypassHandoverJournalEntry) error {
			if h.SourceRole != owner || proof.SourceIdentity != *entry.Owned || proof.ExpectedPark != latest.Park.Desired {
				return fmt.Errorf("bypass park proof for %s does not match the durable handover", entry.Prefix)
			}
			proof.ParkConfirmed = true
			return nil
		}); err != nil {
			return err
		}
	}
	// The park transaction updates per-record checkpoints; one final write
	// pins the ParkActive set at the current generation.
	return m.writeCheckpoint(owner, m.routeGenerationLocked(owner))
}

// withdrawBypassRows removes the owner's exact bypass selected rows while
// retaining registry + park evidence.
func (m *SelectedRouteManager) withdrawBypassRows(ctx context.Context, owner string) error {
	ctx, cancel := context.WithTimeout(ctx, selectedRouteMutationDeadline)
	defer cancel()
	m.mu.Lock()
	state := m.roleState(owner)
	m.mu.Unlock()
	state.applyMu.Lock()
	defer state.applyMu.Unlock()
	var firstErr error
	for _, entry := range m.registry.Snapshot(owner) {
		if entry.Zone != config.BypassList || entry.State == routing.SelectedRetiring {
			continue
		}
		if entry.Park == nil || entry.Park.State != routing.SelectedParkActive {
			firstErr = fmt.Errorf("bypass row %s has no proven park before the withdrawal", entry.Prefix)
			break
		}
		intent := BypassHandoverIntent{Prefix: entry.Prefix, SourceIdentity: *entry.Owned}
		journalDir, err := m.handoverJournalDir()
		if err != nil {
			return err
		}
		journal, exists, err := ReadProfileSwitchJournal(journalDir)
		if err != nil {
			return err
		}
		if !exists || journal.BypassHandover == nil || journal.BypassHandover.SourceRole != owner {
			return fmt.Errorf("the durable bypass handover journal is missing for source %q", owner)
		}
		var durableProof *BypassHandoverJournalEntry
		for i := range journal.BypassHandover.Entries {
			proof := &journal.BypassHandover.Entries[i]
			if proof.Prefix != entry.Prefix {
				continue
			}
			durableProof = proof
			intent.ExpectedPark = proof.ExpectedPark
			intent.TargetIdentity = proof.TargetIdentity
			break
		}
		if durableProof == nil || durableProof.SourceIdentity != intent.SourceIdentity {
			return fmt.Errorf("the durable bypass handover journal omits or changes source prefix %s", entry.Prefix)
		}
		// SetBypassMode withdraws before commit, then recovery may replay this
		// method after commit. A durable absence bit selects the read-only replay
		// path, but a fresh exact snapshot must still prove the source absent and
		// its park present before the write is skipped.
		if durableProof.SourceRouteAbsent {
			if !durableProof.ParkConfirmed || durableProof.ParkRemoved || durableProof.ParkRemovalPending ||
				durableProof.ParkRestorePending || durableProof.RollbackPending {
				return fmt.Errorf("durable source withdrawal for %s has an inconsistent park phase", entry.Prefix)
			}
			sourcePresent, _, parkPresent, err := m.observeBypassHandoverRows(ctx, intent)
			if err != nil {
				return err
			}
			if sourcePresent || !parkPresent {
				return fmt.Errorf("durable source withdrawal for %s no longer matches the fresh route snapshot", entry.Prefix)
			}
			continue
		}
		writer, ok := m.routes.(platform.SelectedRouteHandoverManager)
		if !ok {
			return fmt.Errorf("platform does not support fenced bypass source withdrawal")
		}
		authorization, err := m.handoverWriteAuthorization(entry.Prefix, routing.HandoverWriteSourceWithdraw)
		if err != nil {
			return err
		}
		if err := writer.WithdrawHandoverSourceRoute(ctx, entry, authorization); err != nil {
			return err
		}
		if err := m.proveBypassHandoverRows(ctx, intent, false, false, 1); err != nil {
			return err
		}
		if err := m.updateBypassHandoverJournal(entry.Prefix, func(_ *BypassHandoverJournal, proof *BypassHandoverJournalEntry) error {
			if proof.SourceIdentity != *entry.Owned || !proof.ParkConfirmed {
				return fmt.Errorf("source-absence proof for %s is not authorized by a confirmed park", entry.Prefix)
			}
			proof.SourceRouteAbsent = true
			return nil
		}); err != nil {
			return err
		}
	}
	if err := m.writeCheckpoint(owner, m.routeGenerationLocked(owner)); err != nil {
		firstErr = err
	}
	return firstErr
}

// PreflightBypassTarget validates the NEW owner against every transferred
// intent with ZERO mutation (R8B §2.3/§2.5, 2026-11-17 residual audit):
// desired/healthy runtime, live interface, per-family readiness for every
// prefix, NormalizeSelectedRoute + PreflightSelectedRoute success. Called
// BEFORE the first park — a preflight failure refuses the whole switch with
// old routes unchanged.
func (m *SelectedRouteManager) PreflightBypassTarget(ctx context.Context, owner string, intents []BypassHandoverIntent) error {
	if owner == "" {
		return fmt.Errorf("the bypass handover needs an explicit target")
	}
	if m.managedRoleCheck != nil && !m.managedRoleCheck(owner) {
		return fmt.Errorf("the bypass target %q is not managed by the active schema2 marker", owner)
	}
	runtime, ok := m.roleRuntime(owner)
	if !ok {
		return fmt.Errorf("role %q is not configured in the product state", owner)
	}
	if !runtime.Desired {
		return fmt.Errorf("the bypass target %q is not desired", owner)
	}
	if !runtime.Validation.Healthy {
		return fmt.Errorf("the bypass target %q is not healthy: %s", owner, runtime.Validation.Reason)
	}
	ifIndex := runtime.Toad.IfIndex
	if ifIndex <= 0 {
		return fmt.Errorf("the bypass target %q has no managed interface", owner)
	}
	if err := m.validateBypassTargetDNSCapacity(owner, intents); err != nil {
		return err
	}
	for _, intent := range intents {
		family := 4
		if !intent.Prefix.Addr().Is4() {
			family = 6
		}
		ready := runtime.Validation.Families.IPv4.Ready
		if family == 6 {
			ready = runtime.Validation.Families.IPv6.Ready
		}
		if !ready {
			return fmt.Errorf(
				"the bypass target %q has no IPv%d readiness for the transferred prefix %s",
				owner, family, intent.Prefix)
		}
		desired := routing.SelectedRouteDesired{Role: owner, Prefix: intent.Prefix, IfIndex: ifIndex}
		identity, err := m.routes.NormalizeSelectedRoute(ctx, desired)
		if err != nil {
			return fmt.Errorf("normalize the transferred prefix %s on %q: %w", intent.Prefix, owner, err)
		}
		if err := m.routes.PreflightSelectedRoute(ctx, intent.Prefix, identity, nil); err != nil {
			// The handover removes the SOURCE row before the target applies:
			// a foreign-row conflict on a transferred prefix is expected at
			// preflight time (the source owns it by construction — intents
			// came from its registry). Any other preflight failure (capacity,
			// malformed identity) is surfaced.
			if isConflictErr(err) || strings.Contains(err.Error(), "foreign row") {
				continue
			}
			return fmt.Errorf("preflight the transferred prefix %s on %q: %w", intent.Prefix, owner, err)
		}
	}
	return nil
}

func (m *SelectedRouteManager) validateBypassTargetDNSCapacity(owner string, intents []BypassHandoverIntent) error {
	transferred := make(map[netip.Prefix]struct{})
	for _, intent := range intents {
		if intent.Source == routing.SelectedDNS {
			transferred[intent.Prefix] = struct{}{}
		}
	}
	if len(transferred) == 0 {
		return nil
	}

	current := make(map[netip.Prefix]struct{})
	for _, entry := range m.registry.Snapshot(owner) {
		if entry.Source == routing.SelectedDNS {
			current[entry.Prefix] = struct{}{}
		}
	}
	additional := 0
	for prefix := range transferred {
		if _, alreadyOwned := current[prefix]; !alreadyOwned {
			additional++
		}
	}
	if len(current)+additional > m.capacity {
		return fmt.Errorf("selected-route DNS capacity %d would be exceeded for bypass target %q (current=%d transferred=%d)",
			m.capacity, owner, len(current), additional)
	}
	return nil
}

// ApplyBypassToOwner reserves/reconciles the captured intents on the NEW
// owner as selected rows with the preserved source (PC8B §2.2 step 6).
func (m *SelectedRouteManager) ApplyBypassToOwner(ctx context.Context, owner string, intents []BypassHandoverIntent) error {
	if owner == "" {
		return fmt.Errorf("the bypass handover needs an explicit owner")
	}
	if !m.routesResolved {
		return fmt.Errorf("this platform has no selected-route writer")
	}
	runtime, ok := m.roleRuntime(owner)
	if !ok {
		return fmt.Errorf("role %q is not configured in the product state", owner)
	}
	ifIndex := runtime.Toad.IfIndex
	if ifIndex <= 0 {
		return fmt.Errorf("role %q has no managed interface for the handover", owner)
	}
	state := m.roleState(owner)
	state.applyMu.Lock()
	defer state.applyMu.Unlock()
	if err := m.validateBypassTargetDNSCapacity(owner, intents); err != nil {
		return err
	}
	generation := m.routeGenerationLocked(owner)
	for _, intent := range intents {
		// Preflight ran before the source was parked. Re-read the target after
		// taking its apply lock so a role that stopped or lost family readiness
		// cannot receive transferred routes on a stale interface.
		runtime, ok = m.roleRuntime(owner)
		if !ok {
			return fmt.Errorf("role %q is no longer configured for the handover", owner)
		}
		if !runtime.Desired || !runtime.Validation.Healthy {
			return fmt.Errorf("the bypass target %q is no longer desired and healthy", owner)
		}
		familyReady := runtime.Validation.Families.IPv4.Ready
		family := 4
		if !intent.Prefix.Addr().Is4() {
			family = 6
			familyReady = runtime.Validation.Families.IPv6.Ready
		}
		if !familyReady {
			return fmt.Errorf("the bypass target %q lost IPv%d readiness for transferred prefix %s", owner, family, intent.Prefix)
		}
		ifIndex = runtime.Toad.IfIndex
		if ifIndex <= 0 {
			return fmt.Errorf("the bypass target %q no longer has a managed interface", owner)
		}
		// The exact desired identity comes from the platform normalization —
		// never a hand-built identity (PC8B §2.2 step 6).
		identity, err := m.routes.NormalizeSelectedRoute(ctx, routing.SelectedRouteDesired{
			Role: owner, Prefix: intent.Prefix, IfIndex: ifIndex,
		})
		if err != nil {
			return err
		}
		if identity != intent.TargetIdentity {
			return fmt.Errorf("normalized target identity for %s differs from the durable handover", intent.Prefix)
		}
		record, exists := m.registryEntry(owner, intent.Prefix)
		if !exists {
			if err := m.registry.Reserve(owner, config.BypassList, intent.Prefix, intent.Source,
				runtime.ToadGeneration, generation, runtime.Toad.InterfaceName, identity); err != nil {
				return err
			}
			record, _ = m.registryEntry(owner, intent.Prefix)
		} else if record.Zone != config.BypassList || record.Source != intent.Source || record.Desired != identity {
			return fmt.Errorf("existing target record for %s differs from the durable handover", intent.Prefix)
		}
		journalEntry, err := m.bypassHandoverJournalEntry(intent.Prefix)
		if err != nil {
			return err
		}
		if journalEntry.ParkRestorePending {
			sourceRole, roleErr := m.bypassHandoverSourceRole()
			if roleErr != nil {
				return roleErr
			}
			if _, restoreErr := m.restoreBypassHandoverPark(ctx, sourceRole, intent); restoreErr != nil {
				return fmt.Errorf("resume exact park restoration for %s: %w", intent.Prefix, restoreErr)
			}
			journalEntry, err = m.bypassHandoverJournalEntry(intent.Prefix)
			if err != nil {
				return err
			}
		}
		if journalEntry.TargetRouteConfirmed && journalEntry.ParkRemovalPending {
			if err := m.proveBypassHandoverRows(ctx, intent, false, true, -1); err != nil {
				sourceRole, roleErr := m.bypassHandoverSourceRole()
				if roleErr != nil {
					return fmt.Errorf("revalidate interrupted park removal for %s: %v; read source role: %w", intent.Prefix, err, roleErr)
				}
				if _, restoreErr := m.restoreBypassHandoverPark(ctx, sourceRole, intent); restoreErr != nil {
					return fmt.Errorf("revalidate interrupted park removal for %s: %v; restore exact park: %w", intent.Prefix, err, restoreErr)
				}
				journalEntry, err = m.bypassHandoverJournalEntry(intent.Prefix)
				if err != nil {
					return err
				}
			}
			if journalEntry.TargetRouteConfirmed && journalEntry.ParkRemovalPending {
				continue
			}
		}
		if journalEntry.TargetRouteConfirmed && journalEntry.ParkRemoved {
			if err := m.proveBypassHandoverRows(ctx, intent, false, true, 0); err != nil {
				sourceRole, roleErr := m.bypassHandoverSourceRole()
				if roleErr != nil {
					return fmt.Errorf("revalidate committed handover for %s: %v; read source role: %w", intent.Prefix, err, roleErr)
				}
				if _, restoreErr := m.restoreBypassHandoverPark(ctx, sourceRole, intent); restoreErr != nil {
					return fmt.Errorf("revalidate committed handover for %s: %v; restore exact park: %w", intent.Prefix, err, restoreErr)
				}
				journalEntry, err = m.bypassHandoverJournalEntry(intent.Prefix)
				if err != nil {
					return err
				}
			}
			if journalEntry.TargetRouteConfirmed && journalEntry.ParkRemoved {
				continue
			}
		}
		sourcePresent, _, parkPresent, err := m.observeBypassHandoverRows(ctx, intent)
		if err != nil {
			return err
		}
		if sourcePresent {
			return fmt.Errorf("cannot apply target bypass route %s while the source route is present", intent.Prefix)
		}
		if !parkPresent {
			sourceRole, roleErr := m.bypassHandoverSourceRole()
			if roleErr != nil {
				return roleErr
			}
			if _, restoreErr := m.restoreBypassHandoverPark(ctx, sourceRole, intent); restoreErr != nil {
				return restoreErr
			}
		}
		latest, stillConfigured := m.roleRuntime(owner)
		if !stillConfigured || !latest.Desired || !latest.Validation.Healthy || latest.Toad.IfIndex != ifIndex {
			return fmt.Errorf("the bypass target %q changed while applying transferred prefix %s", owner, intent.Prefix)
		}
		if family == 4 && !latest.Validation.Families.IPv4.Ready ||
			family == 6 && !latest.Validation.Families.IPv6.Ready {
			return fmt.Errorf("the bypass target %q lost IPv%d readiness for transferred prefix %s", owner, family, intent.Prefix)
		}
		if err := m.reconcileTransferredBypassRecordLocked(ctx, owner, intent.Prefix); err != nil {
			return err
		}
	}
	return m.writeCheckpoint(owner, generation)
}

func (m *SelectedRouteManager) reconcileTransferredBypassRecordLocked(ctx context.Context, owner string, prefix netip.Prefix) error {
	manager, ok := m.routes.(platform.SelectedRouteHandoverManager)
	if !ok {
		return fmt.Errorf("platform does not support durable selected-route handover")
	}
	record, ok := m.registryEntry(owner, prefix)
	if !ok || record.Zone != config.BypassList {
		return fmt.Errorf("transferred bypass prefix %s has no target registry record", prefix)
	}
	auth, err := m.handoverAuthorization(owner, record)
	if err != nil {
		return err
	}
	if err := manager.PreflightTransferredSelectedRoute(ctx, prefix, record.Desired, record, auth); err != nil {
		return err
	}
	if record.State == routing.SelectedPending {
		if err := m.registry.MarkApplying(owner, prefix); err != nil {
			return err
		}
		if err := m.writeCheckpoint(owner, m.routeGenerationLocked(owner)); err != nil {
			return err
		}
		if err := m.runFailpoint("route.after_applying_checkpoint", owner, prefix); err != nil {
			return err
		}
		record, _ = m.registryEntry(owner, prefix)
	}
	if record.State != routing.SelectedApplying && record.State != routing.SelectedActive {
		return fmt.Errorf("transferred bypass prefix %s has unsupported registry state %q", prefix, record.State)
	}
	result, err := manager.ReconcileTransferredSelectedRoute(ctx, routing.SelectedRouteDesired{
		Role: owner, Prefix: prefix, IfIndex: record.Desired.IfIndex,
	}, record, auth)
	if err != nil {
		return err
	}
	if result.Verified != record.Desired {
		return fmt.Errorf("handover reconcile verified %v but the durable target is %v", result.Verified, record.Desired)
	}
	if err := m.proveBypassHandoverRows(ctx, BypassHandoverIntent{
		Prefix: prefix, SourceIdentity: auth.SourceIdentity, ExpectedPark: auth.ParkIdentity,
		TargetIdentity: auth.TargetIdentity,
	}, false, true, 1); err != nil {
		return err
	}
	if err := m.updateBypassHandoverJournal(prefix, func(_ *BypassHandoverJournal, proof *BypassHandoverJournalEntry) error {
		if !proof.ParkConfirmed || !proof.SourceRouteAbsent || proof.ParkRemoved || proof.TargetIdentity != result.Verified {
			return fmt.Errorf("target-route proof for %s is not authorized by the durable handover", prefix)
		}
		proof.TargetRouteConfirmed = true
		return nil
	}); err != nil {
		return err
	}
	if record.State == routing.SelectedApplying {
		if err := m.registry.MarkActive(owner, prefix, result.Verified); err != nil {
			return err
		}
	}
	return m.writeCheckpoint(owner, m.routeGenerationLocked(owner))
}

// ensureBypassHandoverSourceRecordLocked reconstructs only the source-side
// teardown record when an older interrupted handover already removed it. The
// record is fenced as Retiring before its park transaction is touched, so this
// recovery path can never authorize recreating the source route.
func (m *SelectedRouteManager) ensureBypassHandoverSourceRecordLocked(
	ctx context.Context,
	sourceRole string,
	intent BypassHandoverIntent,
) (routing.SelectedRoute, error) {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return routing.SelectedRoute{}, err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return routing.SelectedRoute{}, err
	}
	if !exists || journal.BypassHandover == nil || journal.BypassHandover.SourceRole != sourceRole {
		return routing.SelectedRoute{}, fmt.Errorf("source record restoration for %s has no matching durable handover", intent.Prefix)
	}
	if err := m.validateBypassHandoverBinding(journal.BypassHandover, sourceRole); err != nil {
		return routing.SelectedRoute{}, err
	}
	runtime, runtimeReady := m.roleRuntime(sourceRole)
	if !runtimeReady || runtime.ToadGeneration == 0 || runtime.Toad.IfIndex != intent.SourceIdentity.IfIndex {
		return routing.SelectedRoute{}, fmt.Errorf("source interface for %s is not rebound to its durable route identity", intent.Prefix)
	}
	record, exists := m.registryEntry(sourceRole, intent.Prefix)
	if exists {
		if record.Role != sourceRole || record.Zone != config.BypassList || record.Source != intent.Source ||
			record.Desired != intent.SourceIdentity || (record.Owned != nil && *record.Owned != intent.SourceIdentity) {
			return routing.SelectedRoute{}, fmt.Errorf("source teardown record for %s conflicts with the durable handover", intent.Prefix)
		}
		if record.Park != nil && (record.Park.Desired != intent.ExpectedPark ||
			(record.Park.Owned != nil && *record.Park.Owned != intent.ExpectedPark)) {
			return routing.SelectedRoute{}, fmt.Errorf("source teardown park for %s conflicts with the durable handover", intent.Prefix)
		}
	} else {
		if err := m.registry.Reserve(sourceRole, config.BypassList, intent.Prefix, intent.Source,
			runtime.ToadGeneration, m.routeGenerationLocked(sourceRole), runtime.Toad.InterfaceName, intent.SourceIdentity); err != nil {
			return routing.SelectedRoute{}, fmt.Errorf("reconstruct source teardown record for %s: %w", intent.Prefix, err)
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		record, _ = m.registryEntry(sourceRole, intent.Prefix)
	}
	if record.State != routing.SelectedRetiring {
		if err := m.registry.MarkRetiring(sourceRole, intent.Prefix); err != nil {
			return routing.SelectedRoute{}, err
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		record, _ = m.registryEntry(sourceRole, intent.Prefix)
	}
	if record == nil {
		return routing.SelectedRoute{}, fmt.Errorf("source teardown record for %s disappeared during recovery", intent.Prefix)
	}
	return *record, nil
}

// ensureBypassHandoverParkLocked restores or re-proves the exact source park.
// Callers hold the source role's applyMu and must have durably written
// ParkRestorePending before invoking it.
func (m *SelectedRouteManager) ensureBypassHandoverParkLocked(
	ctx context.Context,
	sourceRole string,
	intent BypassHandoverIntent,
) error {
	record, err := m.ensureBypassHandoverSourceRecordLocked(ctx, sourceRole, intent)
	if err != nil {
		return err
	}
	if record.Park != nil && record.Park.State == routing.SelectedParkActive &&
		record.Park.Owned != nil && *record.Park.Owned == intent.ExpectedPark {
		present, err := m.routes.ObserveManagedPark(ctx, intent.Prefix, intent.ExpectedPark)
		if err != nil {
			return fmt.Errorf("re-observe checkpointed source park for %s: %w", intent.Prefix, err)
		}
		if present {
			return nil
		}
		if err := m.registry.MarkParkRetiring(sourceRole, intent.Prefix); err != nil {
			return err
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return err
		}
		if err := m.registry.ClearPark(sourceRole, intent.Prefix); err != nil {
			return fmt.Errorf("clear the absent checkpointed source park for %s: %w", intent.Prefix, err)
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return err
		}
	}
	if err := m.registry.ReservePark(sourceRole, intent.Prefix, intent.ExpectedPark, true); err != nil {
		return err
	}
	if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
		return err
	}
	updated, exists := m.registryEntry(sourceRole, intent.Prefix)
	if !exists {
		return fmt.Errorf("source teardown record for %s disappeared before park restoration", intent.Prefix)
	}
	record = *updated
	if err := m.routes.PreflightManagedPark(ctx, intent.Prefix, intent.ExpectedPark, &record); err != nil {
		return fmt.Errorf("preflight exact bypass park restoration for %s: %w", intent.Prefix, err)
	}
	return m.applyParkTransaction(ctx, sourceRole, intent.Prefix, intent.ExpectedPark, &record)
}

func (m *SelectedRouteManager) restoreBypassHandoverParkLocked(
	ctx context.Context,
	sourceRole string,
	intent BypassHandoverIntent,
) (bool, error) {
	sourcePresent, targetPresent, _, err := m.observeBypassHandoverRows(ctx, intent)
	if err != nil {
		return false, err
	}
	if sourcePresent {
		return false, fmt.Errorf("cannot restore the bypass park for %s while the source route is present", intent.Prefix)
	}
	if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, proof *BypassHandoverJournalEntry) error {
		if proof.SourceIdentity != intent.SourceIdentity || proof.ExpectedPark != intent.ExpectedPark ||
			proof.TargetIdentity != intent.TargetIdentity || !proof.SourceRouteAbsent || !proof.ParkConfirmed {
			return fmt.Errorf("park restoration for %s is not authorized by the durable handover", intent.Prefix)
		}
		proof.TargetRouteConfirmed = false
		proof.ParkRemovalPending = false
		proof.ParkRestorePending = true
		proof.ParkRemoved = false
		return nil
	}); err != nil {
		return false, err
	}
	if err := m.ensureBypassHandoverParkLocked(ctx, sourceRole, intent); err != nil {
		return false, err
	}
	sourcePresent, targetPresent, parkPresent, err := m.observeBypassHandoverRows(ctx, intent)
	if err != nil {
		return false, err
	}
	if sourcePresent || !parkPresent {
		return false, fmt.Errorf("exact bypass park restoration for %s could not be proven", intent.Prefix)
	}
	if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, proof *BypassHandoverJournalEntry) error {
		if !proof.ParkRestorePending || proof.SourceIdentity != intent.SourceIdentity || proof.ExpectedPark != intent.ExpectedPark {
			return fmt.Errorf("park restoration proof for %s lost its durable intent", intent.Prefix)
		}
		proof.ParkConfirmed = true
		proof.SourceRouteAbsent = true
		proof.TargetRouteConfirmed = targetPresent
		proof.ParkRemovalPending = false
		proof.ParkRestorePending = false
		proof.ParkRemoved = false
		return nil
	}); err != nil {
		return false, err
	}
	return targetPresent, nil
}

func (m *SelectedRouteManager) restoreBypassHandoverPark(
	ctx context.Context,
	sourceRole string,
	intent BypassHandoverIntent,
) (bool, error) {
	state := m.roleState(sourceRole)
	state.applyMu.Lock()
	defer state.applyMu.Unlock()
	return m.restoreBypassHandoverParkLocked(ctx, sourceRole, intent)
}

// RestoreCommittedOwnerBypass restores the exact source routes after strict
// policy proves that source is still the committed owner. The park remains in
// place until a native unbound route lookup proves the source path before and
// after its exact removal.
func (m *SelectedRouteManager) RestoreCommittedOwnerBypass(ctx context.Context, intents []BypassHandoverIntent) error {
	if len(intents) == 0 {
		return fmt.Errorf("committed-owner restoration has no exact route intents")
	}
	if !m.routesResolved || m.routes == nil {
		return fmt.Errorf("committed-owner restoration has no selected-route writer")
	}
	manager, ok := m.routes.(platform.SelectedRouteHandoverManager)
	if !ok {
		return fmt.Errorf("platform does not support durable selected-route handover")
	}
	parkFinalizer, ok := m.routes.(platform.SelectedRouteHandoverParkFinalizer)
	if !ok {
		return fmt.Errorf("platform cannot prove and atomically finalize a restored source route")
	}
	sourceRole, err := m.bypassHandoverSourceRole()
	if err != nil {
		return err
	}
	state := m.roleState(sourceRole)
	state.applyMu.Lock()
	defer state.applyMu.Unlock()

	dir, err := m.handoverJournalDir()
	if err != nil {
		return err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return err
	}
	if !exists || journal.BypassHandover == nil || journal.BypassHandover.SourceRole != sourceRole ||
		!journal.BypassHandover.TargetKind.IsSourceOnly() ||
		journal.BypassHandover.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner ||
		journal.BypassHandover.RecoveryPhase != BypassHandoverRecoveryPhaseSourceRestorePending {
		return fmt.Errorf("committed-owner restoration has no matching durable source-restore phase")
	}
	expectedTo := config.BypassDirect
	if journal.BypassHandover.TargetKind == routing.HandoverTargetRestoreCommittedOwner {
		expectedTo = sourceRole
	}
	if journal.FromDefault != sourceRole || journal.ToDefault != expectedTo {
		return fmt.Errorf("committed-owner restoration does not match the journaled strict source policy")
	}
	if m.owner == nil {
		return fmt.Errorf("committed-owner restoration has no policy owner")
	}
	strictMode, err := config.ReadBypassModeStrict(m.owner.bypassPath())
	if err != nil {
		return fmt.Errorf("read strict owner during committed-owner restoration: %w", err)
	}
	if strictMode != sourceRole {
		return fmt.Errorf("strict owner %q does not authorize restoring source role %q", strictMode, sourceRole)
	}
	if err := m.validateBypassHandoverBinding(journal.BypassHandover, sourceRole); err != nil {
		return err
	}

	for _, intent := range intents {
		if !routing.IsHostPrefix(intent.Prefix) {
			return fmt.Errorf("cannot prove complete restored path for broad bypass prefix %s; park and fence remain", intent.Prefix)
		}
		proof, err := m.bypassHandoverJournalEntry(intent.Prefix)
		if err != nil {
			return err
		}
		if proof.SourceIdentity != intent.SourceIdentity || proof.ExpectedPark != intent.ExpectedPark ||
			proof.RestoreIdentity != intent.RestoreIdentity || proof.RestoreToadGeneration != intent.RestoreToadGeneration ||
			proof.TargetIdentity != (routing.SelectedRouteIdentity{}) {
			return fmt.Errorf("committed-owner restore identities for %s differ from the durable journal", intent.Prefix)
		}
		sourcePresent, targetPresent, parkPresent, err := m.observeBypassHandoverRows(ctx, intent)
		if err != nil {
			return err
		}
		if targetPresent {
			return fmt.Errorf("source-only handover prefix %s unexpectedly contains a target route", intent.Prefix)
		}
		if proof.ParkRemovedAfterRestore {
			if !proof.SourceRouteConfirmed || parkPresent || !sourcePresent {
				return fmt.Errorf("completed source restore proof for %s no longer matches the kernel", intent.Prefix)
			}
			continue
		}
		if !proof.SourceRouteConfirmed {
			if intent.RestoreIdentity != (routing.SelectedRouteIdentity{}) && !parkPresent {
				return fmt.Errorf("exact journal-owned park for %s is missing during TUN rebind; route fence remains closed", intent.Prefix)
			}
			if !parkPresent {
				if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, entry *BypassHandoverJournalEntry) error {
					if entry.SourceIdentity != intent.SourceIdentity || entry.ExpectedPark != intent.ExpectedPark ||
						entry.TargetIdentity != intent.TargetIdentity || entry.TargetRouteConfirmed || entry.ParkRemoved {
						return fmt.Errorf("park restoration for %s is not authorized by the durable source identities", intent.Prefix)
					}
					entry.ParkRestorePending = true
					return nil
				}); err != nil {
					return fmt.Errorf("persist source park restoration intent for %s: %w", intent.Prefix, err)
				}
				if err := m.ensureBypassHandoverParkLocked(ctx, sourceRole, intent); err != nil {
					return fmt.Errorf("restore the exact source park for %s before route recovery: %w", intent.Prefix, err)
				}
				sourcePresent, targetPresent, parkPresent, err = m.observeBypassHandoverRows(ctx, intent)
				if err != nil {
					return err
				}
				if targetPresent || !parkPresent {
					return fmt.Errorf("checkpoint-derived park restoration for %s lacks exact source protection", intent.Prefix)
				}
				if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, entry *BypassHandoverJournalEntry) error {
					if !entry.ParkRestorePending || entry.SourceIdentity != intent.SourceIdentity || entry.ExpectedPark != intent.ExpectedPark {
						return fmt.Errorf("park restoration proof for %s lost its durable phase", intent.Prefix)
					}
					entry.ParkConfirmed = true
					entry.SourceRouteAbsent = !sourcePresent
					entry.TargetRouteConfirmed = false
					entry.ParkRestorePending = false
					entry.ParkRemoved = false
					return nil
				}); err != nil {
					return fmt.Errorf("persist exact source park proof for %s: %w", intent.Prefix, err)
				}
			} else if !proof.ParkConfirmed {
				if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, entry *BypassHandoverJournalEntry) error {
					if entry.SourceIdentity != intent.SourceIdentity || entry.ExpectedPark != intent.ExpectedPark ||
						entry.TargetIdentity != intent.TargetIdentity || entry.TargetRouteConfirmed || entry.ParkRemoved {
						return fmt.Errorf("observed source park for %s conflicts with the durable restoration", intent.Prefix)
					}
					entry.ParkConfirmed = true
					entry.SourceRouteAbsent = !sourcePresent
					entry.ParkRestorePending = false
					return nil
				}); err != nil {
					return fmt.Errorf("persist observed source park proof for %s: %w", intent.Prefix, err)
				}
			}
			restoreIdentity := committedOwnerRestoreIdentity(intent)
			record, err := m.prepareCommittedOwnerRestoreRecord(ctx, sourceRole, intent)
			if err != nil {
				return err
			}
			auth, err := m.handoverWriteAuthorization(intent.Prefix, routing.HandoverWriteSourceRestore)
			if err != nil {
				return err
			}
			result, err := manager.RestoreHandoverSourceRoute(ctx, routing.SelectedRouteDesired{
				Role: sourceRole, Prefix: intent.Prefix, IfIndex: restoreIdentity.IfIndex,
			}, &record, auth)
			if err != nil {
				return fmt.Errorf("restore exact source route %s: %w", intent.Prefix, err)
			}
			if result.Verified != restoreIdentity {
				return fmt.Errorf("source route restore for %s verified a different identity", intent.Prefix)
			}
			if intent.RestoreIdentity != (routing.SelectedRouteIdentity{}) {
				current := false
				if m.roleRuntime != nil {
					if currentRuntime, ok := m.roleRuntime(sourceRole); ok &&
						currentRuntime.ToadGeneration == intent.RestoreToadGeneration &&
						currentRuntime.Toad.IfIndex == intent.RestoreIdentity.IfIndex {
						current = true
					}
				}
				if !current {
					return fmt.Errorf("source Toad generation changed while restoring %s; park and fence remain", intent.Prefix)
				}
			}
			if record.State == routing.SelectedApplying {
				if err := m.registry.MarkActive(sourceRole, intent.Prefix, result.Verified); err != nil {
					return err
				}
			}
			if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
				return err
			}
			if err := m.proveBypassHandoverRows(ctx, intent, true, false, 1); err != nil {
				return err
			}
			if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, entry *BypassHandoverJournalEntry) error {
				if entry.RestoreIdentity != intent.RestoreIdentity || entry.RestoreToadGeneration != intent.RestoreToadGeneration {
					return fmt.Errorf("restore identity for %s changed before route proof was persisted", intent.Prefix)
				}
				entry.SourceRouteAbsent = false
				entry.SourceRouteConfirmed = true
				entry.TargetRouteConfirmed = false
				entry.ParkRemoved = false
				entry.ParkRemovalPending = false
				entry.ParkRestorePending = false
				return nil
			}); err != nil {
				return fmt.Errorf("persist the restored source-route proof for %s: %w", intent.Prefix, err)
			}
		}

		proof, err = m.bypassHandoverJournalEntry(intent.Prefix)
		if err != nil {
			return err
		}
		if !proof.SourceRouteConfirmed || proof.TargetRouteConfirmed {
			return fmt.Errorf("source route %s has no durable restoration proof", intent.Prefix)
		}
		if !proof.ParkRemovalAfterRestorePending {
			if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, entry *BypassHandoverJournalEntry) error {
				if !entry.SourceRouteConfirmed || entry.ParkRemovedAfterRestore {
					return fmt.Errorf("source park removal for %s is outside its durable phase", intent.Prefix)
				}
				entry.ParkRemovalAfterRestorePending = true
				return nil
			}); err != nil {
				return fmt.Errorf("persist source park-removal intent for %s: %w", intent.Prefix, err)
			}
		}
		if record, ok := m.registryEntry(sourceRole, intent.Prefix); ok && record.Park != nil &&
			record.Park.State != routing.SelectedParkRetiring {
			if err := m.registry.MarkParkRetiring(sourceRole, intent.Prefix); err != nil {
				return err
			}
			if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
				return err
			}
		}
		auth, err := m.handoverWriteAuthorization(intent.Prefix, routing.HandoverWriteSourceParkRemoveAfterRestore)
		if err != nil {
			return err
		}
		if err := parkFinalizer.RemoveHandoverSourceParkAfterRestore(ctx, auth); err != nil {
			return fmt.Errorf("prove and remove the exact source park for %s: %w", intent.Prefix, err)
		}
		if err := m.proveBypassHandoverRows(ctx, intent, true, false, 0); err != nil {
			return err
		}
		if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, entry *BypassHandoverJournalEntry) error {
			if !entry.SourceRouteConfirmed || !entry.ParkRemovalAfterRestorePending || entry.TargetRouteConfirmed {
				return fmt.Errorf("post-removal source proof for %s lost its durable phase", intent.Prefix)
			}
			entry.ParkRemovedAfterRestore = true
			entry.ParkRemovalAfterRestorePending = false
			return nil
		}); err != nil {
			return fmt.Errorf("persist post-removal source-route proof for %s: %w", intent.Prefix, err)
		}
		if record, ok := m.registryEntry(sourceRole, intent.Prefix); ok && record.Park != nil {
			if err := m.registry.ClearPark(sourceRole, intent.Prefix); err != nil {
				return err
			}
			if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
				return err
			}
		}
	}

	dir, err = m.handoverJournalDir()
	if err != nil {
		return err
	}
	journal, exists, err = ReadProfileSwitchJournal(dir)
	if err != nil {
		return err
	}
	if !exists || journal.BypassHandover == nil || journal.ID == "" {
		return fmt.Errorf("committed-owner route restore journal disappeared before completion")
	}
	journal.BypassHandover.RecoveryPhase = BypassHandoverRecoveryPhaseSourceRestoreComplete
	journal.BypassHandover.RecoveryOutcome = BypassHandoverRecoveryOutcomeCommittedOwnerRestored
	if err := WriteProfileSwitchJournal(dir, journal); err != nil {
		return fmt.Errorf("persist completed committed-owner route restoration: %w", err)
	}
	return nil
}

func (m *SelectedRouteManager) prepareCommittedOwnerRestoreRecord(
	ctx context.Context,
	sourceRole string,
	intent BypassHandoverIntent,
) (routing.SelectedRoute, error) {
	runtime, ok := m.roleRuntime(sourceRole)
	restoreIdentity := committedOwnerRestoreIdentity(intent)
	if !ok || runtime.ToadGeneration == 0 || runtime.Toad.IfIndex != restoreIdentity.IfIndex || runtime.Toad.InterfaceName == "" ||
		(intent.RestoreIdentity != (routing.SelectedRouteIdentity{}) && runtime.ToadGeneration != intent.RestoreToadGeneration) {
		return routing.SelectedRoute{}, fmt.Errorf("source interface for %s differs from its durable restore identity or Toad generation", intent.Prefix)
	}
	record, exists := m.registryEntry(sourceRole, intent.Prefix)
	if exists && (record.Role != sourceRole || record.Zone != config.BypassList || record.Source != intent.Source ||
		(record.Desired != intent.SourceIdentity && record.Desired != restoreIdentity) ||
		(record.Owned != nil && *record.Owned != intent.SourceIdentity && *record.Owned != restoreIdentity)) {
		return routing.SelectedRoute{}, fmt.Errorf("source registry record for %s conflicts with committed-owner recovery", intent.Prefix)
	}
	if exists && record.State == routing.SelectedRetiring {
		m.registry.Remove(sourceRole, intent.Prefix)
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		exists = false
	}
	if !exists {
		if err := m.registry.Reserve(sourceRole, config.BypassList, intent.Prefix, intent.Source,
			runtime.ToadGeneration, m.routeGenerationLocked(sourceRole), runtime.Toad.InterfaceName, restoreIdentity); err != nil {
			return routing.SelectedRoute{}, err
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		record, _ = m.registryEntry(sourceRole, intent.Prefix)
	} else if record.Desired != restoreIdentity || record.ToadGeneration != runtime.ToadGeneration ||
		record.Interface != runtime.Toad.InterfaceName {
		if err := m.registry.Reserve(sourceRole, config.BypassList, intent.Prefix, intent.Source,
			runtime.ToadGeneration, m.routeGenerationLocked(sourceRole), runtime.Toad.InterfaceName, restoreIdentity); err != nil {
			return routing.SelectedRoute{}, err
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		record, _ = m.registryEntry(sourceRole, intent.Prefix)
	}
	if record.State == routing.SelectedPending {
		if err := m.registry.MarkApplying(sourceRole, intent.Prefix); err != nil {
			return routing.SelectedRoute{}, err
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		record, _ = m.registryEntry(sourceRole, intent.Prefix)
	}
	if record.State != routing.SelectedApplying && record.State != routing.SelectedActive {
		return routing.SelectedRoute{}, fmt.Errorf("source registry record for %s has unsupported recovery state %q", intent.Prefix, record.State)
	}
	if record.State == routing.SelectedActive && (record.Owned == nil || *record.Owned != restoreIdentity) {
		return routing.SelectedRoute{}, fmt.Errorf("active source registry record for %s has no exact ownership proof", intent.Prefix)
	}
	if record.Park != nil && record.Park.State == routing.SelectedParkRetiring {
		m.registry.Remove(sourceRole, intent.Prefix)
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		return m.prepareCommittedOwnerRestoreRecord(ctx, sourceRole, intent)
	}
	if record.Park == nil || record.Park.Desired != intent.ExpectedPark {
		if err := m.registry.ReservePark(sourceRole, intent.Prefix, intent.ExpectedPark, true); err != nil {
			return routing.SelectedRoute{}, err
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		record, _ = m.registryEntry(sourceRole, intent.Prefix)
	}
	if record.Park.State != routing.SelectedParkActive {
		present, err := m.routes.ObserveManagedPark(ctx, intent.Prefix, intent.ExpectedPark)
		if err != nil {
			return routing.SelectedRoute{}, err
		}
		if !present {
			return routing.SelectedRoute{}, fmt.Errorf("exact source park for %s is absent before source-route restoration", intent.Prefix)
		}
		if record.Park.State == routing.SelectedParkPending {
			if err := m.registry.MarkParkApplying(sourceRole, intent.Prefix); err != nil {
				return routing.SelectedRoute{}, err
			}
		}
		if err := m.registry.MarkParkActive(sourceRole, intent.Prefix, intent.ExpectedPark); err != nil {
			return routing.SelectedRoute{}, err
		}
		if err := m.writeCheckpoint(sourceRole, m.routeGenerationLocked(sourceRole)); err != nil {
			return routing.SelectedRoute{}, err
		}
		record, _ = m.registryEntry(sourceRole, intent.Prefix)
	}
	if record == nil {
		return routing.SelectedRoute{}, fmt.Errorf("source registry record for %s disappeared during recovery", intent.Prefix)
	}
	return *record, nil
}

// CommitBypassHandover retires the OLD owner's bypass records through the
// canonical §37.6 retirement (park retiring -> exact absence -> record
// removal -> checkpoint) for every transferred prefix (PC8B §2.2 step 8).
// The NEW owner's rows were proven by ApplyBypassToOwner's reconcile
// read-backs, so at every instant each prefix kept old route / park / new
// route protection.
func (m *SelectedRouteManager) CommitBypassHandover(ctx context.Context, oldOwner string, intents []BypassHandoverIntent) error {
	if oldOwner == "" {
		return fmt.Errorf("the bypass handover needs an explicit old owner")
	}
	state := m.roleState(oldOwner)
	state.applyMu.Lock()
	defer state.applyMu.Unlock()
	for _, intent := range intents {
		proof, err := m.bypassHandoverJournalEntry(intent.Prefix)
		if err != nil {
			return err
		}
		if proof.TargetIdentity != intent.TargetIdentity || proof.SourceIdentity != intent.SourceIdentity ||
			proof.ExpectedPark != intent.ExpectedPark {
			return fmt.Errorf("the durable handover identities for %s changed", intent.Prefix)
		}
		sourcePresent, targetPresent, parkPresent, err := m.observeBypassHandoverRows(ctx, intent)
		if err != nil {
			return err
		}
		if sourcePresent {
			return fmt.Errorf("cannot commit bypass handover for %s while the source route is present", intent.Prefix)
		}
		if proof.ParkRestorePending {
			if _, err := m.restoreBypassHandoverParkLocked(ctx, oldOwner, intent); err != nil {
				return err
			}
			return fmt.Errorf("bypass park recovery for %s was replayed; retry the handover", intent.Prefix)
		}
		if !targetPresent {
			if _, err := m.restoreBypassHandoverParkLocked(ctx, oldOwner, intent); err != nil {
				return err
			}
			return fmt.Errorf("target route %s disappeared; the exact source park was restored and the handover remains fenced", intent.Prefix)
		}
		if proof.ParkRemoved && !parkPresent {
			if err := m.retireRecordLocked(ctx, oldOwner, intent.Prefix); err != nil {
				return err
			}
			continue
		}
		if proof.ParkRemoved {
			// A park reappeared after the prior proof. Re-open the durable
			// transaction and remove it again only after the current target row
			// and the exact park have both been observed.
			if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, current *BypassHandoverJournalEntry) error {
				current.ParkRemoved = false
				current.ParkRemovalPending = false
				current.TargetRouteConfirmed = true
				return nil
			}); err != nil {
				return err
			}
			proof.ParkRemoved = false
			proof.ParkRemovalPending = false
		}
		if !parkPresent && !proof.ParkRemovalPending {
			return fmt.Errorf("the source park for %s is absent without a durable park-removal intent", intent.Prefix)
		}
		if !proof.ParkConfirmed || !proof.SourceRouteAbsent {
			return fmt.Errorf("cannot retire the park for %s before durable park and source-absence proof", intent.Prefix)
		}
		if !proof.TargetRouteConfirmed {
			if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, current *BypassHandoverJournalEntry) error {
				if current.ParkRemoved || current.ParkRestorePending || !current.ParkConfirmed || !current.SourceRouteAbsent {
					return fmt.Errorf("target-route proof for %s is not authorized by the durable handover", intent.Prefix)
				}
				current.TargetRouteConfirmed = true
				return nil
			}); err != nil {
				return err
			}
			proof.TargetRouteConfirmed = true
		}
		if !proof.ParkRemovalPending {
			if !parkPresent {
				return fmt.Errorf("park removal for %s has no exact park to retire", intent.Prefix)
			}
			if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, current *BypassHandoverJournalEntry) error {
				if !current.TargetRouteConfirmed || current.ParkRemoved || current.ParkRestorePending || current.ParkRemovalPending {
					return fmt.Errorf("park removal for %s is not authorized by a current durable target proof", intent.Prefix)
				}
				current.ParkRemovalPending = true
				return nil
			}); err != nil {
				return err
			}
		}
		record, err := m.ensureBypassHandoverSourceRecordLocked(ctx, oldOwner, intent)
		if err != nil {
			return err
		}
		if record.Park != nil && (record.Park.Desired != intent.ExpectedPark ||
			(record.Park.Owned != nil && *record.Park.Owned != intent.ExpectedPark)) {
			return fmt.Errorf("the source park registry for %s does not match the durable handover", intent.Prefix)
		}
		if record.Park == nil || (record.Park.State != routing.SelectedParkActive && record.Park.State != routing.SelectedParkRetiring) ||
			(record.Park.State == routing.SelectedParkActive && (record.Park.Owned == nil || *record.Park.Owned != intent.ExpectedPark)) {
			if err := m.ensureBypassHandoverParkLocked(ctx, oldOwner, intent); err != nil {
				return err
			}
			updated, exists := m.registryEntry(oldOwner, intent.Prefix)
			if !exists {
				return fmt.Errorf("source teardown record for %s disappeared after park restoration", intent.Prefix)
			}
			record = *updated
		}
		if record.Park == nil {
			return fmt.Errorf("the source park registry for %s is missing after recovery", intent.Prefix)
		}
		if record.Park.State != routing.SelectedParkRetiring {
			if record.Park.State != routing.SelectedParkApplying && record.Park.State != routing.SelectedParkActive {
				return fmt.Errorf("the source park for %s cannot be retired from state %q", intent.Prefix, record.Park.State)
			}
			if err := m.registry.MarkParkRetiring(oldOwner, intent.Prefix); err != nil {
				return err
			}
			if err := m.writeCheckpoint(oldOwner, m.routeGenerationLocked(oldOwner)); err != nil {
				return err
			}
			updated, exists := m.registryEntry(oldOwner, intent.Prefix)
			if !exists {
				return fmt.Errorf("source teardown record for %s disappeared after park retirement", intent.Prefix)
			}
			record = *updated
		}
		if err := m.routes.RemoveManagedPark(ctx, oldOwner, intent.Prefix, *record.Park); err != nil {
			return err
		}
		sourcePresent, targetPresent, parkPresent, err = m.observeBypassHandoverRows(ctx, intent)
		if err != nil {
			return err
		}
		if sourcePresent {
			return fmt.Errorf("the source route %s reappeared while retiring its park", intent.Prefix)
		}
		if !targetPresent {
			if _, err := m.restoreBypassHandoverParkLocked(ctx, oldOwner, intent); err != nil {
				return err
			}
			return fmt.Errorf("target route %s disappeared during park retirement; the exact source park was restored and the handover remains fenced", intent.Prefix)
		}
		if parkPresent {
			return fmt.Errorf("the exact source park for %s remains after its removal", intent.Prefix)
		}
		if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, current *BypassHandoverJournalEntry) error {
			if !current.TargetRouteConfirmed || !current.ParkRemovalPending || current.ParkRestorePending ||
				current.TargetIdentity != intent.TargetIdentity {
				return fmt.Errorf("park-removal proof for %s has no current durable target confirmation", intent.Prefix)
			}
			current.ParkRemoved = true
			current.ParkRemovalPending = false
			return nil
		}); err != nil {
			return err
		}
		// Only after the target is freshly re-read and ParkRemoved is durable may
		// the old registry record be retired. A crash before this point retains
		// the source identity needed to restore its exact park.
		if err := m.retireRecordLocked(ctx, oldOwner, intent.Prefix); err != nil {
			return err
		}
	}
	return m.writeCheckpoint(oldOwner, m.routeGenerationLocked(oldOwner))
}

func (m *SelectedRouteManager) MarkBypassHandoverRolledBack(ctx context.Context, intents []BypassHandoverIntent) error {
	for _, intent := range intents {
		if err := m.proveBypassHandoverRows(ctx, intent, true, false, 0); err != nil {
			return err
		}
		if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, proof *BypassHandoverJournalEntry) error {
			if proof.SourceIdentity != intent.SourceIdentity || proof.TargetRouteConfirmed {
				return fmt.Errorf("rollback proof for %s conflicts with the durable handover phase", intent.Prefix)
			}
			proof.SourceRouteConfirmed = true
			proof.RolledBack = true
			proof.RollbackPending = true
			proof.TargetRouteAbsent = true
			proof.ParkRemovalPending = false
			proof.ParkRestorePending = false
			proof.ParkRemoved = true
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// RollbackBypassHandoverRoutes records rollback intent before changing either
// selected row. The writer permits are derived from this durable phase and the
// exact identities captured by the handover journal.
func (m *SelectedRouteManager) RollbackBypassHandoverRoutes(ctx context.Context, intents []BypassHandoverIntent) error {
	if len(intents) == 0 {
		return nil
	}
	writer, ok := m.routes.(platform.SelectedRouteHandoverManager)
	if !ok {
		return fmt.Errorf("platform does not support fenced bypass rollback")
	}
	if m.owner == nil {
		return fmt.Errorf("the bypass handover owner is unavailable")
	}
	m.owner.mu.Lock()
	targetRole := m.owner.bypassTransition.To
	m.owner.mu.Unlock()
	if targetRole == "" {
		return fmt.Errorf("the active bypass rollback has no target role")
	}
	for _, intent := range intents {
		if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, proof *BypassHandoverJournalEntry) error {
			if proof.SourceIdentity != intent.SourceIdentity || proof.TargetIdentity != intent.TargetIdentity {
				return fmt.Errorf("rollback identity for %s differs from the durable handover", intent.Prefix)
			}
			proof.RollbackPending = true
			proof.TargetRouteAbsent = false
			return nil
		}); err != nil {
			return err
		}
	}
	for _, intent := range intents {
		sourcePresent, targetPresent, parkPresent, err := m.observeBypassHandoverRows(ctx, intent)
		if err != nil {
			return err
		}
		proof, err := m.bypassHandoverJournalEntry(intent.Prefix)
		if err != nil {
			return err
		}
		if targetPresent {
			if !proof.TargetRouteConfirmed || !parkPresent {
				return fmt.Errorf("target route %s is present without durable target and park proof", intent.Prefix)
			}
			targetAuthorization, err := m.handoverWriteAuthorization(intent.Prefix, routing.HandoverWriteTargetRemove)
			if err != nil {
				return err
			}
			if err := func() error {
				targetState := m.roleState(targetAuthorization.TargetRole)
				targetState.applyMu.Lock()
				defer targetState.applyMu.Unlock()
				authorization, err := m.handoverWriteAuthorization(intent.Prefix, routing.HandoverWriteTargetRemove)
				if err != nil {
					return err
				}
				record, exists := m.registryEntry(authorization.TargetRole, intent.Prefix)
				if !exists {
					owned := authorization.TargetIdentity
					record = &routing.SelectedRoute{Role: authorization.TargetRole, Zone: config.BypassList,
						Prefix: intent.Prefix, Desired: authorization.TargetIdentity, Owned: &owned, State: routing.SelectedRetiring}
				}
				if err := writer.RemoveHandoverTargetRoute(ctx, *record, authorization); err != nil {
					return err
				}
				if _, exists := m.registryEntry(authorization.TargetRole, intent.Prefix); exists {
					if err := m.retireRecordLocked(ctx, authorization.TargetRole, intent.Prefix); err != nil {
						return err
					}
				}
				return nil
			}(); err != nil {
				return err
			}
			if _, present, _, err := m.observeBypassHandoverRows(ctx, intent); err != nil {
				return err
			} else if present {
				return fmt.Errorf("target route %s remains after authorized rollback removal", intent.Prefix)
			}
		}
		if _, exists := m.registryEntry(targetRole, intent.Prefix); exists {
			targetState := m.roleState(targetRole)
			targetState.applyMu.Lock()
			err := m.retireRecordLocked(ctx, targetRole, intent.Prefix)
			targetState.applyMu.Unlock()
			if err != nil {
				return err
			}
		}
		if !sourcePresent && !parkPresent {
			return fmt.Errorf("source route %s is absent without its exact rollback park", intent.Prefix)
		}
		if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, current *BypassHandoverJournalEntry) error {
			current.TargetRouteConfirmed = false
			current.TargetRouteAbsent = true
			return nil
		}); err != nil {
			return err
		}
		if !sourcePresent {
			authorization, err := m.handoverWriteAuthorization(intent.Prefix, routing.HandoverWriteSourceRestore)
			if err != nil {
				return err
			}
			sourceState := m.roleState(authorization.SourceRole)
			sourceState.applyMu.Lock()
			source, exists := m.registryEntry(authorization.SourceRole, intent.Prefix)
			if !exists {
				sourceState.applyMu.Unlock()
				return fmt.Errorf("source rollback record for %s is missing", intent.Prefix)
			}
			result, err := writer.RestoreHandoverSourceRoute(ctx, routing.SelectedRouteDesired{
				Role: authorization.SourceRole, Prefix: intent.Prefix, IfIndex: authorization.SourceIdentity.IfIndex,
			}, source, authorization)
			sourceState.applyMu.Unlock()
			if err != nil {
				return err
			}
			if result.Verified != authorization.SourceIdentity {
				return fmt.Errorf("source rollback for %s verified an unexpected route identity", intent.Prefix)
			}
		}
		if err := m.updateBypassHandoverJournal(intent.Prefix, func(_ *BypassHandoverJournal, current *BypassHandoverJournalEntry) error {
			current.SourceRouteConfirmed = true
			current.TargetRouteConfirmed = false
			current.TargetRouteAbsent = true
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m *SelectedRouteManager) RemoveCompletedBypassHandoverJournal() error {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if journal.BypassHandover == nil || !journal.BypassHandover.Complete() {
		return fmt.Errorf("cannot remove an incomplete bypass handover journal")
	}
	operation := journal.Operation
	if operation == "" && journal.Schema == 1 {
		operation = ProfileSwitchOperation
	}
	if operation != BypassModeOperation {
		// A nested route phase never finalizes its profile/aggregate transaction.
		// The outer owner verifies policy and desired-state commits before cleanup.
		return nil
	}
	if err := RemoveProfileSwitchJournal(dir); err != nil {
		return err
	}
	return m.ReleaseBypassHandoverFences(journal.ID)
}

// MarkBypassHandoverDirectDrained commits the direct outcome only after fresh
// kernel observations prove every captured source route and park absent.
func (m *SelectedRouteManager) MarkBypassHandoverDirectDrained(
	ctx context.Context,
	intents []BypassHandoverIntent,
) error {
	dir, err := m.handoverJournalDir()
	if err != nil {
		return err
	}
	journal, exists, err := ReadProfileSwitchJournal(dir)
	if err != nil {
		return err
	}
	if !exists || journal.BypassHandover == nil || journal.BypassHandover.TargetKind != routing.HandoverTargetDirect {
		return fmt.Errorf("the direct bypass handover journal is missing")
	}
	if len(intents) != len(journal.BypassHandover.Entries) {
		return fmt.Errorf("the direct bypass drain does not match the durable transfer set")
	}
	for _, intent := range intents {
		sourcePresent, targetPresent, parkPresent, err := m.observeBypassHandoverRows(ctx, intent)
		if err != nil {
			return err
		}
		if sourcePresent || targetPresent || parkPresent {
			return fmt.Errorf("direct bypass drain for %s still has a source, target or park row", intent.Prefix)
		}
		if _, exists := m.registryEntry(journal.BypassHandover.SourceRole, intent.Prefix); exists {
			return fmt.Errorf("direct bypass drain for %s still has a source registry record", intent.Prefix)
		}
	}
	for index, intent := range intents {
		if err := m.updateBypassHandoverJournal(intent.Prefix, func(h *BypassHandoverJournal, entry *BypassHandoverJournalEntry) error {
			if h.TargetKind != routing.HandoverTargetDirect || entry.SourceIdentity != intent.SourceIdentity ||
				entry.ExpectedPark != intent.ExpectedPark || entry.TargetIdentity != (routing.SelectedRouteIdentity{}) {
				return fmt.Errorf("direct drain proof for %s differs from the durable handover", intent.Prefix)
			}
			entry.ParkConfirmed = true
			entry.SourceRouteAbsent = true
			entry.TargetRouteConfirmed = false
			entry.ParkRemovalPending = false
			entry.ParkRestorePending = false
			entry.SourceRouteConfirmed = false
			entry.RollbackPending = false
			entry.TargetRouteAbsent = false
			entry.RolledBack = false
			entry.ParkRemoved = true
			if index == len(intents)-1 {
				for _, current := range h.Entries {
					if !current.ParkRemoved || !current.SourceRouteAbsent || current.TargetRouteConfirmed {
						return fmt.Errorf("direct drain completion is missing proof for %s", current.Prefix)
					}
				}
				h.Outcome = BypassHandoverOutcomeDirectDrained
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
