//go:build linux

package netlink

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/vishvananda/netlink"
)

type fakeEndpointPolicyKernel struct {
	routesRows []netlink.Route
	ruleRows   []netlink.Rule
	lookup     func(net.IP, *netlink.RouteGetOptions) ([]netlink.Route, error)
}

func (k *fakeEndpointPolicyKernel) routes(family int) ([]netlink.Route, error) {
	var rows []netlink.Route
	for _, route := range k.routesRows {
		if route.Family == family {
			rows = append(rows, cloneRoute(route))
		}
	}
	return rows, nil
}
func (k *fakeEndpointPolicyKernel) rules(family int) ([]netlink.Rule, error) {
	var rows []netlink.Rule
	for _, rule := range k.ruleRows {
		if rule.Family == family {
			rows = append(rows, rule)
		}
	}
	return rows, nil
}
func (k *fakeEndpointPolicyKernel) addRoute(route *netlink.Route) error {
	for _, existing := range k.routesRows {
		if existing.Family == route.Family && existing.Table == route.Table && sameIPNet(existing.Dst, route.Dst) {
			return errors.New("route already exists")
		}
	}
	k.routesRows = append(k.routesRows, cloneRoute(*route))
	return nil
}
func (k *fakeEndpointPolicyKernel) replaceRoute(route *netlink.Route) error {
	for index := range k.routesRows {
		if k.routesRows[index].Family == route.Family && k.routesRows[index].Table == route.Table && sameIPNet(k.routesRows[index].Dst, route.Dst) {
			k.routesRows[index] = cloneRoute(*route)
			return nil
		}
	}
	k.routesRows = append(k.routesRows, cloneRoute(*route))
	return nil
}
func (k *fakeEndpointPolicyKernel) deleteRoute(route *netlink.Route) error {
	for index := range k.routesRows {
		if reflect.DeepEqual(k.routesRows[index], *route) {
			k.routesRows = append(k.routesRows[:index], k.routesRows[index+1:]...)
			return nil
		}
	}
	return errors.New("route not found")
}
func (k *fakeEndpointPolicyKernel) addRule(rule *netlink.Rule) error {
	for _, existing := range k.ruleRows {
		if reflect.DeepEqual(existing, *rule) {
			return errors.New("rule already exists")
		}
	}
	k.ruleRows = append(k.ruleRows, *rule)
	return nil
}
func (k *fakeEndpointPolicyKernel) deleteRule(rule *netlink.Rule) error {
	for index := range k.ruleRows {
		if reflect.DeepEqual(k.ruleRows[index], *rule) {
			k.ruleRows = append(k.ruleRows[:index], k.ruleRows[index+1:]...)
			return nil
		}
	}
	return errors.New("rule not found")
}
func (k *fakeEndpointPolicyKernel) routeGet(destination net.IP, options *netlink.RouteGetOptions) ([]netlink.Route, error) {
	if k.lookup == nil {
		return nil, nil
	}
	return k.lookup(destination, options)
}

func TestReconcileEndpointPolicyLookupFailureRollsBackOnlyNewRows(t *testing.T) {
	mask := uint32(0xff)
	external := netlink.Rule{Family: netlink.FAMILY_V4, Priority: 20, Table: 254, Mark: 0, Mask: &mask}
	kernel := &fakeEndpointPolicyKernel{ruleRows: []netlink.Rule{external}}
	kernel.lookup = func(_ net.IP, options *netlink.RouteGetOptions) ([]netlink.Route, error) {
		if options.UID == nil || *options.UID != 1000 || options.Mark != 0 {
			t.Fatalf("route lookup selectors = %#v, want uid 1000 and unmarked socket", options)
		}
		endpointRuleVisible := false
		for _, rule := range kernel.ruleRows {
			if rule.Table == endpointTable && rule.Priority == 52 {
				endpointRuleVisible = true
			}
		}
		if !endpointRuleVisible {
			t.Fatal("endpoint rule was not installed before route lookup")
		}
		// The earlier external fwmark-zero rule captured the real socket.
		return []netlink.Route{{Family: netlink.FAMILY_V4, Table: 254, LinkIndex: 2}}, nil
	}

	err := (Executor{endpointKernel: kernel}).ReconcileEndpointPolicy(context.Background(), testEndpointPolicy())
	if err == nil || !strings.Contains(err.Error(), "selected table 254") {
		t.Fatalf("expected fail-closed route lookup error, got %v", err)
	}
	if len(kernel.routesRows) != 0 {
		t.Fatalf("new routes remained after rollback: %#v", kernel.routesRows)
	}
	if len(kernel.ruleRows) != 1 || !reflect.DeepEqual(kernel.ruleRows[0], external) {
		t.Fatalf("external rule changed during rollback: %#v", kernel.ruleRows)
	}
}

