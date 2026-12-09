//go:build linux

package netlink

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sort"
	"sync"
	"syscall"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// Executor is the single Linux writer for endpoint and parking transactions.
// endpointKernel is injectable only inside this package for transaction tests.
type Executor struct {
	endpointKernel endpointPolicyKernel
}

const (
	endpointTable         = 51890
	endpointRouteProtocol = 4 // RTPROT_STATIC
)

var kernelMu sync.Mutex

type handoverFenceKey struct {
	operationID string
	prefix      netip.Prefix
}

// handoverFences shares kernelMu with every Linux route writer. A fence is
// therefore checked at the mutation boundary, not only when control intents
// enter the selected-route manager.
var handoverFences = map[handoverFenceKey]routing.HandoverParkAuthorization{}
var handoverHolds = map[handoverFenceKey]routing.SelectedRouteHandoverHold{}

func (Executor) ArmSelectedRouteHandoverFence(_ context.Context, authorization routing.HandoverParkAuthorization) error {
	if err := validateHandoverFence(authorization); err != nil {
		return err
	}
	kernelMu.Lock()
	defer kernelMu.Unlock()
	key := handoverFenceKey{operationID: authorization.OperationID, prefix: authorization.Prefix}
	for existingKey, existing := range handoverFences {
		if existingKey == key {
			if !sameHandoverFence(existing, authorization) {
				if !canUpgradeHandoverFence(existing, authorization) {
					return fmt.Errorf("handover fence for %s changed its durable identity", authorization.Prefix)
				}
				handoverFences[key] = authorization
			}
			return nil
		}
		if existing.Prefix == authorization.Prefix {
			return fmt.Errorf("route identity for %s is already fenced by operation %s", authorization.Prefix, existing.OperationID)
		}
	}
	for existingKey := range handoverHolds {
		if existingKey.prefix == authorization.Prefix {
			return fmt.Errorf("route identity for %s is held by completed handover %s", authorization.Prefix, existingKey.operationID)
		}
	}
	handoverFences[key] = authorization
	return nil
}

func (Executor) SetSelectedRouteHandoverHold(_ context.Context, previous *routing.SelectedRouteHandoverHold, next routing.SelectedRouteHandoverHold) error {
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
			!sameHandoverHoldEntries(previous.Entries, next.Entries) {
			return fmt.Errorf("selected-route handover hold rebind changed its proof identity or narrowed its native-key set")
		}
	}

	kernelMu.Lock()
	defer kernelMu.Unlock()
	if previous == nil {
		// A receipt is also the restart authority. If this process still has
		// writer fences for the completed source operation, revoke them in the
		// same critical section that installs the deny-only hold.
		writerKeys := make([]handoverFenceKey, 0)
		for key, auth := range handoverFences {
			if key.operationID != next.OperationID {
				if key.prefixMatchesHold(next) {
					return fmt.Errorf("selected-route handover hold conflicts with writer operation %s", key.operationID)
				}
				continue
			}
			entry, ok := handoverHoldEntry(next, key.prefix)
			if !ok || !handoverHoldMatchesWriter(next, entry, auth) || auth.PermitRevision+1 != next.Revision {
				return fmt.Errorf("completed handover writer fence for %s does not match its deny-only receipt", key.prefix)
			}
			writerKeys = append(writerKeys, key)
		}
		if len(writerKeys) != 0 && len(writerKeys) != len(next.Entries) {
			return fmt.Errorf("completed handover has only %d of %d matching writer fences", len(writerKeys), len(next.Entries))
		}
		for key := range handoverHolds {
			if key.operationID == next.OperationID {
				if !sameHandoverHold(handoverHolds[key], next) {
					return fmt.Errorf("selected-route handover hold %s changed its durable identity", key.prefix)
				}
				continue
			}
			if key.prefixMatchesHold(next) {
				return fmt.Errorf("selected-route handover hold conflicts with operation %s", key.operationID)
			}
		}
		for _, key := range writerKeys {
			delete(handoverFences, key)
		}
		for _, entry := range next.Entries {
			key := handoverFenceKey{operationID: next.OperationID, prefix: entry.Prefix}
			handoverHolds[key] = next
		}
		return nil
	}

	oldCount, nextCount := 0, 0
	for key, hold := range handoverHolds {
		if key.operationID == previous.OperationID {
			_, ok := handoverHoldEntry(*previous, key.prefix)
			if !ok || !sameHandoverHold(hold, *previous) {
				return fmt.Errorf("previous selected-route handover hold %s is changed", key.prefix)
			}
			oldCount++
		}
		if key.operationID == next.OperationID {
			if !sameHandoverHold(hold, next) {
				return fmt.Errorf("successor selected-route handover hold %s is changed", key.prefix)
			}
			if _, ok := handoverHoldEntry(next, key.prefix); !ok {
				return fmt.Errorf("successor selected-route handover hold has an unjournaled native key %s", key.prefix)
			}
			nextCount++
		}
	}
	if nextCount == len(next.Entries) && oldCount == 0 {
		for key := range handoverFences {
			if key.prefixMatchesHold(next) {
				return fmt.Errorf("writer fence %s coexists with its deny-only hold", key.operationID)
			}
		}
		for key := range handoverHolds {
			if key.operationID != next.OperationID && key.prefixMatchesHold(next) {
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
			delete(handoverHolds, handoverFenceKey{operationID: previous.OperationID, prefix: entry.Prefix})
		}
	} else {
		// A checked durable receipt can reconstruct a hold after restart. If a
		// matching source writer fence still exists, revoke it in this same
		// critical section before publishing the successor hold.
		for key, auth := range handoverFences {
			if key.operationID != previous.OperationID {
				if key.prefixMatchesHold(next) {
					return fmt.Errorf("another writer fence owns protected prefix %s", key.prefix)
				}
				continue
			}
			entry, ok := handoverHoldEntry(*previous, key.prefix)
			if !ok || !handoverHoldMatchesWriter(*previous, entry, auth) || auth.PermitRevision+1 != next.Revision {
				return fmt.Errorf("writer fence for %s does not match the durable handover receipt", key.prefix)
			}
			delete(handoverFences, key)
		}
	}
	for key := range handoverFences {
		if key.prefixMatchesHold(next) {
			return fmt.Errorf("another writer fence owns a protected prefix during hold rebind")
		}
	}
	for key := range handoverHolds {
		if key.prefixMatchesHold(next) && key.operationID != previous.OperationID {
			return fmt.Errorf("another deny-only hold owns a protected prefix during hold rebind")
		}
	}
	for _, entry := range next.Entries {
		handoverHolds[handoverFenceKey{operationID: next.OperationID, prefix: entry.Prefix}] = next
	}
	return nil
}

