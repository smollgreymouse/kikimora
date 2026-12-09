//go:build linux

package netlink

import (
	"context"
	"net/netip"
	"reflect"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	vnl "github.com/vishvananda/netlink"
)

func TestRouteForOperationPreservesProtocol(t *testing.T) {
	op := routing.Operation{
		Kind:     "route",
		Prefix:   "192.0.2.10/32",
		Table:    endpointTable,
		IfIndex:  7,
		Metric:   3,
		Gateway:  "192.0.2.1",
		Protocol: 99,
	}
	route, err := routeForOperation(op)
	if err != nil {
		t.Fatal(err)
	}
	if int(route.Protocol) != 99 || route.Table != endpointTable || route.LinkIndex != 7 || route.Priority != 3 {
		t.Fatalf("route conversion lost ownership fields: %+v", route)
	}
}

func TestRequireHandoverPermitAllowsCommittedOwnerRestorePhase(t *testing.T) {
	prefix := netip.MustParsePrefix("203.0.113.99/32")
	authorization := routing.HandoverParkAuthorization{
		OperationID:    "restore-owner",
		ActivationID:   "activation",
		ModeGeneration: 1,
		Zone:           "bypass",
		SourceZone:     "secondary",
		Prefix:         prefix,
		SourceRole:     "secondary",
		TargetKind:     routing.HandoverTargetRestoreCommittedOwner,
		RecoveryAction: routing.HandoverRecoveryRestoreCommittedOwner,
		PermitRevision: 1,
		SourceIdentity: routing.SelectedRouteIdentity{
			Table: routing.ManagedSelectedRouteTable, IfIndex: 4, Protocol: endpointRouteProtocol,
		},
		ParkIdentity: routing.SelectedParkIdentity{
			Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
			Protocol: endpointRouteProtocol, Metric: routing.ManagedParkMetric,
		},
		WriteAction: routing.HandoverWriteSourceRestore,
	}
	writer := Executor{}
	if err := writer.ArmSelectedRouteHandoverFence(context.Background(), authorization); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := writer.ReleaseSelectedRouteHandoverFence(context.Background(), authorization.OperationID); err != nil {
			t.Errorf("release handover fence: %v", err)
		}
	})

	kernelMu.Lock()
	err := requireHandoverPermit(authorization, routing.HandoverWriteSourceRestore)
	kernelMu.Unlock()
	if err != nil {
		t.Fatalf("durable committed-owner restore phase was rejected: %v", err)
	}
}

func TestRequireHandoverPermitStillRequiresRollbackForOrdinaryRestore(t *testing.T) {
	prefix := netip.MustParsePrefix("203.0.113.100/32")
	authorization := routing.HandoverParkAuthorization{
		OperationID:    "rollback-source",
		ActivationID:   "activation",
		ModeGeneration: 1,
		Zone:           "bypass",
		SourceZone:     "secondary",
		Prefix:         prefix,
		SourceRole:     "secondary",
		TargetKind:     routing.HandoverTargetRole,
		TargetRole:     "primary",
		PermitRevision: 1,
		SourceIdentity: routing.SelectedRouteIdentity{
			Table: routing.ManagedSelectedRouteTable, IfIndex: 4, Protocol: endpointRouteProtocol,
		},
		TargetIdentity: routing.SelectedRouteIdentity{
			Table: routing.ManagedSelectedRouteTable, IfIndex: 5, Protocol: endpointRouteProtocol,
		},
		ParkIdentity: routing.SelectedParkIdentity{
			Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
			Protocol: endpointRouteProtocol, Metric: routing.ManagedParkMetric,
		},
		WriteAction: routing.HandoverWriteSourceRestore,
	}
	writer := Executor{}
	if err := writer.ArmSelectedRouteHandoverFence(context.Background(), authorization); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := writer.ReleaseSelectedRouteHandoverFence(context.Background(), authorization.OperationID); err != nil {
			t.Errorf("release handover fence: %v", err)
		}
	})

	kernelMu.Lock()
	err := requireHandoverPermit(authorization, routing.HandoverWriteSourceRestore)
	kernelMu.Unlock()
	if err == nil {
		t.Fatal("ordinary source restore without a durable rollback phase was accepted")
	}
}