func TestReconcileEndpointPolicyLookupPassesWhenEarlierMarkDoesNotMatch(t *testing.T) {
	mask := uint32(0xff)
	external := netlink.Rule{Family: netlink.FAMILY_V4, Priority: 20, Table: 254, Mark: 1, Mask: &mask}
	kernel := &fakeEndpointPolicyKernel{ruleRows: []netlink.Rule{external}}
	kernel.lookup = func(destination net.IP, options *netlink.RouteGetOptions) ([]netlink.Route, error) {
		if options.UID == nil || *options.UID != 1000 || options.Mark != 0 {
			t.Fatalf("route lookup selectors = %#v, want uid 1000 and unmarked socket", options)
		}
		endpointRuleVisible := false
		for _, rule := range kernel.ruleRows {
			if rule.Table == endpointTable && rule.Priority == 52 {
				endpointRuleVisible = true
			}
		}
		if !endpointRuleVisible {
			t.Fatal("endpoint rule was not installed before route lookup")
		}
		for _, route := range kernel.routesRows {
			if route.Table == endpointTable && route.Dst != nil && route.Dst.IP.Equal(destination) {
				return []netlink.Route{{Family: route.Family, Table: route.Table, LinkIndex: route.LinkIndex, Gw: route.Gw}}, nil
			}
		}
		return nil, nil
	}
	if err := (Executor{endpointKernel: kernel}).ReconcileEndpointPolicy(context.Background(), testEndpointPolicy()); err != nil {
		t.Fatalf("reconcile with nonmatching external mark rule: %v", err)
	}
	if len(kernel.routesRows) != 3 || len(kernel.ruleRows) != 2 {
		t.Fatalf("unexpected rows after successful reconcile: routes=%d rules=%d", len(kernel.routesRows), len(kernel.ruleRows))
	}
	if !reflect.DeepEqual(kernel.ruleRows[0], external) {
		t.Fatalf("external rule changed: %#v", kernel.ruleRows[0])
	}
}

func TestReconcileEndpointPolicyLookupFailureRestoresReplacedOwnedRoute(t *testing.T) {
	policy := testEndpointPolicy()
	oldGateway := net.ParseIP("192.0.2.1")
	oldRoute, err := endpointRouteTarget(endpoint.Route{Prefix: policy.Routes[0].Prefix, Gateway: netip.MustParseAddr("192.0.2.1"), IfIndex: 2, Metric: 1, Lookup: policy.Routes[0].Lookup})
	if err != nil {
		t.Fatal(err)
	}
	oldRoute.Gw = oldGateway
	oldRoute.Priority = 9
	kernel := &fakeEndpointPolicyKernel{routesRows: []netlink.Route{oldRoute}}
	kernel.lookup = func(net.IP, *netlink.RouteGetOptions) ([]netlink.Route, error) {
		return []netlink.Route{{Family: netlink.FAMILY_V4, Table: 254, LinkIndex: 2}}, nil
	}
	err = (Executor{endpointKernel: kernel}).ReconcileEndpointPolicy(context.Background(), policy)
	if err == nil {
		t.Fatal("expected lookup failure")
	}
	if len(kernel.routesRows) != 1 || !reflect.DeepEqual(kernel.routesRows[0], oldRoute) {
		t.Fatalf("original route was not restored exactly: %#v", kernel.routesRows)
	}
	if len(kernel.ruleRows) != 0 {
		t.Fatalf("new endpoint rules remained after rollback: %#v", kernel.ruleRows)
	}
}

func TestReconcileEndpointPolicyRejectsUnverifiableEarlierSourcePortRule(t *testing.T) {
	external := netlink.Rule{Family: netlink.FAMILY_V4, Priority: 20, Table: 254, Sport: &netlink.RulePortRange{}}
	kernel := &fakeEndpointPolicyKernel{ruleRows: []netlink.Rule{external}}
	err := (Executor{endpointKernel: kernel}).ReconcileEndpointPolicy(context.Background(), testEndpointPolicy())
	if err == nil || !strings.Contains(err.Error(), "unknown source port") {
		t.Fatalf("expected unknown-source-port rejection, got %v", err)
	}
	if len(kernel.routesRows) != 0 || len(kernel.ruleRows) != 1 || !reflect.DeepEqual(kernel.ruleRows[0], external) {
		t.Fatalf("kernel changed before unsupported selector rejection: routes=%#v rules=%#v", kernel.routesRows, kernel.ruleRows)
	}
}