func (Executor) ReleaseSelectedRouteHandoverHold(_ context.Context, hold routing.SelectedRouteHandoverHold) error {
	if err := hold.Validate(); err != nil {
		return err
	}
	kernelMu.Lock()
	defer kernelMu.Unlock()
	for _, entry := range hold.Entries {
		key := handoverFenceKey{operationID: hold.OperationID, prefix: entry.Prefix}
		current, ok := handoverHolds[key]
		if !ok || !sameHandoverHold(current, hold) {
			return fmt.Errorf("selected-route handover hold %s does not match its finalization identity", entry.Prefix)
		}
	}
	for key := range handoverHolds {
		if key.operationID == hold.OperationID {
			if _, ok := handoverHoldEntry(hold, key.prefix); !ok {
				return fmt.Errorf("selected-route handover hold has an unjournaled native key %s", key.prefix)
			}
		}
	}
	for _, entry := range hold.Entries {
		delete(handoverHolds, handoverFenceKey{operationID: hold.OperationID, prefix: entry.Prefix})
	}
	return nil
}

func sameHandoverHold(left, right routing.SelectedRouteHandoverHold) bool {
	return left.OperationID == right.OperationID && left.OriginOperationID == right.OriginOperationID &&
		left.StopRequestID == right.StopRequestID && left.Revision == right.Revision &&
		left.ActivationID == right.ActivationID && left.ModeGeneration == right.ModeGeneration &&
		left.Zone == right.Zone && left.SourceZone == right.SourceZone && left.SourceRole == right.SourceRole &&
		left.TargetKind == right.TargetKind && left.TargetRole == right.TargetRole &&
		sameHandoverHoldEntries(left.Entries, right.Entries)
}