func TestHandoverDenyOnlyHoldSurvivesLegacyReleaseAndExactRebind(t *testing.T) {
	ctx := context.Background()
	oldID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	nextID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	stopID := "cccccccccccccccccccccccccccccccc"
	prefixes := []netip.Prefix{
		netip.MustParsePrefix("203.0.113.11/32"),
		netip.MustParsePrefix("203.0.113.12/32"),
	}
	entries := make([]routing.SelectedRouteHandoverHoldEntry, 0, len(prefixes))
	writer := Executor{}
	kernelMu.Lock()
	for key := range handoverFences {
		delete(handoverFences, key)
	}
	for key := range handoverHolds {
		delete(handoverHolds, key)
	}
	kernelMu.Unlock()
	t.Cleanup(func() {
		kernelMu.Lock()
		for key := range handoverFences {
			delete(handoverFences, key)
		}
		for key := range handoverHolds {
			delete(handoverHolds, key)
		}
		kernelMu.Unlock()
	})
	for _, prefix := range prefixes {
		source := routing.SelectedRouteIdentity{
			Table: routing.ManagedSelectedRouteTable, IfIndex: 4, Protocol: endpointRouteProtocol,
			Metric: 0, Scope: routing.ScopeLink,
		}
		park := routing.SelectedParkIdentity{
			Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
			Protocol: endpointRouteProtocol, Metric: routing.ManagedParkMetric,
		}
		entries = append(entries, routing.SelectedRouteHandoverHoldEntry{
			Prefix: prefix, Source: routing.SelectedDNS, SourceIdentity: source, ParkIdentity: park,
		})
		auth := routing.HandoverParkAuthorization{
			OperationID: oldID, ActivationID: "activation", ModeGeneration: 1,
			Zone: "bypass", SourceZone: "secondary", Prefix: prefix,
			LookupDestination: prefix.Addr(), SourceRole: "secondary", TargetKind: routing.HandoverTargetDirect,
			PermitRevision: 1, SourceIdentity: source, ParkIdentity: park,
		}
		if err := writer.ArmSelectedRouteHandoverFence(ctx, auth); err != nil {
			t.Fatal(err)
		}
	}
	oldHold := routing.SelectedRouteHandoverHold{
		OperationID: oldID, OriginOperationID: oldID, StopRequestID: stopID, Revision: 2,
		ActivationID: "activation", ModeGeneration: 1, Zone: "bypass", SourceZone: "secondary",
		SourceRole: "secondary", TargetKind: routing.HandoverTargetDirect, Entries: entries,
	}
	if err := writer.SetSelectedRouteHandoverHold(ctx, nil, oldHold); err != nil {
		t.Fatalf("convert the completed writer fence to a deny-only hold: %v", err)
	}
	if err := writer.ReleaseSelectedRouteHandoverFence(ctx, oldID); err != nil {
		t.Fatal(err)
	}
	oldPermit := routing.HandoverParkAuthorization{
		OperationID: oldID, ActivationID: "activation", ModeGeneration: 1,
		Zone: "bypass", SourceZone: "secondary", Prefix: prefixes[0],
		LookupDestination: prefixes[0].Addr(), SourceRole: "secondary", TargetKind: routing.HandoverTargetDirect,
		PermitRevision: 1, SourceIdentity: entries[0].SourceIdentity, ParkIdentity: entries[0].ParkIdentity,
		WriteAction: routing.HandoverWriteSourceWithdraw,
	}
	kernelMu.Lock()
	err := requireHandoverPermit(oldPermit, routing.HandoverWriteSourceWithdraw)
	denied := denyFencedRouteMutation(prefixes[0], entries[0].SourceIdentity)
	outside := denyFencedRouteMutation(netip.MustParsePrefix("203.0.113.99/32"), entries[0].SourceIdentity)
	kernelMu.Unlock()
	if err == nil || denied == nil || outside != nil {
		t.Fatalf("hold must reject old permits and protected writes only: permit=%v protected=%v outside=%v", err, denied, outside)
	}

	narrowed := oldHold
	narrowed.OperationID = nextID
	narrowed.Entries = narrowed.Entries[:1]
	if err := writer.SetSelectedRouteHandoverHold(ctx, &oldHold, narrowed); err == nil {
		t.Fatal("hold rebind accepted a narrowed protected-key set")
	}
	successor := oldHold
	successor.OperationID = nextID
	if err := writer.SetSelectedRouteHandoverHold(ctx, &oldHold, successor); err != nil {
		t.Fatalf("rebind the deny-only hold to the durable successor: %v", err)
	}
	if err := writer.ReleaseSelectedRouteHandoverFence(ctx, oldID); err != nil {
		t.Fatal(err)
	}
	current := successor
	successor = oldHold
	successor.OperationID = "dddddddddddddddddddddddddddddddd"
	if err := writer.SetSelectedRouteHandoverHold(ctx, &oldHold, successor); err == nil {
		t.Fatal("rebind accepted the origin id when a later successor owns the current hold")
	}
	if err := writer.SetSelectedRouteHandoverHold(ctx, &current, successor); err != nil {
		t.Fatalf("rebind the chained hold from its current successor: %v", err)
	}

	// Simulate process restart: only the checked successor receipt remains.
	kernelMu.Lock()
	for key := range handoverHolds {
		delete(handoverHolds, key)
	}
	kernelMu.Unlock()
	if err := writer.SetSelectedRouteHandoverHold(ctx, &current, successor); err != nil {
		t.Fatalf("reconstruct the hold after restart from its durable receipt: %v", err)
	}
	kernelMu.Lock()
	stillDenied := denyFencedRouteMutation(prefixes[0], entries[0].SourceIdentity)
	kernelMu.Unlock()
	if stillDenied == nil {
		t.Fatal("reconstructed deny-only hold did not block the protected route")
	}
	if err := writer.ReleaseSelectedRouteHandoverHold(ctx, successor); err != nil {
		t.Fatalf("release exact hold after final proof: %v", err)
	}
	kernelMu.Lock()
	allowed := denyFencedRouteMutation(prefixes[0], entries[0].SourceIdentity)
	kernelMu.Unlock()
	if allowed != nil {
		t.Fatalf("exact hold release did not restore ordinary writes: %v", allowed)
	}
}

