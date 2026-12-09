//go:build windows

// Package routes is the single Windows writer for endpoint-exception and
// parking route transactions. Windows has no policy tables or ip rules: the
// endpoint exceptions are host-prefix routes that win by longest-prefix match,
// and fail-closed parking points selected traffic at the loopback interface.
// Every route this executor creates is tagged with ownedRouteProtocol so
// cleanup can never remove unrelated administrator routes.
package routes

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

// loopbackIfIndex returns the actual loopback interface index instead of the
// conventional constant: the production audit flagged the hardcode, and a
// host with a non-standard loopback ifindex would otherwise park selected
// traffic onto an interface that does not exist.
func loopbackIfIndex() uint32 {
	adapters, err := winipcfg.GetAdaptersAddresses(windows.AF_UNSPEC, winipcfg.GAAFlagDefault)
	if err == nil {
		for _, adapter := range adapters {
			if adapter.IfType == winipcfg.IfTypeSoftwareLoopback {
				return adapter.IfIndex
			}
		}
	}
	return 1
}

const (
	// ownedRouteProtocol tags every route this executor creates. Windows
	// protocol semantics are platform-native (08D1 §31.26):
	// RouteProtocolNetMgmt (3) is the managed writer's class — the Linux
	// RTPROT_STATIC (4) value is the ICMP class on Windows and never an
	// ownership tag here. A same-prefix protocol-4 row is foreign.
	ownedRouteProtocol = int(winipcfg.RouteProtocolNetMgmt)

	endpointRouteMetric = 1
	parkRouteMetric     = 42760

	// kernelTable mirrors the Linux "main" table number for snapshot rows.
	kernelTable = 254
)

// Executor serializes endpoint and parking mutations inside the process, the
// same contract the Linux netlink executor provides.
type Executor struct {
	mu             sync.Mutex
	handoverFences map[handoverFenceKey]routing.HandoverParkAuthorization
	handoverHolds  map[handoverFenceKey]routing.SelectedRouteHandoverHold
	// api is the injected IP Helper seam (08D1 §38.4): production uses
	// realWindowsRouteApi, tests script a fake and assert call order.
	api windowsRouteApi
	// selectedCache is the coherent request-path cache (§38.1).
	selectedCache       map[netip.Prefix][]routing.SelectedKernelRow
	selectedCacheReady  bool
	notifyGeneration    atomic.Uint64
	cacheGeneration     atomic.Uint64
	observationSequence atomic.Uint64
	// selectedObserver is the single live NotifyRouteChange2 registration
	// (§48.3): the subscription owns it and its cancellation closes the
	// stream after unregistering exactly once.
	selectedObserver *selectedObserverSubscription
}

type handoverFenceKey struct {
	operationID string
	prefix      netip.Prefix
}

// NewExecutor returns one shared executor usable as both RouteManager and
// routing.Executor.
func NewExecutor() *Executor {
	return &Executor{api: realWindowsRouteApi{}}
}

// platform seams for deterministic tests.
var (
	routeTable  = winipcfg.GetIPForwardTable2
	createRoute = func(row *winipcfg.MibIPforwardRow2) error { return row.Create() }
	deleteRoute = func(row *winipcfg.MibIPforwardRow2) error { return row.Delete() }
	unicastAddr = func(family winipcfg.AddressFamily, ifIndex uint32) (netip.Addr, error) {
		addresses, err := winipcfg.GetUnicastIPAddressTable(family)
		if err != nil {
			return netip.Addr{}, err
		}
		for i := range addresses {
			row := &addresses[i]
			if row.InterfaceIndex != ifIndex || row.SkipAsSource || row.DadState != winipcfg.DadStatePreferred {
				continue
			}
			if addr := row.Address.Addr(); addr.IsValid() {
				return addr, nil
			}
		}
		return netip.Addr{}, fmt.Errorf("interface %d has no usable source address", ifIndex)
	}
)

// Apply runs one transaction. Operations are applied in order; a failed
// operation aborts the rest exactly like the Linux executor.
func (e *Executor) Apply(_ context.Context, tx routing.Transaction) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, op := range tx.Operations {
		if err := e.applyOperation(op); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) ArmSelectedRouteHandoverFence(_ context.Context, authorization routing.HandoverParkAuthorization) error {
	if err := validateHandoverFence(authorization); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.handoverFences == nil {
		e.handoverFences = make(map[handoverFenceKey]routing.HandoverParkAuthorization)
	}
	key := handoverFenceKey{operationID: authorization.OperationID, prefix: authorization.Prefix}
	for existingKey, existing := range e.handoverFences {
		if existingKey == key {
			if !sameHandoverFence(existing, authorization) {
				if !canUpgradeHandoverFence(existing, authorization) {
					return fmt.Errorf("handover fence for %s changed its durable identity", authorization.Prefix)
				}
				e.handoverFences[key] = authorization
			}
			return nil
		}
		if existing.Prefix == authorization.Prefix {
			return fmt.Errorf("route identity for %s is already fenced by operation %s", authorization.Prefix, existing.OperationID)
		}
	}
	for key := range e.handoverHolds {
		if key.prefix == authorization.Prefix {
			return fmt.Errorf("route identity for %s is held by completed handover %s", authorization.Prefix, key.operationID)
		}
	}
	e.handoverFences[key] = authorization
	return nil
}