func sameHandoverHoldEntries(left, right []routing.SelectedRouteHandoverHoldEntry) bool {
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

func handoverHoldEntry(hold routing.SelectedRouteHandoverHold, prefix netip.Prefix) (routing.SelectedRouteHandoverHoldEntry, bool) {
	for _, entry := range hold.Entries {
		if entry.Prefix == prefix {
			return entry, true
		}
	}
	return routing.SelectedRouteHandoverHoldEntry{}, false
}

func handoverHoldMatchesWriter(hold routing.SelectedRouteHandoverHold, entry routing.SelectedRouteHandoverHoldEntry, auth routing.HandoverParkAuthorization) bool {
	return auth.OperationID == hold.OperationID && auth.ActivationID == hold.ActivationID &&
		auth.ModeGeneration == hold.ModeGeneration && auth.Zone == hold.Zone && auth.SourceZone == hold.SourceZone &&
		auth.Prefix == entry.Prefix && auth.LookupDestination == entry.Prefix.Addr() &&
		auth.SourceRole == hold.SourceRole && auth.TargetKind == hold.TargetKind && auth.TargetRole == hold.TargetRole &&
		auth.RecoveryAction == "" && auth.WriteAction == "" && auth.SourceIdentity == entry.SourceIdentity &&
		auth.ParkIdentity == entry.ParkIdentity && auth.TargetIdentity == entry.TargetIdentity &&
		!auth.SourceRouteAbsent && !auth.SourceRouteConfirmed && !auth.ParkRemovalAfterRestorePending && !auth.RollbackPending
}

func (key handoverFenceKey) prefixMatchesHold(hold routing.SelectedRouteHandoverHold) bool {
	_, ok := handoverHoldEntry(hold, key.prefix)
	return ok
}

func (Executor) ReleaseSelectedRouteHandoverFence(_ context.Context, operationID string) error {
	if operationID == "" {
		return fmt.Errorf("handover fence release requires an operation id")
	}
	kernelMu.Lock()
	defer kernelMu.Unlock()
	for key := range handoverFences {
		if key.operationID == operationID {
			delete(handoverFences, key)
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
	if authorization.LookupDestination.IsValid() && authorization.LookupDestination != authorization.Prefix.Addr() {
		return fmt.Errorf("selected-route handover lookup destination is not the prefix address")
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
		left.LookupDestination == right.LookupDestination &&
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
		old.LookupDestination == next.LookupDestination &&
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
		old.LookupDestination == next.LookupDestination && old.ParkIdentity == next.ParkIdentity &&
		old.TargetIdentity == (routing.SelectedRouteIdentity{}) && next.TargetIdentity == (routing.SelectedRouteIdentity{}) &&
		next.RestoreIdentity != (routing.SelectedRouteIdentity{}) && next.RestoreToadGeneration != 0 &&
		(old.RestoreIdentity != next.RestoreIdentity || old.RestoreToadGeneration != next.RestoreToadGeneration)
	return directRestore || rebindRestore
}

func requireHandoverPermit(authorization routing.HandoverParkAuthorization, action routing.HandoverRouteWriteAction) error {
	key := handoverFenceKey{operationID: authorization.OperationID, prefix: authorization.Prefix}
	for holdKey := range handoverHolds {
		if holdKey.prefix == authorization.Prefix {
			return fmt.Errorf("selected-route handover %s is held deny-only by operation %s", authorization.Prefix, holdKey.operationID)
		}
	}
	fence, ok := handoverFences[key]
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
	if action == routing.HandoverWriteSourceParkRemoveAfterRestore &&
		(!authorization.SourceRouteConfirmed || !authorization.ParkRemovalAfterRestorePending ||
			!authorization.LookupDestination.IsValid() || authorization.LookupDestination != authorization.Prefix.Addr() ||
			!routing.IsHostPrefix(authorization.Prefix)) {
		return fmt.Errorf("selected-route handover %s park removal has no exact host-route proof and durable intent", authorization.Prefix)
	}
	needsRollback := action == routing.HandoverWriteSourceRestore || action == routing.HandoverWriteTargetRemove
	committedOwnerRestore := action == routing.HandoverWriteSourceRestore &&
		authorization.RecoveryAction == routing.HandoverRecoveryRestoreCommittedOwner
	if needsRollback && !authorization.RollbackPending && !committedOwnerRestore {
		return fmt.Errorf("selected-route handover %s rollback write has no durable rollback phase", authorization.Prefix)
	}
	return nil
}

func denyFencedRouteMutation(prefix netip.Prefix, identity routing.SelectedRouteIdentity) error {
	for _, fence := range handoverFences {
		if fence.Prefix != prefix {
			continue
		}
		// A same-prefix writer can replace a selected row with a different
		// native identity. Keep the whole protected prefix closed to ordinary
		// route mutations; the operation permit still binds the exact row.
		_ = identity
		return fmt.Errorf("selected route prefix %s is fenced by handover operation %s", prefix, fence.OperationID)
	}
	for key := range handoverHolds {
		if key.prefix == prefix {
			_ = identity
			return fmt.Errorf("selected route prefix %s is held deny-only by completed handover %s", prefix, key.operationID)
		}
	}
	return nil
}

func (Executor) Apply(_ context.Context, tx routing.Transaction) error {
	kernelMu.Lock()
	defer kernelMu.Unlock()
	for _, op := range tx.Operations {
		if err := applyOperation(op); err != nil {
			return err
		}
	}
	return nil
}

func (Executor) Snapshot(_ context.Context) (routing.KernelState, error) {
	kernelMu.Lock()
	defer kernelMu.Unlock()
	return snapshotKernelUnlocked()
}

func snapshotKernelUnlocked() (routing.KernelState, error) {
	state := routing.KernelState{}
	for _, family := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		// RouteList(nil, family) only returns main-table routes; endpoint
		// routes live in table 51890.  Use RouteListFiltered with
		// RT_FILTER_TABLE + Table=RT_TABLE_UNSPEC to capture all tables.
		routes, err := netlink.RouteListFiltered(family, &netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
		if err != nil {
			return routing.KernelState{}, err
		}
		for _, route := range routes {
			prefix := "0.0.0.0/0"
			if family == netlink.FAMILY_V6 {
				prefix = "::/0"
			}
			if route.Dst != nil {
				prefix = route.Dst.String()
			}
			kind := "route"
			if route.Type == rtnUnreachable {
				kind = "unreachable"
			}
			state.Routes = append(state.Routes, routing.Operation{
				Kind:     kind,
				Family:   family,
				Prefix:   prefix,
				Table:    route.Table,
				IfIndex:  route.LinkIndex,
				Metric:   uint32(route.Priority),
				Scope:    int(route.Scope),
				Gateway:  ipString(route.Gw),
				Source:   ipString(route.Src),
				Protocol: int(route.Protocol),
			})
		}
		rules, err := netlink.RuleList(family)
		if err != nil {
			return routing.KernelState{}, err
		}
		for _, rule := range rules {
			prefix := ""
			if rule.Dst != nil {
				prefix = rule.Dst.String()
			}
			state.Rules = append(state.Rules, routing.Operation{
				Kind:     "rule",
				Family:   family,
				Prefix:   prefix,
				Table:    rule.Table,
				Priority: rule.Priority,
			})
		}
	}
	return state, nil
}

func (e Executor) ReconcileEndpointPolicy(_ context.Context, p endpoint.Policy) error {
	return e.reconcileEndpointPolicy(p)
}

func (e Executor) RemoveEndpointPolicy(_ context.Context, p endpoint.Policy) error {
	if !p.Valid() {
		return fmt.Errorf("invalid endpoint policy")
	}
	kernelMu.Lock()
	defer kernelMu.Unlock()

	current, err := snapshotKernelUnlocked()
	if err != nil {
		return err
	}
	ops, err := endpointPolicyPlan(current, p, true)
	if err != nil {
		return err
	}
	for _, op := range ops {
		if err := applyOperation(op); err != nil {
			return err
		}
	}
	return nil
}

func endpointPolicyPlan(current routing.KernelState, p endpoint.Policy, remove bool) ([]routing.Operation, error) {
	if !p.Valid() {
		return nil, fmt.Errorf("invalid endpoint policy")
	}

	desired := make(map[string]routing.Operation, len(p.Routes))
	if !remove {
		for _, route := range p.Routes {
			if !routing.IsHostPrefix(route.Prefix) || route.IfIndex <= 0 {
				return nil, fmt.Errorf("invalid endpoint route")
			}
			metric := route.Metric
			if metric == 0 {
				metric = 1
			}
			op := routing.Operation{
				Kind:     "route",
				Family:   familyOf(route.Prefix),
				Prefix:   route.Prefix.String(),
				Table:    endpointTable,
				IfIndex:  route.IfIndex,
				Metric:   metric,
				Protocol: endpointRouteProtocol,
			}
			if route.Gateway.IsValid() {
				op.Gateway = route.Gateway.String()
			}
			desired[op.Prefix] = op
		}
	}

	ops := make([]routing.Operation, 0)
	if !remove {
		for _, sentinel := range []routing.Operation{
			{Kind: "unreachable", Family: netlink.FAMILY_V4, Prefix: "0.0.0.0/0", Table: endpointTable, Metric: 32767, Protocol: endpointRouteProtocol},
			{Kind: "unreachable", Family: netlink.FAMILY_V6, Prefix: "::/0", Table: endpointTable, Metric: 32767, Protocol: endpointRouteProtocol},
		} {
			if !containsRoute(current.Routes, sentinel) {
				ops = append(ops, sentinel)
			}
		}
	}

	prefixes := make([]string, 0, len(desired))
	for prefix := range desired {
		prefixes = append(prefixes, prefix)
	}
	sort.Strings(prefixes)

	for _, prefix := range prefixes {
		route := desired[prefix]
		if !containsRoute(current.Routes, route) {
			ops = append(ops, route)
		}
		rule := routing.Operation{
			Kind:     "rule",
			Family:   route.Family,
			Prefix:   prefix,
			Table:    endpointTable,
			Priority: p.Priority,
		}
		if !containsRule(current.Rules, rule) {
			ops = append(ops, rule)
		}
	}

	for _, rule := range current.Rules {
		if rule.Table != endpointTable || rule.Priority != p.Priority {
			continue
		}
		prefix, err := netip.ParsePrefix(rule.Prefix)
		if err != nil || !routing.IsHostPrefix(prefix) {
			continue
		}
		if _, keep := desired[prefix.String()]; keep {
			continue
		}
		removeRule := rule
		removeRule.Kind = "delete-rule"
		ops = append(ops, removeRule)
	}

	finalRefs := make(map[string]bool)
	for _, rule := range current.Rules {
		if rule.Table != endpointTable {
			continue
		}
		prefix, err := netip.ParsePrefix(rule.Prefix)
		if err != nil || !routing.IsHostPrefix(prefix) {
			continue
		}
		if rule.Priority == p.Priority {
			continue
		}
		finalRefs[prefix.String()] = true
	}
	for prefix := range desired {
		finalRefs[prefix] = true
	}

	for _, route := range current.Routes {
		if route.Kind != "route" || route.Table != endpointTable {
			continue
		}
		prefix, err := netip.ParsePrefix(route.Prefix)
		if err != nil || !routing.IsHostPrefix(prefix) || finalRefs[prefix.String()] {
			continue
		}
		removeRoute := route
		removeRoute.Kind = "delete-route"
		ops = append(ops, removeRoute)
	}

	// The table-51890 unreachable sentinels are fail-closed placeholders for
	// the endpoint default: they must outlive the last policy only while some
	// owner still holds rules in the table. When the removal leaves no other
	// owner behind, keeping them would strand an orphan blackhole table, so
	// the removal plan deletes them too.
	if remove {
		otherOwner := false
		for _, rule := range current.Rules {
			if rule.Table == endpointTable && rule.Priority != p.Priority {
				otherOwner = true
				break
			}
		}
		if !otherOwner {
			for _, route := range current.Routes {
				if route.Kind != "unreachable" || route.Table != endpointTable || route.Protocol != endpointRouteProtocol {
					continue
				}
				removeSentinel := route
				removeSentinel.Kind = "delete-route"
				ops = append(ops, removeSentinel)
			}
		}
	}
	return ops, nil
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

func containsRule(rules []routing.Operation, want routing.Operation) bool {
	for _, got := range rules {
		if got.Kind == "rule" &&
			got.Family == want.Family &&
			got.Prefix == want.Prefix &&
			got.Table == want.Table &&
			got.Priority == want.Priority {
			return true
		}
	}
	return false
}

func (e Executor) ApplyParking(ctx context.Context, p parking.DesiredState) error {
	ops := make([]routing.Operation, 0, len(p.Prefixes))
	for _, prefix := range p.Prefixes {
		if !routing.IsHostPrefix(prefix) {
			continue
		}
		ops = append(ops, routing.Operation{
			Kind:     "park",
			Family:   familyOf(prefix),
			Prefix:   prefix.String(),
			Table:    254,
			Metric:   42760,
			Protocol: endpointRouteProtocol,
		})
	}
	return e.Apply(ctx, routing.Transaction{Role: p.Role, Operations: ops})
}

func applyOperation(op routing.Operation) error {
	if op.Kind == "rule" || op.Kind == "delete-rule" {
		rule, err := ruleForOperation(op)
		if err != nil {
			return err
		}
		if op.Kind == "delete-rule" {
			return netlink.RuleDel(rule)
		}
		if err := netlink.RuleDel(rule); err != nil && !os.IsNotExist(err) {
			return err
		}
		return netlink.RuleAdd(rule)
	}

	route, err := routeForOperation(op)
	if err != nil {
		return err
	}
	if op.Kind == "route" || op.Kind == "delete-route" {
		prefix, parseErr := netip.ParsePrefix(op.Prefix)
		if parseErr == nil {
			identity := routing.SelectedRouteIdentity{
				Table: route.Table, IfIndex: route.LinkIndex, NextHop: ipString(route.Gw),
				Protocol: int(route.Protocol), Metric: uint32(route.Priority), Scope: int(route.Scope),
			}
			if err := denyFencedRouteMutation(prefix, identity); err != nil {
				return err
			}
		}
	}
	if op.Kind == "delete-route" || op.Kind == "delete-park" {
		return netlink.RouteDel(&route)
	}
	if op.Kind == "park" {
		if err := netlink.RouteAdd(&route); err != nil && !errors.Is(err, syscall.EEXIST) {
			return err
		}
		return nil
	}
	return netlink.RouteReplace(&route)
}

func routeForOperation(op routing.Operation) (netlink.Route, error) {
	route := netlink.Route{Table: op.Table, LinkIndex: op.IfIndex, Priority: int(op.Metric), Scope: netlink.Scope(op.Scope)}
	if op.Protocol != 0 {
		route.Protocol = netlink.RouteProtocol(op.Protocol)
	}
	if op.Prefix != "" {
		_, dst, err := net.ParseCIDR(op.Prefix)
		if err != nil {
			return netlink.Route{}, err
		}
		route.Dst = dst
	}
	if op.Gateway != "" {
		gateway := net.ParseIP(op.Gateway)
		if gateway == nil {
			return netlink.Route{}, fmt.Errorf("invalid route gateway %q", op.Gateway)
		}
		route.Gw = gateway
	}
	if op.Source != "" {
		source := net.ParseIP(op.Source)
		if source == nil {
			return netlink.Route{}, fmt.Errorf("invalid route source %q", op.Source)
		}
		route.Src = source
	}
	if op.Kind == "unreachable" || op.Kind == "park" {
		route.Type = rtnUnreachable
		route.LinkIndex = 0
	}
	return route, nil
}

func ruleForOperation(op routing.Operation) (*netlink.Rule, error) {
	family := op.Family
	if family == 0 {
		family = netlink.FAMILY_V4
		if op.Prefix != "" {
			prefix, err := netip.ParsePrefix(op.Prefix)
			if err != nil {
				return nil, err
			}
			if prefix.Addr().Is6() {
				family = netlink.FAMILY_V6
			}
		}
	}
	rule := netlink.NewRule()
	rule.Priority, rule.Table, rule.Family = op.Priority, op.Table, family
	if op.Prefix != "" {
		_, dst, err := net.ParseCIDR(op.Prefix)
		if err != nil {
			return nil, err
		}
		rule.Dst = dst
	}
	return rule, nil
}

const rtnUnreachable = 7 // linux RTN_UNREACHABLE

// ---------------------------------------------------------------------------
// Selected routes (08D Â§6): the single-writer path for Leshy-selected
// destinations. Ownership comes from the explicit registry, never from
// kernel discovery, and a foreign row on the same prefix is never replaced
// or deleted. The generic applyOperation above is deliberately not reused:
// its normal write is RouteReplace, which can clobber a foreign row.
// ---------------------------------------------------------------------------

func familyOf(prefix netip.Prefix) int {
	if prefix.Addr().Is6() {
		return netlink.FAMILY_V6
	}
	return netlink.FAMILY_V4
}

// selectedRouteTable is the main table: where Leshy-selected routes live.
const selectedRouteTable = unix.RT_TABLE_MAIN

// selectedRouteProtocolLinux is the platform-native managed selected/park
// protocol: RTPROT_STATIC (08D1 §31.26). It is a Linux contract, never a
// cross-platform constant.
const selectedRouteProtocolLinux = int(unix.RTPROT_STATIC)

// selectedRouteRows returns the current same-family main-table rows for one
// exact canonical prefix.
func selectedRouteRows(family int, prefix netip.Prefix) ([]netlink.Route, error) {
	_, dst, err := net.ParseCIDR(prefix.String())
	if err != nil {
		return nil, err
	}
	return netlink.RouteListFiltered(family, &netlink.Route{Dst: dst, Table: selectedRouteTable},
		netlink.RT_FILTER_DST|netlink.RT_FILTER_TABLE)
}

// loopbackIfIndex resolves the loopback interface index once. The kernel
// always attaches "dev lo" to IPv6 RTN_UNREACHABLE rows, while IPv4
// unreachable rows carry no device; the park projection must accept both
// (AUD4, 2026-11-16 post-e7ec9c2 audit — D16b park verification).
var (
	loopbackIfIndexOnce sync.Once
	loopbackIfIndexVal  int
)

func loopbackIfIndex() int {
	loopbackIfIndexOnce.Do(func() {
		if link, err := netlink.LinkByName("lo"); err == nil {
			loopbackIfIndexVal = link.Attrs().Index
		}
	})
	return loopbackIfIndexVal
}

// selectedKernelRow projects one kernel row onto the shared exact row model
// (08D1 §3, §8): an RTN_UNREACHABLE row with the deterministic managed-park
// identity projects to SelectedKernelPark; a normal forwarding row that is
// fully representable projects to SelectedKernelRoute; anything else becomes
// SelectedKernelForeign and is never dropped. Ownership is decided later by
// exact comparison against the persisted transaction state, never here.
func selectedKernelRow(row netlink.Route, prefix netip.Prefix) routing.SelectedKernelRow {
	description := fmt.Sprintf("ifindex %d gw %v proto %d metric %d scope %d type %d",
		row.LinkIndex, row.Gw, row.Protocol, row.Priority, row.Scope, row.Type)
	if row.Type == unix.RTN_UNREACHABLE {
		if int(row.Protocol) == selectedRouteProtocolLinux &&
			uint32(row.Priority) == routing.ManagedParkMetric &&
			(row.LinkIndex == 0 || row.LinkIndex == loopbackIfIndex()) && row.Gw == nil {
			return routing.SelectedKernelRow{
				Kind: routing.SelectedKernelPark,
				Park: routing.SelectedParkIdentity{
					Kind:     routing.SelectedParkUnreachable,
					Table:    selectedRouteTable,
					Protocol: int(row.Protocol),
					Metric:   uint32(row.Priority),
					Scope:    int(row.Scope),
				},
				Description:         description,
				MayBeSelectedWriter: int(row.Protocol) == selectedRouteProtocolLinux,
			}
		}
		// An unreachable/prohibit/blackhole row with the wrong managed-park
		// identity is foreign.
		return routing.SelectedKernelRow{
			Kind: routing.SelectedKernelForeign, Description: description,
			MayBeSelectedWriter: int(row.Protocol) == selectedRouteProtocolLinux,
		}
	}
	identity := routing.SelectedRouteIdentity{
		Table:    selectedRouteTable,
		IfIndex:  row.LinkIndex,
		NextHop:  netipAddr(row.Gw).String(),
		Protocol: int(row.Protocol),
		Metric:   uint32(row.Priority),
		Scope:    int(row.Scope),
	}
	if netipAddr(row.Gw).IsValid() {
		identity.NextHop = netipAddr(row.Gw).String()
	} else {
		identity.NextHop = ""
	}
	if identity.Validate(prefix) != nil {
		// A normal row that cannot be fully represented by a valid identity
		// is foreign, never silently filtered away.
		return routing.SelectedKernelRow{
			Kind: routing.SelectedKernelForeign, Description: description,
			MayBeSelectedWriter: int(row.Protocol) == selectedRouteProtocolLinux,
		}
	}
	return routing.SelectedKernelRow{
		Kind: routing.SelectedKernelRoute, Route: identity, Description: description,
		MayBeSelectedWriter: int(row.Protocol) == selectedRouteProtocolLinux,
	}
}

// selectedRoutePlan decides the mutation for one prefix. The ownership and
// identity rules are the shared platform planner's, so both platforms
// enforce one contract.
func selectedRoutePlan(existing []netlink.Route, prefix netip.Prefix, record *routing.SelectedRoute) (routing.SelectedReconcileAction, error) {
	return routing.PlanSelectedRoute(projectSelectedKernelRows(existing, prefix), record)
}

func projectSelectedKernelRows(existing []netlink.Route, prefix netip.Prefix) []routing.SelectedKernelRow {
	rows := make([]routing.SelectedKernelRow, 0, len(existing))
	for _, row := range existing {
		rows = append(rows, selectedKernelRow(row, prefix))
	}
	return rows
}

// selectedRouteMetric normalizes the desired metric: the IPv6 kernel
// assigns its own default (1024) when a route is added without one, so a
// zero metric on an IPv6 route is made explicit and the read-back compares
// deterministically.
func selectedRouteMetric(prefix netip.Prefix) int {
	if !prefix.Addr().Is4() {
		// The IPv6 kernel assigns its own default (1024) when a route is
		// added without one; make it explicit so read-back is deterministic.
		return 1024
	}
	return 0
}

// selectedRouteFor builds the netlink add/replace request from the exact
// normalized identity. Scope follows the target: link for device routes,
// universe for gateway routes.
func selectedRouteFor(prefix netip.Prefix, identity routing.SelectedRouteIdentity) netlink.Route {
	mask := net.CIDRMask(prefix.Bits(), prefix.Addr().BitLen())
	route := netlink.Route{
		Dst:       &net.IPNet{IP: prefix.Addr().AsSlice(), Mask: mask},
		Table:     identity.Table,
		LinkIndex: identity.IfIndex,
		Priority:  int(identity.Metric),
		Protocol:  netlink.RouteProtocol(identity.Protocol),
	}
	if identity.NextHop != "" {
		if gw, err := netip.ParseAddr(identity.NextHop); err == nil {
			route.Gw = gw.AsSlice()
		}
		route.Scope = netlink.Scope(unix.RT_SCOPE_UNIVERSE)
	} else {
		route.Scope = netlink.Scope(unix.RT_SCOPE_LINK)
	}
	return route
}

// NormalizeSelectedRoute computes the exact Linux identity for the desired
// route without any mutation (08D1 §4.1): table 254, the desired ifindex,
// the platform-native RTPROT_STATIC protocol, the IPv6 metric
// normalization, and link/universe scope by target.
func (Executor) NormalizeSelectedRoute(_ context.Context, desired routing.SelectedRouteDesired) (routing.SelectedRouteIdentity, error) {
	if !desired.Prefix.IsValid() || desired.Prefix != desired.Prefix.Masked() {
		return routing.SelectedRouteIdentity{}, fmt.Errorf("selected route prefix %v is not canonical", desired.Prefix)
	}
	if desired.IfIndex <= 0 {
		return routing.SelectedRouteIdentity{}, fmt.Errorf("selected route %v has no interface", desired.Prefix)
	}
	identity := routing.SelectedRouteIdentity{
		Table:    selectedRouteTable,
		IfIndex:  desired.IfIndex,
		Protocol: selectedRouteProtocolLinux,
		Metric:   uint32(selectedRouteMetric(desired.Prefix)),
	}
	// The IPv6 kernel does not carry the route scope attribute: read-back
	// always reports 0, so the exact identity normalizes v6 scope to 0
	// (§4.1). IPv4 keeps link/universe by target.
	if desired.Prefix.Addr().Is4() {
		identity.Scope = routing.ScopeLink
	}
	if desired.Gateway.IsValid() {
		identity.NextHop = desired.Gateway.String()
		if desired.Prefix.Addr().Is4() {
			identity.Scope = routing.ScopeUniverse
		}
	}
	if err := identity.Validate(desired.Prefix); err != nil {
		return routing.SelectedRouteIdentity{}, err
	}
	return identity, nil
}

func netipAddr(ip net.IP) netip.Addr {
	if ip == nil {
		return netip.Addr{}
	}
	if addr, ok := netip.AddrFromSlice(ip); ok {
		return addr.Unmap()
	}
	return netip.Addr{}
}

func netipAddrsEqual(a, b netip.Addr) bool {
	return a.Unmap() == b.Unmap()
}

// PreflightSelectedRoute reads only the exact prefix rows (no full FIB) and
// refuses any unauthorized same-prefix row before the Applying checkpoint
// (08D1 §4.2). The rules are the shared planner's: an Owned record tolerates
// its exact Desired, its exact previous Owned and checkpoint-authorized park
// rows only; a record without Owned requires the prefix to be empty.
func (Executor) PreflightSelectedRoute(_ context.Context, prefix netip.Prefix, _ routing.SelectedRouteIdentity, record *routing.SelectedRoute) error {
	kernelMu.Lock()
	defer kernelMu.Unlock()
	rows, err := selectedRouteRows(familyOf(prefix), prefix)
	if err != nil {
		return err
	}
	if _, err := selectedRoutePlan(rows, prefix, record); err != nil {
		return err
	}
	return nil
}

// ReconcileSelectedRoute makes the kernel row for one registered destination
// match the desired route exactly (08D1 §8). record is the registry record
// for the destination; nil means the destination was never registered, which
// makes every same-prefix row foreign. EEXIST/EBUSY is re-read and
// classified, never unconditional success.
func (Executor) ReconcileSelectedRoute(_ context.Context, desired routing.SelectedRouteDesired, record *routing.SelectedRoute) (routing.SelectedReconcileResult, error) {
	kernelMu.Lock()
	defer kernelMu.Unlock()

	if !desired.Prefix.IsValid() || desired.Prefix != desired.Prefix.Masked() {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route prefix %v is not canonical", desired.Prefix)
	}
	if desired.IfIndex <= 0 {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route %v has no interface", desired.Prefix)
	}
	family := netlink.FAMILY_V4
	if !desired.Prefix.Addr().Is4() {
		family = netlink.FAMILY_V6
	}

	existing, err := selectedRouteRows(family, desired.Prefix)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	action, err := selectedRoutePlan(existing, desired.Prefix, record)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	if record == nil {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route %v is not registered", desired.Prefix)
	}
	if action != routing.SelectedActionNone {
		if err := denyFencedRouteMutation(desired.Prefix, record.Desired); err != nil {
			return routing.SelectedReconcileResult{}, err
		}
	}
	mutated := false
	switch action {
	case routing.SelectedActionNone:
		// Nothing to do; the read-back below still proves the exact row.
	case routing.SelectedActionAdd:
		route := selectedRouteFor(desired.Prefix, record.Desired)
		if err := netlink.RouteAdd(&route); err != nil && !errors.Is(err, syscall.EEXIST) && !errors.Is(err, syscall.EBUSY) {
			return routing.SelectedReconcileResult{}, err
		}
		mutated = true
	case routing.SelectedActionReplace:
		// RouteReplace runs only after the exact previous ownership proof in
		// the plan; create/verify the desired row before stale cleanup.
		route := selectedRouteFor(desired.Prefix, record.Desired)
		if err := netlink.RouteReplace(&route); err != nil {
			return routing.SelectedReconcileResult{}, err
		}
		mutated = true
	}

	// Read back: only one exact Desired row with no stale Owned/foreign row
	// proves success.
	rows, err := selectedRouteRows(family, desired.Prefix)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	verified, err := selectedRoutePlan(rows, desired.Prefix, record)
	if err != nil {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route %v is not exactly present after the apply: %w", desired.Prefix, err)
	}
	if verified != routing.SelectedActionNone {
		return routing.SelectedReconcileResult{}, fmt.Errorf("selected route %v still needs %d after the apply", desired.Prefix, verified)
	}
	return routing.SelectedReconcileResult{Mutated: mutated, Verified: record.Desired}, nil
}

// PreflightTransferredSelectedRoute is the handover-only planner path. The
// kernel lock covers the fresh prefix read and the exact durable park/source
// authorization check; ordinary PreflightSelectedRoute never accepts a park
// supplied by this journal.
func (Executor) PreflightTransferredSelectedRoute(_ context.Context, prefix netip.Prefix, desired routing.SelectedRouteIdentity, record *routing.SelectedRoute, auth routing.HandoverParkAuthorization) error {
	if record == nil || !prefix.IsValid() || prefix != prefix.Masked() || record.Prefix != prefix || desired != auth.TargetIdentity {
		return fmt.Errorf("transferred selected-route preflight has inconsistent target identity")
	}
	kernelMu.Lock()
	defer kernelMu.Unlock()
	rows, err := selectedRouteRows(familyOf(prefix), prefix)
	if err != nil {
		return err
	}
	_, err = routing.PlanTransferredSelectedRoute(projectSelectedKernelRows(rows, prefix), record, auth)
	return err
}

// ReconcileTransferredSelectedRoute installs the target route while the exact
// journal park remains present. The same kernel lock covers fresh preflight,
// mutation and read-back so a replaced park or reappeared source route fails
// closed before success is reported.
func (Executor) ReconcileTransferredSelectedRoute(_ context.Context, desired routing.SelectedRouteDesired, record *routing.SelectedRoute, auth routing.HandoverParkAuthorization) (routing.SelectedReconcileResult, error) {
	if record == nil || !desired.Prefix.IsValid() || desired.Prefix != desired.Prefix.Masked() ||
		desired.Prefix != record.Prefix || desired.Role != record.Role || desired.IfIndex <= 0 ||
		auth.TargetIdentity != record.Desired || auth.Prefix != desired.Prefix {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred selected-route reconcile has inconsistent target identity")
	}
	kernelMu.Lock()
	defer kernelMu.Unlock()
	if err := requireHandoverPermit(auth, routing.HandoverWriteTargetInstall); err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	if record.State != routing.SelectedApplying && record.State != routing.SelectedActive {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred selected route %s requires applying or active state", desired.Prefix)
	}
	rows, err := selectedRouteRows(familyOf(desired.Prefix), desired.Prefix)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	action, err := routing.PlanTransferredSelectedRoute(projectSelectedKernelRows(rows, desired.Prefix), record, auth)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	mutated := false
	if action == routing.SelectedActionAdd {
		route := selectedRouteFor(desired.Prefix, record.Desired)
		if err := netlink.RouteAdd(&route); err != nil && !errors.Is(err, syscall.EEXIST) && !errors.Is(err, syscall.EBUSY) {
			return routing.SelectedReconcileResult{}, err
		}
		mutated = true
	}
	rows, err = selectedRouteRows(familyOf(desired.Prefix), desired.Prefix)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	verified, err := routing.PlanTransferredSelectedRoute(projectSelectedKernelRows(rows, desired.Prefix), record, auth)
	if err != nil {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred selected route %s failed read-back: %w", desired.Prefix, err)
	}
	if verified != routing.SelectedActionNone {
		return routing.SelectedReconcileResult{}, fmt.Errorf("transferred selected route %s is not installed", desired.Prefix)
	}
	return routing.SelectedReconcileResult{Mutated: mutated, Verified: record.Desired}, nil
}

// RemoveSelectedRoute is state-aware and exact (08D1 §8): it deletes the
// previous Owned when present; Applying additionally authorizes the exact
// Desired as an in-flight candidate; Pending never deletes Desired; Retiring
// deletes Owned plus Desired only when RetireDesired=true. Every candidate
// is re-read and identity-checked before deletion; foreign rows remain
// untouched; an already-absent authorized identity is success.
func (Executor) RemoveSelectedRoute(_ context.Context, record routing.SelectedRoute) error {
	kernelMu.Lock()
	defer kernelMu.Unlock()

	if !record.Prefix.IsValid() || record.Prefix != record.Prefix.Masked() {
		return fmt.Errorf("selected route prefix %v is not canonical", record.Prefix)
	}
	family := netlink.FAMILY_V4
	if !record.Prefix.Addr().Is4() {
		family = netlink.FAMILY_V6
	}
	rows, err := selectedRouteRows(family, record.Prefix)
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
	case routing.SelectedPending:
		// Pending never deletes the Desired: the mutation was never
		// authorized.
	case routing.SelectedActive:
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
			projected := selectedKernelRow(row, record.Prefix)
			if !routing.SelectedRowMatchesIdentity(projected, candidate) {
				continue
			}
			if err := denyFencedRouteMutation(record.Prefix, candidate); err != nil {
				return err
			}
			if err := netlink.RouteDel(&row); err != nil && !os.IsNotExist(err) {
				return err
			}
			break
		}
	}
	return nil
}

func (Executor) WithdrawHandoverSourceRoute(_ context.Context, record routing.SelectedRoute, auth routing.HandoverParkAuthorization) error {
	kernelMu.Lock()
	defer kernelMu.Unlock()
	if err := requireHandoverPermit(auth, routing.HandoverWriteSourceWithdraw); err != nil {
		return err
	}
	if record.Prefix != auth.Prefix || record.Role != auth.SourceRole || record.Desired != auth.SourceIdentity {
		return fmt.Errorf("handover source withdrawal does not match the fenced source identity")
	}
	rows, err := selectedRouteRows(familyOf(record.Prefix), record.Prefix)
	if err != nil {
		return err
	}
	parkPresent := false
	sourceRow := -1
	targetPresent := false
	for i, row := range rows {
		projected := selectedKernelRow(row, record.Prefix)
		if projected.Kind == routing.SelectedKernelPark && projected.Park == auth.ParkIdentity {
			parkPresent = true
		}
		if projected.Kind == routing.SelectedKernelRoute {
			if projected.Route == auth.SourceIdentity {
				sourceRow = i
			}
			if projected.Route == auth.TargetIdentity {
				targetPresent = true
			}
		}
	}
	if !parkPresent || targetPresent {
		return fmt.Errorf("handover source withdrawal for %s lacks the exact park or target state", record.Prefix)
	}
	if sourceRow >= 0 {
		if err := netlink.RouteDel(&rows[sourceRow]); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	rows, err = selectedRouteRows(familyOf(record.Prefix), record.Prefix)
	if err != nil {
		return err
	}
	for _, row := range rows {
		projected := selectedKernelRow(row, record.Prefix)
		if projected.Kind == routing.SelectedKernelRoute &&
			(projected.Route == auth.SourceIdentity || projected.Route == auth.TargetIdentity) {
			return fmt.Errorf("handover source withdrawal for %s did not leave only the exact park", record.Prefix)
		}
	}
	return nil
}

func (Executor) RestoreHandoverSourceRoute(_ context.Context, desired routing.SelectedRouteDesired, record *routing.SelectedRoute, auth routing.HandoverParkAuthorization) (routing.SelectedReconcileResult, error) {
	kernelMu.Lock()
	defer kernelMu.Unlock()
	if err := requireHandoverPermit(auth, routing.HandoverWriteSourceRestore); err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	restoreIdentity := auth.CommittedOwnerRestoreIdentity()
	if record == nil || desired.Prefix != auth.Prefix || desired.Role != auth.SourceRole ||
		record.Prefix != auth.Prefix || record.Role != auth.SourceRole || record.Desired != restoreIdentity ||
		desired.IfIndex != restoreIdentity.IfIndex ||
		(auth.RestoreToadGeneration != 0 && record.ToadGeneration != auth.RestoreToadGeneration) {
		return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore does not match the fenced restore identity/generation")
	}
	rows, err := selectedRouteRows(familyOf(auth.Prefix), auth.Prefix)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	parkCount, sourceCount := 0, 0
	for _, row := range rows {
		projected := selectedKernelRow(row, auth.Prefix)
		if projected.Kind == routing.SelectedKernelPark && projected.Park == auth.ParkIdentity {
			parkCount++
		}
		if projected.Kind == routing.SelectedKernelRoute {
			if projected.Route != restoreIdentity {
				return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s found an old or foreign selected row", auth.Prefix)
			}
			sourceCount++
		}
		if projected.Kind == routing.SelectedKernelForeign {
			return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s found a foreign row: %s", auth.Prefix, projected.Description)
		}
	}
	if parkCount != 1 || sourceCount > 1 {
		return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s requires one exact park and no duplicate restore row", auth.Prefix)
	}
	mutated := false
	if sourceCount == 0 {
		route := selectedRouteFor(auth.Prefix, restoreIdentity)
		if err := netlink.RouteAdd(&route); err != nil && !errors.Is(err, syscall.EEXIST) && !errors.Is(err, syscall.EBUSY) {
			return routing.SelectedReconcileResult{}, err
		}
		mutated = true
	}
	rows, err = selectedRouteRows(familyOf(auth.Prefix), auth.Prefix)
	if err != nil {
		return routing.SelectedReconcileResult{}, err
	}
	verifiedCount := 0
	for _, row := range rows {
		projected := selectedKernelRow(row, auth.Prefix)
		if projected.Kind == routing.SelectedKernelRoute && projected.Route == restoreIdentity {
			verifiedCount++
		} else if projected.Kind == routing.SelectedKernelRoute {
			return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s read back an old or foreign route", auth.Prefix)
		}
	}
	if verifiedCount == 1 {
		if err := verifySelectedRouteFIB(auth.Prefix, restoreIdentity); err != nil {
			return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s has no native route proof: %w", auth.Prefix, err)
		}
		return routing.SelectedReconcileResult{Mutated: mutated, Verified: restoreIdentity}, nil
	}
	return routing.SelectedReconcileResult{}, fmt.Errorf("handover source restore for %s failed exact read-back", auth.Prefix)
}

// RemoveHandoverSourceParkAfterRestore performs the proof/removal/proof
// sequence under kernelMu so no Linux route writer can interleave between the
// forwarding lookup and deletion of the exact source park.
func (Executor) RemoveHandoverSourceParkAfterRestore(_ context.Context, auth routing.HandoverParkAuthorization) error {
	kernelMu.Lock()
	defer kernelMu.Unlock()
	if err := requireHandoverPermit(auth, routing.HandoverWriteSourceParkRemoveAfterRestore); err != nil {
		return err
	}
	if !routing.IsHostPrefix(auth.Prefix) || auth.LookupDestination != auth.Prefix.Addr() {
		return fmt.Errorf("handover park removal for %s requires a route lookup bound to its exact host prefix", auth.Prefix)
	}
	rows, err := selectedRouteRows(familyOf(auth.Prefix), auth.Prefix)
	if err != nil {
		return err
	}
	if err := proveSourceRestoreRows(rows, auth, false); err == nil {
		// A previous attempt may have removed the park and crashed before its
		// journal confirmation. The durable pending intent plus a fresh exact
		// row/FIB proof is sufficient to finish that same operation.
		return verifySelectedRouteFIB(auth.Prefix, auth.CommittedOwnerRestoreIdentity())
	}
	var parkRow *netlink.Route
	if err := proveSourceRestoreRows(rows, auth, true); err != nil {
		return err
	}
	for i := range rows {
		projected := selectedKernelRow(rows[i], auth.Prefix)
		if projected.Kind == routing.SelectedKernelPark && projected.Park == auth.ParkIdentity {
			copy := rows[i]
			parkRow = &copy
			break
		}
	}
	if parkRow == nil {
		return fmt.Errorf("handover park %s disappeared before its authorized removal", auth.Prefix)
	}
	if err := verifySelectedRouteFIB(auth.Prefix, auth.CommittedOwnerRestoreIdentity()); err != nil {
		return fmt.Errorf("handover source route for %s is not selected before park removal: %w", auth.Prefix, err)
	}
	if err := netlink.RouteDel(parkRow); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove exact handover park for %s: %w", auth.Prefix, err)
	}
	rows, err = selectedRouteRows(familyOf(auth.Prefix), auth.Prefix)
	if err == nil {
		err = proveSourceRestoreRows(rows, auth, false)
	}
	if err == nil {
		err = verifySelectedRouteFIB(auth.Prefix, auth.CommittedOwnerRestoreIdentity())
	}
	if err == nil {
		return nil
	}
	// The path proof failed after deletion. Restore only the exact durable park
	// identity while the same writer lock remains held; never touch a foreign row.
	rollbackPark := parkRowFor(auth.Prefix, auth.ParkIdentity)
	rollbackErr := netlink.RouteAdd(&rollbackPark)
	if rollbackErr != nil && !errors.Is(rollbackErr, syscall.EEXIST) && !errors.Is(rollbackErr, syscall.EBUSY) {
		return errors.Join(fmt.Errorf("post-removal route proof failed for %s: %w", auth.Prefix, err),
			fmt.Errorf("restore exact handover park: %w", rollbackErr))
	}
	rows, snapshotErr := selectedRouteRows(familyOf(auth.Prefix), auth.Prefix)
	if snapshotErr == nil {
		snapshotErr = proveSourceRestoreRows(rows, auth, true)
	}
	if snapshotErr != nil {
		return errors.Join(fmt.Errorf("post-removal route proof failed for %s: %w", auth.Prefix, err),
			fmt.Errorf("exact handover park compensation is unproved: %w", snapshotErr))
	}
	return fmt.Errorf("post-removal route proof failed for %s; exact park restored and handover remains fenced: %w", auth.Prefix, err)
}

func proveSourceRestoreRows(rows []netlink.Route, auth routing.HandoverParkAuthorization, expectPark bool) error {
	sourceCount, parkCount := 0, 0
	for _, row := range rows {
		projected := selectedKernelRow(row, auth.Prefix)
		switch projected.Kind {
		case routing.SelectedKernelRoute:
			if projected.Route != auth.CommittedOwnerRestoreIdentity() {
				return fmt.Errorf("handover prefix %s has an unauthorized route during source restoration", auth.Prefix)
			}
			sourceCount++
		case routing.SelectedKernelPark:
			if projected.Park != auth.ParkIdentity {
				return fmt.Errorf("handover prefix %s has a replaced park during source restoration", auth.Prefix)
			}
			parkCount++
		case routing.SelectedKernelForeign:
			return fmt.Errorf("handover prefix %s has a foreign row during source restoration: %s", auth.Prefix, projected.Description)
		default:
			return fmt.Errorf("handover prefix %s has unknown row kind %q", auth.Prefix, projected.Kind)
		}
	}
	if sourceCount != 1 || (expectPark && parkCount != 1) || (!expectPark && parkCount != 0) {
		return fmt.Errorf("handover prefix %s route/park rows are source=%d park=%d; expected source=1 park=%t", auth.Prefix, sourceCount, parkCount, expectPark)
	}
	return nil
}

func verifySelectedRouteFIB(prefix netip.Prefix, expected routing.SelectedRouteIdentity) error {
	if !routing.IsHostPrefix(prefix) {
		return fmt.Errorf("prefix %s is wider than a host route", prefix)
	}
	family := familyOf(prefix)
	rules, err := netlink.RuleList(family)
	if err != nil {
		return fmt.Errorf("read route rules for %s: %w", prefix, err)
	}
	for _, rule := range rules {
		if rule.Family != family {
			continue
		}
		if rule.Src != nil || rule.IifName != "" || rule.OifName != "" || rule.Mark != 0 || rule.Mask != nil ||
			rule.UIDRange != nil || rule.Sport != nil || rule.Dport != nil || rule.IPProto != 0 || rule.Tos != 0 ||
			(rule.Flow != 0 && rule.Flow != -1) || rule.TunID != 0 {
			return fmt.Errorf("route rule at priority %d has a selector unavailable to an unbound path lookup", rule.Priority)
		}
	}
	paths, err := netlink.RouteGetWithOptions(prefix.Addr().AsSlice(), nil)
	if err != nil {
		return fmt.Errorf("native route lookup for %s: %w", prefix, err)
	}
	if len(paths) != 1 {
		return fmt.Errorf("native route lookup for %s returned %d paths", prefix, len(paths))
	}
	return verifySelectedRouteFIBPath(prefix, expected, paths[0])
}

func verifySelectedRouteFIBPath(prefix netip.Prefix, expected routing.SelectedRouteIdentity, actual netlink.Route) error {
	// RTM_GETROUTE proves the forwarding path but does not report protocol or
	// scope. The caller first verifies those exact writer-controlled fields
	// through selectedRouteRows, so compare only fields exposed by the FIB lookup.
	if actual.Table != expected.Table || actual.LinkIndex != expected.IfIndex || ipString(actual.Gw) != expected.NextHop ||
		actual.Priority != int(expected.Metric) {
		return fmt.Errorf("native route lookup for %s selected table=%d ifindex=%d gateway=%s metric=%d; expected table=%d ifindex=%d gateway=%s metric=%d",
			prefix, actual.Table, actual.LinkIndex, ipString(actual.Gw), actual.Priority,
			expected.Table, expected.IfIndex, expected.NextHop, expected.Metric)
	}
	return nil
}

func (Executor) RemoveHandoverTargetRoute(_ context.Context, record routing.SelectedRoute, auth routing.HandoverParkAuthorization) error {
	kernelMu.Lock()
	defer kernelMu.Unlock()
	if err := requireHandoverPermit(auth, routing.HandoverWriteTargetRemove); err != nil {
		return err
	}
	if record.Prefix != auth.Prefix || record.Role != auth.TargetRole ||
		(record.Desired != auth.TargetIdentity && (record.Owned == nil || *record.Owned != auth.TargetIdentity)) {
		return fmt.Errorf("handover target removal does not match the fenced target identity")
	}
	rows, err := selectedRouteRows(familyOf(auth.Prefix), auth.Prefix)
	if err != nil {
		return err
	}
	parkPresent, sourcePresent := false, false
	for _, row := range rows {
		projected := selectedKernelRow(row, auth.Prefix)
		if projected.Kind == routing.SelectedKernelPark && projected.Park == auth.ParkIdentity {
			parkPresent = true
		}
		if projected.Kind == routing.SelectedKernelRoute && projected.Route == auth.SourceIdentity {
			sourcePresent = true
		}
	}
	if !parkPresent {
		return fmt.Errorf("handover target removal for %s requires the exact park", auth.Prefix)
	}
	_ = sourcePresent
	for _, row := range rows {
		projected := selectedKernelRow(row, auth.Prefix)
		if projected.Kind == routing.SelectedKernelRoute && projected.Route == auth.TargetIdentity {
			if err := netlink.RouteDel(&row); err != nil && !os.IsNotExist(err) {
				return err
			}
			break
		}
	}
	rows, err = selectedRouteRows(familyOf(auth.Prefix), auth.Prefix)
	if err != nil {
		return err
	}
	for _, row := range rows {
		projected := selectedKernelRow(row, auth.Prefix)
		if projected.Kind == routing.SelectedKernelRoute && projected.Route == auth.TargetIdentity {
			return fmt.Errorf("handover target removal for %s failed exact read-back", auth.Prefix)
		}
	}
	return nil
}

func ipString(ip net.IP) string {
	if ip == nil {
		return ""
	}
	return ip.String()
}