func TestValidateLookupRuleSelectorsAcceptsAbsentFlowSentinel(t *testing.T) {
	rule := netlink.NewRule()
	rule.Family = netlink.FAMILY_V4
	rule.Priority = 20
	rule.Table = 254
	if rule.Flow != -1 {
		t.Fatalf("netlink default Flow = %d, want absent sentinel -1", rule.Flow)
	}
	if err := validateLookupRuleSelectors([]netlink.Rule{*rule}, testEndpointPolicy()); err != nil {
		t.Fatalf("absent flow selector rejected: %v", err)
	}

	rule.Flow = 42
	if err := validateLookupRuleSelectors([]netlink.Rule{*rule}, testEndpointPolicy()); err == nil || !strings.Contains(err.Error(), "unsupported traffic selector") {
		t.Fatalf("configured flow selector was not rejected: %v", err)
	}
}

func TestRouteTargetMatchesIPv6UnreachableSentinelOnLoopback(t *testing.T) {
	targets := endpointSentinelTargets()
	if len(targets) != 2 {
		t.Fatalf("sentinel target count = %d, want IPv4 and IPv6", len(targets))
	}
	target := targets[1]
	if target.Family != netlink.FAMILY_V6 || target.Type != rtnUnreachable || target.LinkIndex != 0 {
		t.Fatalf("IPv6 sentinel target = %#v", target)
	}

	actual := cloneRoute(target)
	actual.LinkIndex = 1 // Linux read-back represents the unreachable route as `dev lo`.
	if !routeTargetMatches(actual, target) {
		t.Fatal("kernel loopback representation was rejected as a conflicting sentinel")
	}
	actual.LinkIndex = 2
	if routeTargetMatches(actual, target) {
		t.Fatal("unreachable route on a non-loopback link was accepted")
	}
}

func TestEndpointRouteTargetUsesFamilySpecificDirectRouteScope(t *testing.T) {
	tests := []struct {
		name       string
		prefix     string
		wantScope  netlink.Scope
		wrongScope netlink.Scope
	}{
		{name: "IPv4", prefix: "203.0.113.10/32", wantScope: netlink.SCOPE_LINK, wrongScope: netlink.SCOPE_UNIVERSE},
		{name: "IPv6", prefix: "2001:db8:100::10/128", wantScope: netlink.SCOPE_UNIVERSE, wrongScope: netlink.SCOPE_LINK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, err := endpointRouteTarget(endpoint.Route{
				Prefix:  netip.MustParsePrefix(tt.prefix),
				IfIndex: 2,
				Metric:  1,
			})
			if err != nil {
				t.Fatalf("build direct route target: %v", err)
			}
			if target.Scope != tt.wantScope {
				t.Fatalf("direct route scope = %d, want %d", target.Scope, tt.wantScope)
			}
			if !routeTargetMatches(target, target) {
				t.Fatal("target did not match its exact read-back")
			}

			wrong := cloneRoute(target)
			wrong.Scope = tt.wrongScope
			if routeTargetMatches(wrong, target) {
				t.Fatalf("route with scope %d was accepted for target scope %d", wrong.Scope, target.Scope)
			}
		})
	}
}

func TestReconcileEndpointPolicyRejectsPriorityAfterMainRule(t *testing.T) {
	policy := testEndpointPolicy()
	policy.Priority = 32766
	kernel := &fakeEndpointPolicyKernel{}
	err := (Executor{endpointKernel: kernel}).ReconcileEndpointPolicy(context.Background(), policy)
	if err == nil || err.Error() != "endpoint rule priority must precede main rule 32766" {
		t.Fatalf("unexpected priority error: %v", err)
	}
	if len(kernel.routesRows) != 0 || len(kernel.ruleRows) != 0 {
		t.Fatalf("priority rejection mutated kernel: routes=%#v rules=%#v", kernel.routesRows, kernel.ruleRows)
	}
}

func testEndpointPolicy() endpoint.Policy {
	lookup := &endpoint.SocketLookup{UID: 1000, Network: "udp", Port: 51820}
	return endpoint.Policy{
		Role:     "test",
		Zone:     "test",
		Priority: 52,
		Routes: []endpoint.Route{{
			Prefix:  netip.MustParsePrefix("203.0.113.10/32"),
			Gateway: netip.MustParseAddr("192.0.2.1"),
			IfIndex: 2,
			Metric:  1,
			Lookup:  lookup,
		}},
	}
}