func (e *Executor) SetSelectedRouteHandoverHold(_ context.Context, previous *routing.SelectedRouteHandoverHold, next routing.SelectedRouteHandoverHold) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if previous != nil {
		if err := previous.Validate(); err != nil {
			return fmt.Errorf("previous selected-route handover hold: %w", err)
		}
		if previous.OriginOperationID != next.OriginOperationID || previous.StopRequestID != next.StopRequestID ||
			previous.Revision != next.Revision || previous.ActivationID != next.ActivationID ||
			previous.ModeGeneration != next.ModeGeneration || previous.Zone != next.Zone ||
			previous.SourceZone != next.SourceZone || previous.SourceRole != next.SourceRole ||
			previous.TargetKind != next.TargetKind || previous.TargetRole != next.TargetRole ||
			!sameWindowsHandoverHoldEntries(previous.Entries, next.Entries) {
			return fmt.Errorf("selected-route handover hold rebind changed its proof identity or narrowed its native-key set")
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.handoverHolds == nil {
		e.handoverHolds = make(map[handoverFenceKey]routing.SelectedRouteHandoverHold)
	}

	if previous != nil {
		oldCount, nextCount := 0, 0
		for key, hold := range e.handoverHolds {
			if key.operationID == previous.OperationID {
				entry, ok := windowsHandoverHoldEntry(*previous, key.prefix)
				if !ok || !sameWindowsHandoverHold(hold, *previous) || hold.OperationID != key.operationID || entry.Prefix != key.prefix {
					return fmt.Errorf("previous selected-route handover hold %s is changed", key.prefix)
				}
				oldCount++
			}
			if key.operationID == next.OperationID {
				if !sameWindowsHandoverHold(hold, next) {
					return fmt.Errorf("successor selected-route handover hold %s is changed", key.prefix)
				}
				if _, ok := windowsHandoverHoldEntry(next, key.prefix); !ok {
					return fmt.Errorf("successor selected-route handover hold has an unjournaled native key %s", key.prefix)
				}
				nextCount++
			}
		}
		if nextCount == len(next.Entries) && oldCount == 0 {
			for key := range e.handoverFences {
				if key.prefixMatchesWindowsHold(next) {
					return fmt.Errorf("writer fence %s coexists with its deny-only hold", key.operationID)
				}
			}
			for key := range e.handoverHolds {
				if key.operationID != next.OperationID && key.prefixMatchesWindowsHold(next) {
					return fmt.Errorf("deny-only hold %s conflicts with operation %s", key.prefix, key.operationID)
				}
			}
			return nil
		}
		if nextCount != 0 && nextCount != len(next.Entries) {
			return fmt.Errorf("successor selected-route handover hold is only partially installed")
		}
		if oldCount != 0 && oldCount != len(previous.Entries) {
			return fmt.Errorf("previous selected-route handover hold is only partially installed")
		}
		if oldCount == len(previous.Entries) {
			for _, entry := range previous.Entries {
				delete(e.handoverHolds, handoverFenceKey{operationID: previous.OperationID, prefix: entry.Prefix})
			}
		} else {
			// A checked durable receipt is also the restart authority. If neither
			// generation is resident, restore the successor hold directly; exact
			// stale writer fences are converted below under the same lock.
			for key, auth := range e.handoverFences {
				if key.operationID != previous.OperationID {
					if key.prefixMatchesWindowsHold(next) {
						return fmt.Errorf("another writer fence owns protected prefix %s", key.prefix)
					}
					continue
				}
				entry, ok := windowsHandoverHoldEntry(*previous, key.prefix)
				if !ok || !windowsHandoverHoldMatchesWriter(*previous, entry, auth) || auth.PermitRevision+1 != next.Revision {
					return fmt.Errorf("writer fence for %s does not match the durable handover receipt", key.prefix)
				}
				delete(e.handoverFences, key)
			}
		}
		for key := range e.handoverFences {
			if key.prefixMatchesWindowsHold(next) {
				return fmt.Errorf("another writer fence owns a protected prefix during hold installation")
			}
		}
		for key := range e.handoverHolds {
			if key.prefixMatchesWindowsHold(next) && key.operationID != previous.OperationID {
				return fmt.Errorf("another deny-only hold owns a protected prefix during hold installation")
			}
		}
	} else {
		writerKeys := make([]handoverFenceKey, 0)
		for key, auth := range e.handoverFences {
			if key.operationID != next.OperationID {
				if key.prefixMatchesWindowsHold(next) {
					return fmt.Errorf("selected-route handover hold conflicts with writer operation %s", key.operationID)
				}
				continue
			}
			entry, ok := windowsHandoverHoldEntry(next, key.prefix)
			if !ok || !windowsHandoverHoldMatchesWriter(next, entry, auth) || auth.PermitRevision+1 != next.Revision {
				return fmt.Errorf("writer fence for %s does not match the durable handover receipt", key.prefix)
			}
			writerKeys = append(writerKeys, key)
		}
		if len(writerKeys) != 0 && len(writerKeys) != len(next.Entries) {
			return fmt.Errorf("completed handover has only %d of %d matching writer fences", len(writerKeys), len(next.Entries))
		}
		for key, hold := range e.handoverHolds {
			if key.operationID == next.OperationID {
				if !sameWindowsHandoverHold(hold, next) {
					return fmt.Errorf("selected-route handover hold %s changed its durable identity", key.prefix)
				}
				continue
			}
			if key.prefixMatchesWindowsHold(next) {
				return fmt.Errorf("selected-route handover hold conflicts with operation %s", key.operationID)
			}
		}
		for _, key := range writerKeys {
			delete(e.handoverFences, key)
		}
	}
	for _, entry := range next.Entries {
		e.handoverHolds[handoverFenceKey{operationID: next.OperationID, prefix: entry.Prefix}] = next
	}
	return nil
}

func (e *Executor) ReleaseSelectedRouteHandoverHold(_ context.Context, hold routing.SelectedRouteHandoverHold) error {
	if err := hold.Validate(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, entry := range hold.Entries {
		key := handoverFenceKey{operationID: hold.OperationID, prefix: entry.Prefix}
		current, ok := e.handoverHolds[key]
		if !ok || !sameWindowsHandoverHold(current, hold) {
			return fmt.Errorf("selected-route handover hold %s does not match its finalization identity", entry.Prefix)
		}
	}
	for key := range e.handoverHolds {
		if key.operationID == hold.OperationID {
			if _, ok := windowsHandoverHoldEntry(hold, key.prefix); !ok {
				return fmt.Errorf("selected-route handover hold has an unjournaled native key %s", key.prefix)
			}
		}
	}
	for _, entry := range hold.Entries {
		delete(e.handoverHolds, handoverFenceKey{operationID: hold.OperationID, prefix: entry.Prefix})
	}
	return nil
}

func sameWindowsHandoverHold(left, right routing.SelectedRouteHandoverHold) bool {
	return left.OperationID == right.OperationID && left.OriginOperationID == right.OriginOperationID &&
		left.StopRequestID == right.StopRequestID && left.Revision == right.Revision &&
		left.ActivationID == right.ActivationID && left.ModeGeneration == right.ModeGeneration &&
		left.Zone == right.Zone && left.SourceZone == right.SourceZone && left.SourceRole == right.SourceRole &&
		left.TargetKind == right.TargetKind && left.TargetRole == right.TargetRole &&
		sameWindowsHandoverHoldEntries(left.Entries, right.Entries)
}

func sameWindowsHandoverHoldEntries(left, right []routing.SelectedRouteHandoverHoldEntry) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func windowsHandoverHoldEntry(hold routing.SelectedRouteHandoverHold, prefix netip.Prefix) (routing.SelectedRouteHandoverHoldEntry, bool) {
	for _, entry := range hold.Entries {
		if entry.Prefix == prefix {
			return entry, true
		}
	}
	return routing.SelectedRouteHandoverHoldEntry{}, false
}

func windowsHandoverHoldMatchesWriter(hold routing.SelectedRouteHandoverHold, entry routing.SelectedRouteHandoverHoldEntry, auth routing.HandoverParkAuthorization) bool {
	return auth.OperationID == hold.OperationID && auth.ActivationID == hold.ActivationID &&
		auth.ModeGeneration == hold.ModeGeneration && auth.Zone == hold.Zone && auth.SourceZone == hold.SourceZone &&
		auth.Prefix == entry.Prefix && auth.LookupDestination == entry.Prefix.Addr() &&
		auth.SourceRole == hold.SourceRole && auth.TargetKind == hold.TargetKind && auth.TargetRole == hold.TargetRole &&
		auth.RecoveryAction == "" && auth.WriteAction == "" && auth.SourceIdentity == entry.SourceIdentity &&
		auth.ParkIdentity == entry.ParkIdentity && auth.TargetIdentity == entry.TargetIdentity &&
		!auth.SourceRouteAbsent && !auth.SourceRouteConfirmed && !auth.ParkRemovalAfterRestorePending && !auth.RollbackPending
}

func (key handoverFenceKey) prefixMatchesWindowsHold(hold routing.SelectedRouteHandoverHold) bool {
	_, ok := windowsHandoverHoldEntry(hold, key.prefix)
	return ok
}

func (e *Executor) ReleaseSelectedRouteHandoverFence(_ context.Context, operationID string) error {
	if operationID == "" {
		return fmt.Errorf("handover fence release requires an operation id")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for key := range e.handoverFences {
		if key.operationID == operationID {
			delete(e.handoverFences, key)
		}
	}
	return nil
}

func validateHandoverFence(authorization routing.HandoverParkAuthorization) error {
	sourceOnlyTarget := authorization.TargetKind.IsSourceOnly()
	if authorization.OperationID == "" || authorization.ActivationID == "" ||
		authorization.ModeGeneration == 0 || authorization.PermitRevision == 0 ||
		authorization.Zone == "" || authorization.SourceZone == "" ||
		authorization.SourceRole == "" || (sourceOnlyTarget && authorization.TargetRole != "") ||
		(!sourceOnlyTarget && authorization.TargetRole == "") ||
		!authorization.Prefix.IsValid() || authorization.Prefix != authorization.Prefix.Masked() {
		return fmt.Errorf("selected-route handover fence has incomplete identity")
	}
	if authorization.TargetKind != "" && authorization.TargetKind != routing.HandoverTargetRole && !sourceOnlyTarget {
		return fmt.Errorf("selected-route handover fence has unknown target kind %q", authorization.TargetKind)
	}
	if authorization.RecoveryAction != "" && authorization.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner {
		return fmt.Errorf("selected-route handover fence has unknown recovery action %q", authorization.RecoveryAction)
	}
	if authorization.TargetKind == routing.HandoverTargetRestoreCommittedOwner &&
		authorization.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner {
		return fmt.Errorf("committed-owner restore target has no restricted recovery action")
	}
	if authorization.RecoveryAction != "" && !sourceOnlyTarget {
		return fmt.Errorf("selected-route recovery action is valid only for a source-only target")
	}
	if err := authorization.SourceIdentity.Validate(authorization.Prefix); err != nil {
		return fmt.Errorf("selected-route handover source fence: %w", err)
	}
	if sourceOnlyTarget {
		if authorization.TargetIdentity != (routing.SelectedRouteIdentity{}) {
			return fmt.Errorf("source-only handover fence contains a target route identity")
		}
	} else if err := authorization.TargetIdentity.Validate(authorization.Prefix); err != nil {
		return fmt.Errorf("selected-route handover target fence: %w", err)
	}
	if authorization.RestoreIdentity != (routing.SelectedRouteIdentity{}) {
		if authorization.RecoveryAction != routing.HandoverRecoveryRestoreCommittedOwner || !sourceOnlyTarget {
			return fmt.Errorf("restore identity is valid only for source-only committed-owner recovery")
		}
		if err := authorization.RestoreIdentity.Validate(authorization.Prefix); err != nil {
			return fmt.Errorf("selected-route handover restore fence: %w", err)
		}
		if authorization.RestoreToadGeneration == 0 {
			return fmt.Errorf("selected-route handover restore fence has no Toad generation")
		}
	} else if authorization.RestoreToadGeneration != 0 {
		return fmt.Errorf("selected-route handover restore fence has a generation without identity")
	}
	if err := authorization.ParkIdentity.Validate(authorization.Prefix); err != nil {
		return fmt.Errorf("selected-route handover park fence: %w", err)
	}
	if !sourceOnlyTarget && authorization.SourceIdentity == authorization.TargetIdentity {
		return fmt.Errorf("selected-route handover source and target identities are indistinguishable")
	}
	return nil
}

func sameHandoverFence(left, right routing.HandoverParkAuthorization) bool {
	return left.OperationID == right.OperationID && left.ActivationID == right.ActivationID &&
		left.ModeGeneration == right.ModeGeneration && left.Zone == right.Zone && left.SourceZone == right.SourceZone &&
		left.PermitRevision == right.PermitRevision && left.RecoveryAction == right.RecoveryAction &&
		left.Prefix == right.Prefix && left.SourceRole == right.SourceRole && left.TargetRole == right.TargetRole &&
		left.TargetKind == right.TargetKind && left.SourceIdentity == right.SourceIdentity && left.ParkIdentity == right.ParkIdentity &&
		left.TargetIdentity == right.TargetIdentity && left.RestoreIdentity == right.RestoreIdentity &&
		left.RestoreToadGeneration == right.RestoreToadGeneration
}

func canUpgradeHandoverFence(old, next routing.HandoverParkAuthorization) bool {
	directRestore := old.OperationID == next.OperationID && old.ActivationID == next.ActivationID &&
		old.ModeGeneration == next.ModeGeneration && old.Zone == next.Zone && old.SourceZone == next.SourceZone &&
		old.PermitRevision+1 == next.PermitRevision && old.RecoveryAction == "" &&
		next.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner &&
		old.TargetKind == routing.HandoverTargetDirect && next.TargetKind == routing.HandoverTargetDirect &&
		old.TargetRole == "" && next.TargetRole == "" && old.Prefix == next.Prefix &&
		old.SourceRole == next.SourceRole && old.SourceIdentity == next.SourceIdentity &&
		old.ParkIdentity == next.ParkIdentity && old.TargetIdentity == (routing.SelectedRouteIdentity{}) &&
		next.TargetIdentity == (routing.SelectedRouteIdentity{})
	rebindRestore := old.OperationID == next.OperationID && old.ActivationID == next.ActivationID &&
		old.ModeGeneration == next.ModeGeneration && old.Zone == next.Zone && old.SourceZone == next.SourceZone &&
		old.PermitRevision+1 == next.PermitRevision &&
		old.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner &&
		next.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner &&
		old.TargetKind == next.TargetKind && old.TargetKind.IsSourceOnly() &&
		old.TargetRole == "" && next.TargetRole == "" && old.Prefix == next.Prefix &&
		old.SourceRole == next.SourceRole && old.SourceIdentity == next.SourceIdentity &&
		old.ParkIdentity == next.ParkIdentity &&
		old.TargetIdentity == (routing.SelectedRouteIdentity{}) && next.TargetIdentity == (routing.SelectedRouteIdentity{}) &&
		next.RestoreIdentity != (routing.SelectedRouteIdentity{}) && next.RestoreToadGeneration != 0 &&
		(old.RestoreIdentity != next.RestoreIdentity || old.RestoreToadGeneration != next.RestoreToadGeneration)
	return directRestore || rebindRestore
}

func (e *Executor) requireHandoverPermit(authorization routing.HandoverParkAuthorization, action routing.HandoverRouteWriteAction) error {
	key := handoverFenceKey{operationID: authorization.OperationID, prefix: authorization.Prefix}
	fence, ok := e.handoverFences[key]
	if !ok || !sameHandoverFence(fence, authorization) {
		return fmt.Errorf("selected-route handover %s has no matching writer fence", authorization.Prefix)
	}
	if authorization.WriteAction != action {
		return fmt.Errorf("selected-route handover %s permit %q does not authorize %q", authorization.Prefix, authorization.WriteAction, action)
	}
	if authorization.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner &&
		action != routing.HandoverWriteSourceRestore && action != routing.HandoverWriteSourceParkRemoveAfterRestore {
		return fmt.Errorf("committed-owner recovery permit authorizes only source restoration and its proven park removal")
	}
	if authorization.RecoveryAction == "" && action == routing.HandoverWriteSourceRestore &&
		authorization.TargetKind == routing.HandoverTargetDirect {
		return fmt.Errorf("direct source restoration has no committed-owner recovery permit")
	}
	needsRollback := action == routing.HandoverWriteSourceRestore || action == routing.HandoverWriteTargetRemove
	committedOwnerRestore := action == routing.HandoverWriteSourceRestore &&
		authorization.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner
	if needsRollback && !authorization.RollbackPending && !committedOwnerRestore {
		return fmt.Errorf("selected-route handover %s rollback write has no durable rollback phase", authorization.Prefix)
	}
	return nil
}

func (e *Executor) denyFencedRouteMutation(prefix netip.Prefix, identity routing.SelectedRouteIdentity) error {
	for _, fence := range e.handoverFences {
		if fence.Prefix == prefix {
			// A same-prefix writer can replace a selected row with a different
			// native identity. Keep the whole protected prefix closed to ordinary
			// route mutations; the operation permit still binds the exact row.
			_ = identity
			return fmt.Errorf("selected route prefix %s is fenced by handover operation %s", prefix, fence.OperationID)
		}
	}
	for key := range e.handoverHolds {
		if key.prefix == prefix {
			_ = identity
			return fmt.Errorf("selected route prefix %s is held deny-only by completed handover %s", prefix, key.operationID)
		}
	}
	return nil
}

func (e *Executor) applyOperation(op routing.Operation) error {
	switch op.Kind {
	case "rule", "delete-rule":
		// Windows has no policy rules; planners must not emit them here.
		return fmt.Errorf("policy rules do not exist on windows: %s %s", op.Kind, op.Prefix)
	case "delete-route", "delete-park":
		row, err := e.rowForOperation(op)
		if err != nil {
			return err
		}
		if op.Kind == "delete-route" {
			if err := e.denyFencedOperation(op, row); err != nil {
				return err
			}
		}
		if err := e.api.deleteRoute(&row); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
			return fmt.Errorf("delete %s on windows: %w", op.Prefix, err)
		}
		return nil
	case "park":
		row, err := e.rowForOperation(op)
		if err != nil {
			return err
		}
		if err := e.api.createRoute(&row); err != nil {
			if errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
				return nil
			}
			return fmt.Errorf("park %s on windows: %w", op.Prefix, err)
		}
		return nil
	default: // route, unreachable
		row, err := e.rowForOperation(op)
		if err != nil {
			return err
		}
		if op.Kind == "route" {
			if err := e.denyFencedOperation(op, row); err != nil {
				return err
			}
		}
		if err := e.api.createRoute(&row); err != nil {
			if errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
				// Replace semantics: drop the stale row and recreate it with
				// the desired parameters so repeated recovery never drifts.
				if derr := e.api.deleteRoute(&row); derr == nil || errors.Is(derr, windows.ERROR_NOT_FOUND) {
					if cerr := e.api.createRoute(&row); cerr != nil && !errors.Is(cerr, windows.ERROR_OBJECT_ALREADY_EXISTS) {
						return fmt.Errorf("replace %s on windows: %w", op.Prefix, cerr)
					}
				}
				return nil
			}
			return fmt.Errorf("apply %s on windows: %w", op.Prefix, err)
		}
		return nil
	}
}