func TestVerifySelectedRouteFIBPathIgnoresUnreportedIdentityFields(t *testing.T) {
	prefix := netip.MustParsePrefix("203.0.113.99/32")
	expected := routing.SelectedRouteIdentity{
		Table: routing.ManagedSelectedRouteTable, IfIndex: 4, Protocol: endpointRouteProtocol,
		Metric: 0, Scope: routing.ScopeLink,
	}
	actual := vnl.Route{
		Table: routing.ManagedSelectedRouteTable, LinkIndex: 4, Priority: 0,
		Protocol: 0, Scope: 0,
	}
	if err := verifySelectedRouteFIBPath(prefix, expected, actual); err != nil {
		t.Fatalf("FIB lookup omitted protocol/scope despite selecting the exact forwarding path: %v", err)
	}
}

func TestVerifySelectedRouteFIBPathRejectsDifferentInterface(t *testing.T) {
	prefix := netip.MustParsePrefix("203.0.113.99/32")
	expected := routing.SelectedRouteIdentity{
		Table: routing.ManagedSelectedRouteTable, IfIndex: 4, Protocol: endpointRouteProtocol,
	}
	actual := vnl.Route{Table: routing.ManagedSelectedRouteTable, LinkIndex: 5}
	if err := verifySelectedRouteFIBPath(prefix, expected, actual); err == nil {
		t.Fatal("FIB lookup selecting a different interface was accepted")
	}
}