func (e *Executor) denyFencedOperation(op routing.Operation, row winipcfg.MibIPforwardRow2) error {
	prefix, err := netip.ParsePrefix(op.Prefix)
	if err != nil {
		return err
	}
	protocol := op.Protocol
	if protocol == 0 {
		protocol = int(row.Protocol)
	}
	identity := routing.SelectedRouteIdentity{
		Table: op.Table, IfIndex: int(row.InterfaceIndex), NextHop: op.Gateway,
		Protocol: protocol, Metric: row.Metric, InterfaceLuid: uint64(row.InterfaceLUID),
	}
	return e.denyFencedRouteMutation(prefix, identity)
}

// ReconcileEndpointPolicy installs the endpoint host routes on the physical
// underlay interface. Windows needs no sentinel unreachable defaults and no
// policy rules: a /32 (or /128) host route always wins the longest-prefix
// match over any default route. Routes already present with identical
// parameters are left untouched, so repeated recovery is a no-op.
func (e *Executor) ReconcileEndpointPolicy(_ context.Context, p endpoint.Policy) error {
	if !p.Valid() {
		return fmt.Errorf("invalid endpoint policy")
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	current, err := e.snapshotUnlocked()
	if err != nil {
		return err
	}
	for _, route := range p.Routes {
		if !routing.IsHostPrefix(route.Prefix) || route.IfIndex <= 0 {
			return fmt.Errorf("invalid endpoint route")
		}
		metric := route.Metric
		if metric == 0 {
			metric = endpointRouteMetric
		}
		op := routing.Operation{
			Kind:     "route",
			Prefix:   route.Prefix.String(),
			Table:    kernelTable,
			IfIndex:  route.IfIndex,
			Metric:   metric,
			Protocol: ownedRouteProtocol,
		}
		if route.Prefix.Addr().Is6() {
			op.Family = 6
		} else {
			op.Family = 4
		}
		if route.Gateway.IsValid() {
			op.Gateway = route.Gateway.String()
		}
		if !containsRoute(current.Routes, op) {
			if err := e.applyOperation(op); err != nil {
				return err
			}
		}
	}
	return nil
}

// RemoveEndpointPolicy deletes exactly the routes this package owns for the
// policy's prefixes. Unrelated administrator routes — including owned routes
// for other prefixes — are never touched.
func (e *Executor) RemoveEndpointPolicy(_ context.Context, p endpoint.Policy) error {
	if !p.Valid() {
		return fmt.Errorf("invalid endpoint policy")
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	current, err := e.snapshotUnlocked()
	if err != nil {
		return err
	}
	for _, route := range p.Routes {
		for _, existing := range current.Routes {
			if existing.Prefix != route.Prefix.String() || existing.Protocol != ownedRouteProtocol {
				continue
			}
			if route.IfIndex > 0 && existing.IfIndex != route.IfIndex {
				continue
			}
			if err := e.applyOperation(routing.Operation{
				Kind:     "delete-route",
				Prefix:   existing.Prefix,
				IfIndex:  existing.IfIndex,
				Metric:   existing.Metric,
				Protocol: existing.Protocol,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// ApplyParking mirrors the Linux parking semantics: host prefixes of the
// selected traffic are held by high-metric loopback routes while the
// transport is unavailable, so nothing leaks through the physical default.
func (e *Executor) ApplyParking(ctx context.Context, p parking.DesiredState) error {
	ops := make([]routing.Operation, 0, len(p.Prefixes))
	for _, prefix := range p.Prefixes {
		if !routing.IsHostPrefix(prefix) {
			continue
		}
		ops = append(ops, routing.Operation{
			Kind:     "park",
			Prefix:   prefix.String(),
			Table:    kernelTable,
			Metric:   parkRouteMetric,
			Protocol: ownedRouteProtocol,
		})
	}
	return e.Apply(ctx, routing.Transaction{Role: p.Role, Operations: ops})
}

// Selected-route reconciliation (08D §6). Ownership rules are the shared
// platform planner's; the I/O goes through the same tagged operations every
// other mutation uses, so table 51890 traffic and foreign rows are untouchable.

// selectedRowsFor projects same-prefix main-table rows onto the shared
// exact row model (08D1 section 9). The writer's deterministic loopback park
// shape (main table, loopback next hop of the matching family, the writer
// protocol and the managed park metric) projects to SelectedKernelPark; a
// normal forwarding row that is fully representable projects to
// SelectedKernelRoute; anything else becomes SelectedKernelForeign and is
// never dropped. Ownership is decided later by exact comparison against the
// persisted transaction state; the current loopbackIfIndex is never an
// ownership proof.
func selectedRowsFor(current *routing.KernelState, prefix netip.Prefix) []routing.SelectedKernelRow {
	rows := make([]routing.SelectedKernelRow, 0, 2)
	for _, row := range current.Routes {
		if row.Kind != "route" || row.Prefix != prefix.String() || row.Table != kernelTable {
			continue
		}
		description := fmt.Sprintf("ifindex %d gw %s proto %d metric %d", row.IfIndex, row.Gateway, row.Protocol, row.Metric)
		hop := netip.Addr{}
		if row.Gateway != "" {
			if parsed, err := netip.ParseAddr(row.Gateway); err == nil {
				hop = parsed
			}
		}
		if row.Protocol == ownedRouteProtocol && row.Metric == parkRouteMetric &&
			hop.IsValid() && hop.IsLoopback() {
			rows = append(rows, routing.SelectedKernelRow{
				Kind: routing.SelectedKernelPark,
				Park: routing.SelectedParkIdentity{
					Kind:          routing.SelectedParkLoopback,
					Table:         kernelTable,
					IfIndex:       row.IfIndex,
					NextHop:       hop.String(),
					Protocol:      row.Protocol,
					Metric:        row.Metric,
					InterfaceLuid: row.InterfaceLuid,
				},
				Description:         description,
				MayBeSelectedWriter: row.Protocol == ownedRouteProtocol,
			})
			continue
		}
		identity := routing.SelectedRouteIdentity{
			Table:         kernelTable,
			IfIndex:       row.IfIndex,
			Protocol:      row.Protocol,
			Metric:        row.Metric,
			InterfaceLuid: row.InterfaceLuid,
		}
		if hop.IsValid() {
			identity.NextHop = hop.String()
		}
		// §31.26: the managed writer's class is NetMgmt(3); a same-prefix
		// row with any other protocol (including Linux's static(4), which is
		// the ICMP class here) is foreign even when every other field
		// matches. Pre-schema2 protocol-4 rows are never adopted; the
		// upgrade choreography drains them.
		if identity.Validate(prefix) != nil || identity.Protocol != ownedRouteProtocol {
			rows = append(rows, routing.SelectedKernelRow{
				Kind: routing.SelectedKernelForeign, Description: description,
				MayBeSelectedWriter: row.Protocol == ownedRouteProtocol,
			})
			continue
		}
		rows = append(rows, routing.SelectedKernelRow{
			Kind: routing.SelectedKernelRoute, Route: identity, Description: description,
			MayBeSelectedWriter: row.Protocol == ownedRouteProtocol,
		})
	}
	return rows
}

func selectedRouteOperation(prefix netip.Prefix, identity routing.SelectedRouteIdentity) routing.Operation {
	op := routing.Operation{
		Kind:          "route",
		Prefix:        prefix.String(),
		Table:         identity.Table,
		IfIndex:       identity.IfIndex,
		Metric:        identity.Metric,
		Protocol:      identity.Protocol,
		InterfaceLuid: identity.InterfaceLuid,
	}
	if identity.NextHop != "" {
		op.Gateway = identity.NextHop
	}
	return op
}

func deleteRouteOperation(prefix netip.Prefix, identity routing.SelectedRouteIdentity) routing.Operation {
	return routing.Operation{
		Kind:          "delete-route",
		Prefix:        prefix.String(),
		Table:         identity.Table,
		IfIndex:       identity.IfIndex,
		Metric:        identity.Metric,
		Protocol:      identity.Protocol,
		Gateway:       identity.NextHop,
		InterfaceLuid: identity.InterfaceLuid,
	}
}

// NormalizeSelectedRoute builds the same row actual Create uses and projects
// the exact identity without mutation (08D1 section 4.1). Windows on-link
// rows keep their concrete next-hop representation; scope is 0 and the
// platform protocol value follows the writer (31.26 moves it to NetMgmt in
// stage 3A).
func (e *Executor) NormalizeSelectedRoute(_ context.Context, desired routing.SelectedRouteDesired) (routing.SelectedRouteIdentity, error) {
	if !desired.Prefix.IsValid() || desired.Prefix != desired.Prefix.Masked() {
		return routing.SelectedRouteIdentity{}, fmt.Errorf("selected route prefix %v is not canonical", desired.Prefix)
	}
	if desired.IfIndex <= 0 {
		return routing.SelectedRouteIdentity{}, fmt.Errorf("selected route %v has no interface", desired.Prefix)
	}
	identity := routing.SelectedRouteIdentity{
		Table:    kernelTable,
		IfIndex:  desired.IfIndex,
		Protocol: ownedRouteProtocol,
		Metric:   0,
	}
	if luid, err := e.api.luidFromIndex(uint32(desired.IfIndex)); err == nil {
		identity.InterfaceLuid = luid
	}
	if desired.Gateway.IsValid() {
		identity.NextHop = desired.Gateway.String()
	}
	return identity, nil
}

// PreflightSelectedRoute reads the current rows through the executor
// snapshot and applies the shared planner rules before the Applying
// checkpoint (08D1 §4.2). The selectedCache of §9.1 replaces the direct
// snapshot in stage 3A.
func (e *Executor) PreflightSelectedRoute(_ context.Context, prefix netip.Prefix, _ routing.SelectedRouteIdentity, record *routing.SelectedRoute) error {
	rows, err := e.cachedSelectedRowsLocked(prefix)
	if err != nil {
		return err
	}
	_, err = routing.PlanSelectedRoute(rows, record)
	return err
}

// ReconcileSelectedRoute makes the kernel row for one registered destination
// match the desired route exactly. record is the registry record; nil makes
// every same-prefix row foreign. ERROR_OBJECT_ALREADY_EXISTS is re-read and
// classified, never broad deletion.
func (e *Executor) ReconcileSelectedRoute(_ context.Context, desired routing.SelectedRouteDesired, record *routing.SelectedRoute) (routing.SelectedReconcileResult, error) {
	if !desired.Prefix.IsValid() || desired.Prefix != desired.Prefix.Masked() {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route prefix %v is not canonical", desired.Prefix)
	}
	if desired.IfIndex <= 0 {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route %v has no interface", desired.Prefix)
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	rows, err := e.cachedSelectedRowsLocked(desired.Prefix)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	action, err := routing.PlanSelectedRoute(rows, record)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	if record == nil {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route %v is not registered", desired.Prefix)
	}
	if action != routing.SelectedActionNone {
		if err := e.denyFencedRouteMutation(desired.Prefix, record.Desired); err != nil {
			return routing.SelectedReconcileResult{}, err
		}
	}
	mutated := false
	switch action {
	case routing.SelectedActionNone:
		// Nothing to do; the read-back below still proves the exact row.
	case routing.SelectedActionAdd:
		// §38.3: the selected path never rides applyOperation's generic
		// broad EEXIST replacement — the create goes straight through the
		// API seam and EEXIST is classified, never replaced.
		row, rowErr := e.rowForOperation(selectedRouteOperation(desired.Prefix, record.Desired))
		if rowErr != nil {
			return routing.SelectedReconcileResult{}, rowErr
		}
		if err := e.api.createRoute(&row); err != nil {
			if errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
				if cerr := e.classifyEEXIST(desired, record); cerr != nil {
					return routing.SelectedReconcileResult{}, cerr
				}
				return routing.SelectedReconcileResult{Mutated: true, Verified: record.Desired}, nil
			}
			return routing.SelectedReconcileResult{}, err
		}
		mutated = true
	case routing.SelectedActionReplace:
		// §38.2: desired-first replacement. Create/verify the exact Desired
		// BEFORE deleting the exact previous Owned — a forwarding hole never
		// opens while the ifindex/gateway identity moves. Same §38.3 rule:
		// the create bypasses the generic broad EEXIST replacement.
		row, rowErr := e.rowForOperation(selectedRouteOperation(desired.Prefix, record.Desired))
		if rowErr != nil {
			return routing.SelectedReconcileResult{}, rowErr
		}
		if err := e.api.createRoute(&row); err != nil {
			if errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
				// Desired may already be present beside the stale Owned.
				if err := e.classifyEEXIST(desired, record); err != nil {
					return routing.SelectedReconcileResult{}, err
				}
			} else {
				return routing.SelectedReconcileResult{}, err
			}
		} else {
			mutated = true
		}
		if record.Owned != nil && *record.Owned != record.Desired {
			// Delete only the exact previous Owned, never a broad
			// same-prefix sweep (§38.2): the persisted identity builds the
			// delete row directly through the API seam.
			oldRow, oldErr := e.rowForOperation(deleteRouteOperation(desired.Prefix, *record.Owned))
			if oldErr != nil {
				return routing.SelectedReconcileResult{}, oldErr
			}
			if err := e.api.deleteRoute(&oldRow); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
				return routing.SelectedReconcileResult{}, err
			}
			mutated = true
		}
	}

	// Read back: exactly one Desired row with no stale/foreign row proves
	// success. A local mutation re-proves through one coherent refresh
	// (§38.1); a None verdict on a coherent cache IS the exact-row proof —
	// converged duplicates perform zero FIB scans (§38.1).
	afterRows := rows
	if mutated {
		refreshed, err := e.refreshAfterLocalMutationLocked(desired.Prefix)
		if err != nil {
			return routing.SelectedReconcileResult{}, err
		}
		afterRows = refreshed
	}
	verified, err := routing.PlanSelectedRoute(afterRows, record)
	if err != nil {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route %v is not exactly present after the apply: %w", desired.Prefix, err)
	}
	if verified != routing.SelectedActionNone {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route %v still needs %d after the apply", desired.Prefix, verified)
	}
	return routing.SelectedReconcileResult{Mutated: mutated, Verified: record.Desired}, nil
}

// PreflightTransferredSelectedRoute is the optional journal-authorized
// handover path. It takes the executor lock and refreshes the kernel snapshot
// before accepting the exact park/source proof.
func (e *Executor) PreflightTransferredSelectedRoute(_ context.Context, prefix netip.Prefix, desired routing.SelectedRouteIdentity, record *routing.SelectedRoute, auth routing.HandoverParkAuthorization) error {
	if record == nil || !prefix.IsValid() || prefix != prefix.Masked() || record.Prefix != prefix || desired != auth.TargetIdentity {
		return fmt.Errorf("transferred selected-route preflight has inconsistent target identity")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	snapshot, err := e.stableSelectedRefreshLocked()
	if err != nil {
		return err
	}
	_, err = routing.PlanTransferredSelectedRoute(snapshot[prefix], record, auth)
	return err
}

// ReconcileTransferredSelectedRoute keeps the exact authorized park in the
// FIB while installing the target route. A fresh snapshot under e.mu verifies
// the source absence and park identity both before mutation and after read-back.
func (e *Executor) ReconcileTransferredSelectedRoute(_ context.Context, desired routing.SelectedRouteDesired, record *routing.SelectedRoute, auth routing.HandoverParkAuthorization) (routing.SelectedReconcileResult, error) {
	if record == nil || !desired.Prefix.IsValid() || desired.Prefix != desired.Prefix.Masked() ||
		desired.Prefix != record.Prefix || desired.Role != record.Role || desired.IfIndex <= 0 ||
		auth.TargetIdentity != record.Desired || auth.Prefix != desired.Prefix {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred selected-route reconcile has inconsistent target identity")
	}
	if record.State != routing.SelectedApplying && record.State != routing.SelectedActive {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred selected route %s requires applying or active state", desired.Prefix)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.requireHandoverPermit(auth, routing.HandoverWriteTargetInstall); err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	snapshot, err := e.stableSelectedRefreshLocked()
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	action, err := routing.PlanTransferredSelectedRoute(snapshot[desired.Prefix], record, auth)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	mutated := false
	if action == routing.SelectedActionAdd {
		row, rowErr := e.rowForOperation(selectedRouteOperation(desired.Prefix, record.Desired))
		if rowErr != nil {
			return routing.SelectedReconcileResult{}, rowErr
		}
		if err := e.api.createRoute(&row); err != nil && !errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
			return routing.SelectedReconcileResult{}, err
		}
		mutated = true
	}
	verifiedRows := snapshot[desired.Prefix]
	if mutated {
		snapshot, err = e.stableSelectedRefreshLocked()
		if err != nil {
			return routing.SelectedReconcileResult{}, err
		}
		verifiedRows = snapshot[desired.Prefix]
	}
	verified, err := routing.PlanTransferredSelectedRoute(verifiedRows, record, auth)
	if err != nil {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred selected route %s failed read-back: %w", desired.Prefix, err)
	}
	if verified != routing.SelectedActionNone {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred selected route %s is not installed", desired.Prefix)
	}
	return routing.SelectedReconcileResult{Mutated: mutated, Verified: record.Desired}, nil
}

// classifyEEXIST implements §38.3: after ERROR_OBJECT_ALREADY_EXISTS, one
// coherent refresh classifies the prefix state — exact Desired only is
// success; Desired + exact old Owned deletes the old Owned only; any
// foreign or duplicate row is a conflict. No broad deletion.
func (e *Executor) classifyEEXIST(desired routing.SelectedRouteDesired, record *routing.SelectedRoute) error {
	rows, err := e.refreshAfterLocalMutationLocked(desired.Prefix)
	if err != nil {
		return err
	}
	desiredCount, staleOwned := 0, false
	for _, row := range rows {
		switch {
		case row.Kind == routing.SelectedKernelForeign:
			return fmt.Errorf("selected route %v conflicts with a foreign row: %s", desired.Prefix, row.Description)
		case row.Kind == routing.SelectedKernelPark:
			// Park rows are handled by the managed-park transaction; a park
			// row beside the selected route is authorized only through the
			// record's park transaction (checked by the planner below).
			continue
		case routing.SelectedRowMatchesIdentity(row, record.Desired):
			desiredCount++
		case record.Owned != nil && routing.SelectedRowMatchesIdentity(row, *record.Owned):
			staleOwned = true
		default:
			return fmt.Errorf("selected route %v conflicts with an unauthorized row: %s", desired.Prefix, row.Description)
		}
	}
	if desiredCount > 1 {
		return fmt.Errorf("selected route %v has %d identical desired rows", desired.Prefix, desiredCount)
	}
	if staleOwned && desiredCount == 1 && record.Owned != nil && *record.Owned != record.Desired {
		if err := e.applyOperation(deleteRouteOperation(desired.Prefix, *record.Owned)); err != nil {
			return err
		}
	}
	return nil
}

// RemoveSelectedRoute is state-aware and exact (08D1 section 9): Pending
// never deletes Desired; Applying may delete Desired; Active deletes Owned;
// Retiring deletes Owned plus Desired iff RetireDesired=true. Same-prefix
// foreign rows are untouched; an absent authorized identity is success.
func (e *Executor) RemoveSelectedRoute(_ context.Context, record routing.SelectedRoute) error {
	if !record.Prefix.IsValid() || record.Prefix != record.Prefix.Masked() {
		return fmt.Errorf("selected route prefix %v is not canonical", record.Prefix)
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	rows, err := e.cachedSelectedRowsLocked(record.Prefix)
	if err != nil {
		return err
	}

	candidates := make([]routing.SelectedRouteIdentity, 0, 2)
	if record.Owned != nil {
		candidates = append(candidates, *record.Owned)
	}
	switch record.State {
	case routing.SelectedApplying:
		candidates = append(candidates, record.Desired)
	case routing.SelectedRetiring:
		if record.RetireDesired {
			candidates = append(candidates, record.Desired)
		}
	case routing.SelectedPending, routing.SelectedActive:
	default:
		return fmt.Errorf("selected route %v has an unknown state %q", record.Prefix, record.State)
	}

	deleted := make(map[routing.SelectedRouteIdentity]bool, len(candidates))
	for _, candidate := range candidates {
		if deleted[candidate] {
			continue
		}
		deleted[candidate] = true
		for _, row := range rows {
			if !routing.SelectedRowMatchesIdentity(row, candidate) {
				continue
			}
			if err := e.applyOperation(deleteRouteOperation(record.Prefix, candidate)); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func (e *Executor) WithdrawHandoverSourceRoute(_ context.Context, record routing.SelectedRoute, auth routing.HandoverParkAuthorization) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.requireHandoverPermit(auth, routing.HandoverWriteSourceWithdraw); err != nil {
		return err
	}
	if record.Prefix != auth.Prefix || record.Role != auth.SourceRole || record.Desired != auth.SourceIdentity {
		return fmt.Errorf("handover source withdrawal does not match the fenced source identity")
	}
	snapshot, err := e.stableSelectedRefreshLocked()
	if err != nil {
		return err
	}
	rows := snapshot[auth.Prefix]
	parkPresent, sourcePresent, targetPresent := false, false, false
	for _, row := range rows {
		parkPresent = parkPresent || row.Kind == routing.SelectedKernelPark && row.Park == auth.ParkIdentity
		sourcePresent = sourcePresent || routing.SelectedRowMatchesIdentity(row, auth.SourceIdentity)
		targetPresent = targetPresent || routing.SelectedRowMatchesIdentity(row, auth.TargetIdentity)
	}
	if !parkPresent || targetPresent {
		return fmt.Errorf("handover source withdrawal for %s lacks the exact park or target state", auth.Prefix)
	}
	if sourcePresent {
		row, err := e.rowForOperation(deleteRouteOperation(auth.Prefix, auth.SourceIdentity))
		if err != nil {
			return err
		}
		if err := e.api.deleteRoute(&row); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
			return err
		}
	}
	snapshot, err = e.stableSelectedRefreshLocked()
	if err != nil {
		return err
	}
	for _, row := range snapshot[auth.Prefix] {
		if routing.SelectedRowMatchesIdentity(row, auth.SourceIdentity) || routing.SelectedRowMatchesIdentity(row, auth.TargetIdentity) {
			return fmt.Errorf("handover source withdrawal for %s did not leave only the exact park", auth.Prefix)
		}
	}
	return nil
}

func (e *Executor) RestoreHandoverSourceRoute(_ context.Context, desired routing.SelectedRouteDesired, record *routing.SelectedRoute, auth routing.HandoverParkAuthorization) (routing.SelectedReconcileResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.requireHandoverPermit(auth, routing.HandoverWriteSourceRestore); err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	restoreIdentity := auth.CommittedOwnerRestoreIdentity()
	if record == nil || desired.Prefix != auth.Prefix || desired.Role != auth.SourceRole ||
		record.Prefix != auth.Prefix || record.Role != auth.SourceRole || record.Desired != restoreIdentity ||
		desired.IfIndex != restoreIdentity.IfIndex ||
		(auth.RestoreToadGeneration != 0 && record.ToadGeneration != auth.RestoreToadGeneration) {
		return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore does not match the fenced restore identity/generation")
	}
	snapshot, err := e.stableSelectedRefreshLocked()
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	rows := snapshot[auth.Prefix]
	parkCount, sourceCount := 0, 0
	for _, row := range rows {
		if row.Kind == routing.SelectedKernelPark {
			if row.Park != auth.ParkIdentity {
				return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s found a replaced park", auth.Prefix)
			}
			parkCount++
		} else if row.Kind == routing.SelectedKernelRoute {
			if !routing.SelectedRowMatchesIdentity(row, restoreIdentity) {
				return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s found an old or foreign selected row", auth.Prefix)
			}
			sourceCount++
		} else {
			return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s found a foreign row: %s", auth.Prefix, row.Description)
		}
	}
	if parkCount != 1 || sourceCount > 1 {
		return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s requires one exact park and no duplicate restore row", auth.Prefix)
	}
	mutated := false
	if sourceCount == 0 {
		row, err := e.rowForOperation(selectedRouteOperation(auth.Prefix, restoreIdentity))
		if err != nil {
			return routing.SelectedReconcileResult{}, err
		}
		if err := e.api.createRoute(&row); err != nil && !errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
			return routing.SelectedReconcileResult{}, err
		}
		mutated = true
	}
	snapshot, err = e.stableSelectedRefreshLocked()
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	verifiedCount := 0
	for _, row := range snapshot[auth.Prefix] {
		if routing.SelectedRowMatchesIdentity(row, restoreIdentity) {
			verifiedCount++
		} else if row.Kind == routing.SelectedKernelRoute {
			return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s read back an old or foreign route", auth.Prefix)
		}
	}
	if verifiedCount == 1 {
		return routing.SelectedReconcileResult{Mutated: mutated, Verified: restoreIdentity}, nil
	}
	return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s failed exact read-back", auth.Prefix)
}

func (e *Executor) RemoveHandoverTargetRoute(_ context.Context, record routing.SelectedRoute, auth routing.HandoverParkAuthorization) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.requireHandoverPermit(auth, routing.HandoverWriteTargetRemove); err != nil {
		return err
	}
	if record.Prefix != auth.Prefix || record.Role != auth.TargetRole ||
		(record.Desired != auth.TargetIdentity && (record.Owned == nil || *record.Owned != auth.TargetIdentity)) {
		return fmt.Errorf("handover target removal does not match the fenced target identity")
	}
	snapshot, err := e.stableSelectedRefreshLocked()
	if err != nil {
		return err
	}
	parkPresent, sourcePresent, targetPresent := false, false, false
	for _, row := range snapshot[auth.Prefix] {
		parkPresent = parkPresent || row.Kind == routing.SelectedKernelPark && row.Park == auth.ParkIdentity
		sourcePresent = sourcePresent || routing.SelectedRowMatchesIdentity(row, auth.SourceIdentity)
		targetPresent = targetPresent || routing.SelectedRowMatchesIdentity(row, auth.TargetIdentity)
	}
	if !parkPresent {
		return fmt.Errorf("handover target removal for %s requires the exact park", auth.Prefix)
	}
	_ = sourcePresent
	if targetPresent {
		row, err := e.rowForOperation(deleteRouteOperation(auth.Prefix, auth.TargetIdentity))
		if err != nil {
			return err
		}
		if err := e.api.deleteRoute(&row); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
			return err
		}
	}
	snapshot, err = e.stableSelectedRefreshLocked()
	if err != nil {
		return err
	}
	for _, row := range snapshot[auth.Prefix] {
		if routing.SelectedRowMatchesIdentity(row, auth.TargetIdentity) {
			return fmt.Errorf("handover target removal for %s failed exact read-back", auth.Prefix)
		}
	}
	return nil
}

// Snapshot exposes the kernel forwarding table for both families. Windows has
// no policy rules, so KernelState.Rules is always empty.
func (e *Executor) Snapshot(_ context.Context) (routing.KernelState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotUnlocked()
}

func (e *Executor) snapshotUnlocked() (routing.KernelState, error) {
	state := routing.KernelState{}
	for _, family := range []winipcfg.AddressFamily{winipcfg.AddressFamily(windows.AF_INET), winipcfg.AddressFamily(windows.AF_INET6)} {
		rows, err := e.api.routeTable(family)
		if err != nil {
			return routing.KernelState{}, fmt.Errorf("read IP forwarding table: %w", err)
		}
		number := familyNumber(family)
		for i := range rows {
			row := &rows[i]
			prefix := row.DestinationPrefix.Prefix()
			op := routing.Operation{
				Kind:          "route",
				Family:        number,
				Prefix:        prefix.String(),
				Table:         kernelTable,
				IfIndex:       int(row.InterfaceIndex),
				Metric:        row.Metric,
				Protocol:      int(row.Protocol),
				InterfaceLuid: uint64(row.InterfaceLUID),
			}
			if gateway := row.NextHop.Addr(); gateway.IsValid() && !gateway.IsUnspecified() {
				op.Gateway = gateway.String()
			}
			state.Routes = append(state.Routes, op)
		}
	}
	return state, nil
}

// rowForOperation builds the forwarding row for one operation. Park and
// unreachable routes point at the loopback interface with the loopback
// gateway, which blackholes the traffic without leaking it.
func (e *Executor) rowForOperation(op routing.Operation) (winipcfg.MibIPforwardRow2, error) {
	// CreateIpForwardEntry2 contract (08D1 §31.25): every created row is
	// initialized with InitializeIpForwardEntry before the caller fills the
	// route-specific fields; a struct literal is not the API contract.
	row := winipcfg.MibIPforwardRow2{}
	row.Init()
	row.Metric = op.Metric
	row.Protocol = winipcfg.RouteProtocol(ownedRouteProtocol)
	// Infinite lifetimes: the writer never creates expiring routes (§31.25).
	row.ValidLifetime = 0xFFFFFFFF
	row.PreferredLifetime = 0xFFFFFFFF
	prefix, err := netip.ParsePrefix(op.Prefix)
	if err != nil {
		return row, fmt.Errorf("parse route prefix %q: %w", op.Prefix, err)
	}
	if err := row.DestinationPrefix.SetPrefix(prefix); err != nil {
		return row, fmt.Errorf("encode route prefix %q: %w", op.Prefix, err)
	}
	if op.InterfaceLuid != 0 {
		// A persisted exact identity carries both its LUID and index:
		// deletion never resolves the current adapter and substitutes a new
		// identity (08D1 §31.19). The next hop stays as persisted — an
		// on-link row reads back with an unspecified next hop, and the
		// on-link source resolution below must not run for deletes.
		row.InterfaceLUID = winipcfg.LUID(op.InterfaceLuid)
		row.InterfaceIndex = uint32(op.IfIndex)
		if op.Kind == "delete-route" || op.Kind == "delete-park" {
			if op.Gateway == "" {
				return row, nil
			}
		}
	} else if op.IfIndex > 0 {
		row.InterfaceIndex = uint32(op.IfIndex)
		if luid, err := e.api.luidFromIndex(row.InterfaceIndex); err == nil {
			row.InterfaceLUID = winipcfg.LUID(luid)
		}
	}
	if op.Kind == "park" || op.Kind == "unreachable" || op.Kind == "delete-park" {
		// Parked routes (and their deletions) must carry the exact loopback
		// next hop the create path used: Windows identifies a forwarding row
		// by prefix, interface and next hop together. A persisted identity
		// carries its own loopback ifindex — the current loopbackIfIndex is
		// only a fallback for legacy ops that name no interface (08D1 §9).
		if op.InterfaceLuid == 0 {
			if op.IfIndex > 0 {
				row.InterfaceIndex = uint32(op.IfIndex)
			} else {
				row.InterfaceIndex = e.api.loopbackIndex()
			}
			if luid, err := e.api.luidFromIndex(row.InterfaceIndex); err == nil {
				row.InterfaceLUID = winipcfg.LUID(luid)
			}
		}
		next := netip.MustParseAddr("127.0.0.1")
		if prefix.Addr().Is6() {
			next = netip.MustParseAddr("::1")
		}
		if err := row.NextHop.SetAddrPort(netip.AddrPortFrom(next, 0)); err != nil {
			return row, fmt.Errorf("encode loopback next hop for %q: %w", op.Prefix, err)
		}
		return row, nil
	}
	if op.Gateway != "" {
		gateway, err := netip.ParseAddr(op.Gateway)
		if err != nil {
			return row, fmt.Errorf("invalid route gateway %q: %w", op.Gateway, err)
		}
		if err := row.NextHop.SetAddrPort(netip.AddrPortFrom(gateway, 0)); err != nil {
			return row, fmt.Errorf("encode next hop %q: %w", op.Gateway, err)
		}
		return row, nil
	}
	// On-link route: Windows wants the interface's own address as the next
	// hop for directly attached destinations.
	family := windows.AF_INET
	if prefix.Addr().Is6() {
		family = windows.AF_INET6
	}
	source, err := e.api.unicastAddress(winipcfg.AddressFamily(family), row.InterfaceIndex)
	if err != nil {
		return row, fmt.Errorf("resolve on-link next hop for %q: %w", op.Prefix, err)
	}
	if err := row.NextHop.SetAddrPort(netip.AddrPortFrom(source, 0)); err != nil {
		return row, fmt.Errorf("encode on-link next hop for %q: %w", op.Prefix, err)
	}
	return row, nil
}

func containsRoute(routes []routing.Operation, want routing.Operation) bool {
	for _, got := range routes {
		if got.Kind == want.Kind &&
			got.Family == want.Family &&
			got.Prefix == want.Prefix &&
			got.Table == want.Table &&
			got.IfIndex == want.IfIndex &&
			got.Metric == want.Metric &&
			got.Gateway == want.Gateway &&
			got.Protocol == want.Protocol {
			return true
		}
	}
	return false
}

func familyNumber(family winipcfg.AddressFamily) int {
	if family == winipcfg.AddressFamily(windows.AF_INET6) {
		return 6
	}
	return 4
}