func TestEndpointPolicyPlanReconcilesCompleteSet(t *testing.T) {
	current := routing.KernelState{
		Routes: []routing.Operation{
			{Kind: "unreachable", Family: vnl.FAMILY_V4, Prefix: "0.0.0.0/0", Table: endpointTable, Metric: 32767, Protocol: endpointRouteProtocol},
			{Kind: "unreachable", Family: vnl.FAMILY_V6, Prefix: "::/0", Table: endpointTable, Metric: 32767, Protocol: endpointRouteProtocol},
			{Kind: "route", Family: vnl.FAMILY_V4, Prefix: "192.0.2.10/32", Table: endpointTable, IfIndex: 2, Metric: 1, Gateway: "192.0.2.1", Protocol: endpointRouteProtocol},
			{Kind: "route", Family: vnl.FAMILY_V4, Prefix: "192.0.2.11/32", Table: endpointTable, IfIndex: 2, Metric: 1, Gateway: "192.0.2.1", Protocol: endpointRouteProtocol},
		},
		Rules: []routing.Operation{
			{Kind: "rule", Family: vnl.FAMILY_V4, Prefix: "192.0.2.10/32", Table: endpointTable, Priority: 50},
			{Kind: "rule", Family: vnl.FAMILY_V4, Prefix: "192.0.2.11/32", Table: endpointTable, Priority: 50},
		},
	}
	policy := endpoint.Policy{
		Role: "primary", Zone: "primary", Priority: 50,
		Routes: []endpoint.Route{
			{Prefix: netip.MustParsePrefix("192.0.2.11/32"), Gateway: netip.MustParseAddr("192.0.2.1"), IfIndex: 2, Metric: 1},
			{Prefix: netip.MustParsePrefix("192.0.2.12/32"), Gateway: netip.MustParseAddr("192.0.2.1"), IfIndex: 2, Metric: 1},
		},
	}
	ops, err := endpointPolicyPlan(current, policy, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []routing.Operation{
		{Kind: "route", Family: vnl.FAMILY_V4, Prefix: "192.0.2.12/32", Table: endpointTable, IfIndex: 2, Metric: 1, Gateway: "192.0.2.1", Protocol: endpointRouteProtocol},
		{Kind: "rule", Family: vnl.FAMILY_V4, Prefix: "192.0.2.12/32", Table: endpointTable, Priority: 50},
		{Kind: "delete-rule", Family: vnl.FAMILY_V4, Prefix: "192.0.2.10/32", Table: endpointTable, Priority: 50},
		{Kind: "delete-route", Family: vnl.FAMILY_V4, Prefix: "192.0.2.10/32", Table: endpointTable, IfIndex: 2, Metric: 1, Gateway: "192.0.2.1", Protocol: endpointRouteProtocol},
	}
	if !reflect.DeepEqual(ops, want) {
		t.Fatalf("unexpected reconciliation plan:\n got=%#v\nwant=%#v", ops, want)
	}
}

func TestEndpointPolicyPlanKeepsSharedRoute(t *testing.T) {
	current := routing.KernelState{
		Routes: []routing.Operation{
			{Kind: "route", Family: vnl.FAMILY_V6, Prefix: "2001:db8::10/128", Table: endpointTable, IfIndex: 3, Metric: 1, Gateway: "2001:db8::1", Protocol: endpointRouteProtocol},
		},
		Rules: []routing.Operation{
			{Kind: "rule", Family: vnl.FAMILY_V6, Prefix: "2001:db8::10/128", Table: endpointTable, Priority: 50},
			{Kind: "rule", Family: vnl.FAMILY_V6, Prefix: "2001:db8::10/128", Table: endpointTable, Priority: 51},
		},
	}
	policy := endpoint.Policy{Role: "primary", Zone: "primary", Priority: 50}
	ops, err := endpointPolicyPlan(current, policy, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || ops[0].Kind != "delete-rule" {
		t.Fatalf("shared endpoint route was garbage-collected: %#v", ops)
	}
}

func TestEndpointPolicyPlanIsIdempotent(t *testing.T) {
	prefix := netip.MustParsePrefix("2001:db8::10/128")
	policy := endpoint.Policy{
		Role: "secondary", Zone: "secondary", Priority: 51,
		Routes: []endpoint.Route{{Prefix: prefix, Gateway: netip.MustParseAddr("2001:db8::1"), IfIndex: 3, Metric: 1}},
	}
	current := routing.KernelState{
		Routes: []routing.Operation{
			{Kind: "unreachable", Family: vnl.FAMILY_V4, Prefix: "0.0.0.0/0", Table: endpointTable, Metric: 32767, Protocol: endpointRouteProtocol},
			{Kind: "unreachable", Family: vnl.FAMILY_V6, Prefix: "::/0", Table: endpointTable, Metric: 32767, Protocol: endpointRouteProtocol},
			{Kind: "route", Family: vnl.FAMILY_V6, Prefix: prefix.String(), Table: endpointTable, IfIndex: 3, Metric: 1, Gateway: "2001:db8::1", Protocol: endpointRouteProtocol},
		},
		Rules: []routing.Operation{{Kind: "rule", Family: vnl.FAMILY_V6, Prefix: prefix.String(), Table: endpointTable, Priority: 51}},
	}
	ops, err := endpointPolicyPlan(current, policy, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 0 {
		t.Fatalf("idempotent reconciliation produced mutations: %#v", ops)
	}
}

func TestEndpointPolicyPlanIsSafeAtEveryFailureBoundary(t *testing.T) {
	policy := endpoint.Policy{
		Role: "primary", Zone: "primary", Priority: 50,
		Routes: []endpoint.Route{
			{Prefix: netip.MustParsePrefix("192.0.2.12/32"), Gateway: netip.MustParseAddr("192.0.2.1"), IfIndex: 2, Metric: 1},
			{Prefix: netip.MustParsePrefix("2001:db8::12/128"), Gateway: netip.MustParseAddr("2001:db8::1"), IfIndex: 3, Metric: 1},
		},
	}
	ops, err := endpointPolicyPlan(routing.KernelState{}, policy, false)
	if err != nil {
		t.Fatal(err)
	}
	state := routing.KernelState{}
	for boundary, op := range ops {
		applyModelOperation(&state, op)
		assertEndpointRulesProtected(t, state, boundary+1)
	}
}

func assertEndpointRulesProtected(t *testing.T, state routing.KernelState, boundary int) {
	t.Helper()
	for _, rule := range state.Rules {
		if rule.Kind != "rule" || rule.Table != endpointTable {
			continue
		}
		wantDefault := "0.0.0.0/0"
		if rule.Family == vnl.FAMILY_V6 {
			wantDefault = "::/0"
		}
		hasSentinel, hasRoute := false, false
		for _, route := range state.Routes {
			if route.Kind == "unreachable" && route.Table == endpointTable && route.Prefix == wantDefault {
				hasSentinel = true
			}
			if route.Kind == "route" && route.Table == endpointTable && route.Prefix == rule.Prefix {
				hasRoute = true
			}
		}
		if !hasSentinel || !hasRoute {
			t.Fatalf("failure boundary %d exposed rule %#v without route/sentinel: routes=%#v", boundary, rule, state.Routes)
		}
	}
}

func applyModelOperation(state *routing.KernelState, op routing.Operation) {
	switch op.Kind {
	case "route", "unreachable":
		for i := range state.Routes {
			if state.Routes[i].Kind == op.Kind && state.Routes[i].Table == op.Table && state.Routes[i].Prefix == op.Prefix {
				state.Routes[i] = op
				return
			}
		}
		state.Routes = append(state.Routes, op)
	case "rule":
		for i := range state.Rules {
			if state.Rules[i].Table == op.Table && state.Rules[i].Priority == op.Priority && state.Rules[i].Prefix == op.Prefix {
				state.Rules[i] = op
				return
			}
		}
		state.Rules = append(state.Rules, op)
	case "delete-rule":
		out := state.Rules[:0]
		for _, rule := range state.Rules {
			if rule.Table == op.Table && rule.Priority == op.Priority && rule.Prefix == op.Prefix {
				continue
			}
			out = append(out, rule)
		}
		state.Rules = out
	case "delete-route":
		out := state.Routes[:0]
		for _, route := range state.Routes {
			if route.Table == op.Table && route.Prefix == op.Prefix {
				continue
			}
			out = append(out, route)
		}
		state.Routes = out
	}
}
