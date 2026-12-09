//go:build linux

package netlink

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"sort"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const endpointMainRulePriority = 32766
const endpointRouteTypeUnicast = 1

type endpointPolicyKernel interface {
	routes(int) ([]netlink.Route, error)
	rules(int) ([]netlink.Rule, error)
	addRoute(*netlink.Route) error
	replaceRoute(*netlink.Route) error
	deleteRoute(*netlink.Route) error
	addRule(*netlink.Rule) error
	deleteRule(*netlink.Rule) error
	routeGet(net.IP, *netlink.RouteGetOptions) ([]netlink.Route, error)
}

type systemEndpointPolicyKernel struct{}

func (systemEndpointPolicyKernel) routes(family int) ([]netlink.Route, error) {
	return netlink.RouteListFiltered(family, &netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
}
func (systemEndpointPolicyKernel) rules(family int) ([]netlink.Rule, error) {
	return netlink.RuleList(family)
}
func (systemEndpointPolicyKernel) addRoute(route *netlink.Route) error {
	return netlink.RouteAdd(route)
}
func (systemEndpointPolicyKernel) replaceRoute(route *netlink.Route) error {
	return netlink.RouteReplace(route)
}
func (systemEndpointPolicyKernel) deleteRoute(route *netlink.Route) error {
	return netlink.RouteDel(route)
}
func (systemEndpointPolicyKernel) addRule(rule *netlink.Rule) error {
	return netlink.RuleAdd(rule)
}
func (systemEndpointPolicyKernel) deleteRule(rule *netlink.Rule) error {
	return netlink.RuleDel(rule)
}
func (systemEndpointPolicyKernel) routeGet(destination net.IP, options *netlink.RouteGetOptions) ([]netlink.Route, error) {
	return netlink.RouteGetWithOptions(destination, options)
}

type endpointPolicyChange struct {
	kind        string
	addedRoute  *netlink.Route
	beforeRoute *netlink.Route
	afterRoute  *netlink.Route
	addedRule   *netlink.Rule
}

func (e Executor) reconcileEndpointPolicy(policy endpoint.Policy) error {
	if !policy.Valid() {
		return fmt.Errorf("invalid endpoint policy")
	}
	if policy.Priority >= endpointMainRulePriority {
		return fmt.Errorf("endpoint rule priority must precede main rule 32766")
	}
	kernel := e.endpointKernel
	if kernel == nil {
		kernel = systemEndpointPolicyKernel{}
	}

	kernelMu.Lock()
	defer kernelMu.Unlock()

	routes, rules, err := endpointPolicySnapshot(kernel)
	if err != nil {
		return err
	}
	if err := validateLookupRuleSelectors(rules, policy); err != nil {
		return err
	}

	type routeTarget struct {
		route  netlink.Route
		lookup endpoint.SocketLookup
	}
	desiredRoutes := make([]routeTarget, 0, len(policy.Routes))
	routeInstallTargets := make([]routeTarget, 0, len(policy.Routes))
	desiredRules := make([]netlink.Rule, 0, len(policy.Routes))
	seenRoutes := make(map[string]bool)
	seenRules := make(map[string]bool)
	for _, route := range policy.Routes {
		target, err := endpointRouteTarget(route)
		if err != nil {
			return err
		}
		if route.Lookup == nil {
			return fmt.Errorf("endpoint %s has no transport socket lookup parameters", route.Prefix)
		}
		if _, err := lookupProtocol(route.Lookup.Network); err != nil {
			return err
		}
		if route.Lookup.Port == 0 {
			return fmt.Errorf("endpoint %s has no transport destination port", route.Prefix)
		}
		lookupTarget := routeTarget{route: target, lookup: *route.Lookup}
		desiredRoutes = append(desiredRoutes, lookupTarget)
		routeKey := fmt.Sprintf("%d:%s", target.Family, target.Dst.String())
		if seenRoutes[routeKey] {
			continue
		}
		seenRoutes[routeKey] = true
		routeInstallTargets = append(routeInstallTargets, lookupTarget)
		op := routing.Operation{Kind: "rule", Family: target.Family, Prefix: route.Prefix.String(), Table: endpointTable, Priority: policy.Priority}
		rule, err := ruleForOperation(op)
		if err != nil {
			return fmt.Errorf("build endpoint rule for %s: %w", route.Prefix, err)
		}
		ruleKey := fmt.Sprintf("%d:%d:%s", rule.Family, rule.Priority, rule.Dst.String())
		if !seenRules[ruleKey] {
			seenRules[ruleKey] = true
			desiredRules = append(desiredRules, *rule)
		}
	}
	sort.Slice(desiredRoutes, func(i, j int) bool { return desiredRoutes[i].route.Dst.String() < desiredRoutes[j].route.Dst.String() })
	sort.Slice(desiredRules, func(i, j int) bool { return desiredRules[i].Dst.String() < desiredRules[j].Dst.String() })
	if err := validateEndpointRuleOwnership(rules, desiredRules, policy.Priority); err != nil {
		return err
	}

	changes := make([]endpointPolicyChange, 0, len(desiredRoutes)*2+2)
	rollback := func(primary error) error {
		if rollbackErr := rollbackEndpointChanges(kernel, changes); rollbackErr != nil {
			return errors.Join(primary, fmt.Errorf("rollback endpoint policy: %w", rollbackErr))
		}
		return primary
	}

	for _, sentinel := range endpointSentinelTargets() {
		rows := routesForPrefix(routes, sentinel.Family, endpointTable, sentinel.Dst)
		if len(rows) == 1 && routeTargetMatches(rows[0], sentinel) {
			continue
		}
		if len(rows) != 0 {
			return rollback(fmt.Errorf("endpoint sentinel %s has a conflicting pre-existing route", sentinel.Dst))
		}
		change, err := addEndpointRoute(kernel, sentinel, nil)
		if err != nil {
			return rollback(err)
		}
		changes = append(changes, change)
	}

	for _, target := range routeInstallTargets {
		rows := routesForPrefix(routes, target.route.Family, endpointTable, target.route.Dst)
		if len(rows) == 1 && routeTargetMatches(rows[0], target.route) {
			continue
		}
		if len(rows) > 1 {
			return rollback(fmt.Errorf("endpoint %s has ambiguous pre-existing routes", target.route.Dst))
		}
		var previous *netlink.Route
		if len(rows) == 1 {
			row := rows[0]
			if row.Protocol != netlink.RouteProtocol(endpointRouteProtocol) || row.Type != endpointRouteTypeUnicast {
				return rollback(fmt.Errorf("endpoint %s has a conflicting pre-existing route", target.route.Dst))
			}
			copy := cloneRoute(row)
			previous = &copy
		}
		change, err := addEndpointRoute(kernel, target.route, previous)
		if err != nil {
			return rollback(err)
		}
		changes = append(changes, change)
	}

	for _, rule := range desiredRules {
		matches := exactEndpointRules(rules, rule)
		if len(matches) == 1 {
			continue
		}
		if len(matches) > 1 {
			return rollback(fmt.Errorf("endpoint rule %s at priority %d is ambiguous", rule.Dst, policy.Priority))
		}
		if err := kernel.addRule(&rule); err != nil {
			return rollback(fmt.Errorf("add endpoint rule %s at priority %d: %w", rule.Dst, policy.Priority, err))
		}
		actual, err := findUniqueEndpointRule(kernel, rule)
		if err != nil {
			return rollback(fmt.Errorf("prove ownership of added endpoint rule %s: %w", rule.Dst, err))
		}
		changes = append(changes, endpointPolicyChange{kind: "rule", addedRule: &actual})
	}

	for _, target := range desiredRoutes {
		if err := verifyEndpointRouteLookup(kernel, target.route, target.lookup); err != nil {
			return rollback(err)
		}
	}
	return nil
}

func endpointPolicySnapshot(kernel endpointPolicyKernel) ([]netlink.Route, []netlink.Rule, error) {
	var routes []netlink.Route
	var rules []netlink.Rule
	for _, family := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		familyRoutes, err := kernel.routes(family)
		if err != nil {
			return nil, nil, fmt.Errorf("snapshot endpoint routes for family %d: %w", family, err)
		}
		familyRules, err := kernel.rules(family)
		if err != nil {
			return nil, nil, fmt.Errorf("snapshot endpoint rules for family %d: %w", family, err)
		}
		routes = append(routes, familyRoutes...)
		rules = append(rules, familyRules...)
	}
	return routes, rules, nil
}

func endpointRouteTarget(route endpoint.Route) (netlink.Route, error) {
	if !route.Prefix.IsValid() || !routing.IsHostPrefix(route.Prefix) || route.IfIndex <= 0 {
		return netlink.Route{}, fmt.Errorf("invalid endpoint route")
	}
	metric := route.Metric
	if metric == 0 {
		metric = 1
	}
	op := routing.Operation{
		Kind: "route", Family: familyOf(route.Prefix), Prefix: route.Prefix.String(),
		Table: endpointTable, IfIndex: route.IfIndex, Metric: metric, Protocol: endpointRouteProtocol,
	}
	if route.Gateway.IsValid() {
		if route.Gateway.Is6() != route.Prefix.Addr().Is6() {
			return netlink.Route{}, fmt.Errorf("endpoint route gateway family differs from destination")
		}
		op.Gateway = route.Gateway.String()
	}
	target, err := routeForOperation(op)
	if err != nil {
		return netlink.Route{}, err
	}
	target.Family = op.Family
	target.Type = endpointRouteTypeUnicast
	if route.Gateway.IsValid() {
		target.Scope = netlink.SCOPE_UNIVERSE
	} else if route.Prefix.Addr().Is6() {
		// Linux canonicalizes direct IPv6 routes as global scope, even when
		// the route is constrained to one output interface.
		target.Scope = netlink.SCOPE_UNIVERSE
	} else {
		target.Scope = netlink.SCOPE_LINK
	}
	return target, nil
}

func endpointSentinelTargets() []netlink.Route {
	targets := make([]netlink.Route, 0, 2)
	for _, op := range []routing.Operation{
		{Kind: "unreachable", Family: netlink.FAMILY_V4, Prefix: "0.0.0.0/0", Table: endpointTable, Metric: 32767, Protocol: endpointRouteProtocol},
		{Kind: "unreachable", Family: netlink.FAMILY_V6, Prefix: "::/0", Table: endpointTable, Metric: 32767, Protocol: endpointRouteProtocol},
	} {
		target, err := routeForOperation(op)
		if err != nil {
			continue // constants above are valid by construction
		}
		target.Family = op.Family
		targets = append(targets, target)
	}
	return targets
}

func routesForPrefix(routes []netlink.Route, family, table int, prefix *net.IPNet) []netlink.Route {
	var matches []netlink.Route
	for _, route := range routes {
		if route.Family == family && route.Table == table && sameIPNet(route.Dst, prefix) {
			matches = append(matches, route)
		}
	}
	return matches
}

func routeTargetMatches(actual, target netlink.Route) bool {
	linkMatches := actual.LinkIndex == target.LinkIndex
	// The kernel reports IPv6 unreachable defaults with `dev lo`, even though
	// the route request correctly omits a device. Treat only that canonical
	// loopback representation as equivalent; a different link remains a
	// conflicting pre-existing route.
	if !linkMatches && target.Type == rtnUnreachable && target.LinkIndex == 0 && actual.LinkIndex == 1 {
		linkMatches = true
	}
	return actual.Family == target.Family && actual.Table == target.Table &&
		linkMatches && actual.Scope == target.Scope &&
		actual.Priority == target.Priority && actual.Protocol == target.Protocol &&
		actual.Type == target.Type && actual.Tos == target.Tos && actual.Flags == target.Flags &&
		sameIPNet(actual.Dst, target.Dst) && sameIP(actual.Gw, target.Gw) && sameIP(actual.Src, target.Src)
}

func sameIPNet(a, b *net.IPNet) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.String() == b.String()
}

func sameIP(a, b net.IP) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == 0 && len(b) == 0
	}
	return a.Equal(b)
}

func cloneRoute(route netlink.Route) netlink.Route {
	copy := route
	if route.Dst != nil {
		copy.Dst = &net.IPNet{IP: append(net.IP(nil), route.Dst.IP...), Mask: append(net.IPMask(nil), route.Dst.Mask...)}
	}
	copy.Src = append(net.IP(nil), route.Src...)
	copy.Gw = append(net.IP(nil), route.Gw...)
	return copy
}

func addEndpointRoute(kernel endpointPolicyKernel, target netlink.Route, previous *netlink.Route) (endpointPolicyChange, error) {
	if previous == nil {
		if err := kernel.addRoute(&target); err != nil {
			return endpointPolicyChange{}, fmt.Errorf("add endpoint route %s: %w", target.Dst, err)
		}
	} else {
		if err := kernel.replaceRoute(&target); err != nil {
			return endpointPolicyChange{}, fmt.Errorf("update endpoint route %s: %w", target.Dst, err)
		}
	}
	actual, err := findUniqueEndpointRoute(kernel, target)
	if err != nil {
		return endpointPolicyChange{}, fmt.Errorf("prove ownership of endpoint route %s: %w", target.Dst, err)
	}
	change := endpointPolicyChange{kind: "route", afterRoute: &actual}
	if previous == nil {
		change.addedRoute = &actual
	} else {
		before := cloneRoute(*previous)
		change.beforeRoute = &before
	}
	return change, nil
}

func findUniqueEndpointRoute(kernel endpointPolicyKernel, target netlink.Route) (netlink.Route, error) {
	routes, err := kernel.routes(target.Family)
	if err != nil {
		return netlink.Route{}, err
	}
	var matches []netlink.Route
	for _, route := range routes {
		if routeTargetMatches(route, target) {
			matches = append(matches, route)
		}
	}
	if len(matches) != 1 {
		return netlink.Route{}, fmt.Errorf("expected one exact route row, found %d", len(matches))
	}
	return cloneRoute(matches[0]), nil
}

func validateEndpointRuleOwnership(rules []netlink.Rule, desired []netlink.Rule, priority int) error {
	for _, rule := range rules {
		if rule.Priority != priority {
			continue
		}
		if selectorlessEndpointRule(rule, priority) {
			continue
		}
		return fmt.Errorf("endpoint rule priority %d is already used by a different native rule", priority)
	}
	for _, want := range desired {
		matches := exactEndpointRules(rules, want)
		if len(matches) > 1 {
			return fmt.Errorf("endpoint rule %s at priority %d has duplicate native rows", want.Dst, priority)
		}
	}
	return nil
}

func selectorlessEndpointRule(rule netlink.Rule, priority int) bool {
	if rule.Priority != priority || rule.Table != endpointTable || rule.Dst == nil || rule.Src != nil ||
		rule.Mark != 0 || rule.Mask != nil || rule.Tos != 0 || rule.TunID != 0 || rule.Goto != -1 ||
		rule.Flow != -1 || rule.IifName != "" || rule.OifName != "" || rule.SuppressIfgroup != -1 ||
		rule.SuppressPrefixlen != -1 || rule.Invert || rule.Dport != nil || rule.Sport != nil ||
		rule.IPProto != 0 || rule.UIDRange != nil {
		return false
	}
	if rule.Protocol != 0 {
		return false
	}
	return routing.IsHostPrefix(endpointPrefixFromIPNet(rule.Dst))
}

func exactEndpointRules(rules []netlink.Rule, target netlink.Rule) []netlink.Rule {
	var matches []netlink.Rule
	for _, rule := range rules {
		if rule.Priority == target.Priority && rule.Family == target.Family && rule.Table == target.Table &&
			sameIPNet(rule.Dst, target.Dst) && selectorlessEndpointRule(rule, target.Priority) &&
			rule.Type == target.Type {
			matches = append(matches, rule)
		}
	}
	return matches
}

func endpointPrefixFromIPNet(network *net.IPNet) netip.Prefix {
	if network == nil {
		return netip.Prefix{}
	}
	prefix, err := netip.ParsePrefix(network.String())
	if err != nil {
		return netip.Prefix{}
	}
	return prefix
}

func validateLookupRuleSelectors(rules []netlink.Rule, policy endpoint.Policy) error {
	for _, route := range policy.Routes {
		if route.Lookup == nil {
			continue
		}
		if _, err := lookupProtocol(route.Lookup.Network); err != nil {
			return err
		}
		for _, rule := range rules {
			if rule.Family != familyOf(route.Prefix) || rule.Priority >= policy.Priority {
				continue
			}
			switch {
			case rule.Src != nil:
				return fmt.Errorf("cannot prove endpoint route for %s: an earlier rule has an unknown source selector", route.Prefix)
			case rule.Sport != nil:
				return fmt.Errorf("cannot prove endpoint route for %s: an earlier rule depends on an unknown source port", route.Prefix)
			case rule.Dport != nil || rule.IPProto != 0:
				return fmt.Errorf("cannot prove endpoint route for %s: an earlier rule has an L4 selector unsupported by route lookup", route.Prefix)
			case rule.Tos != 0 || (rule.Flow != 0 && rule.Flow != -1) || rule.TunID != 0:
				return fmt.Errorf("cannot prove endpoint route for %s: an earlier rule has an unsupported traffic selector", route.Prefix)
			}
		}
	}
	return nil
}

func lookupProtocol(network string) (int, error) {
	switch network {
	case "udp":
		return unix.IPPROTO_UDP, nil
	case "tcp":
		return unix.IPPROTO_TCP, nil
	default:
		return 0, fmt.Errorf("unsupported endpoint transport network %q", network)
	}
}

func verifyEndpointRouteLookup(kernel endpointPolicyKernel, expected netlink.Route, lookup endpoint.SocketLookup) error {
	uid := lookup.UID
	// The transport bind is unmarked and does not pin a source address or
	// output interface. Keep those selectors unspecified to mirror its first
	// packet; Mark=0 records the known unmarked socket state.
	options := &netlink.RouteGetOptions{UID: &uid, Mark: lookup.Mark}
	results, err := kernel.routeGet(expected.Dst.IP, options)
	if err != nil {
		return fmt.Errorf("lookup endpoint route %s for %s/%d: %w", expected.Dst, lookup.Network, lookup.Port, err)
	}
	if len(results) != 1 {
		return fmt.Errorf("lookup endpoint route %s for %s/%d returned %d paths", expected.Dst, lookup.Network, lookup.Port, len(results))
	}
	actual := results[0]
	if actual.Table != endpointTable || actual.LinkIndex != expected.LinkIndex || !sameIP(actual.Gw, expected.Gw) {
		return fmt.Errorf("endpoint route lookup for %s selected table %d interface %d gateway %s; want table %d interface %d gateway %s",
			expected.Dst, actual.Table, actual.LinkIndex, ipString(actual.Gw), endpointTable, expected.LinkIndex, ipString(expected.Gw))
	}
	return nil
}

func findUniqueEndpointRule(kernel endpointPolicyKernel, target netlink.Rule) (netlink.Rule, error) {
	rules, err := kernel.rules(target.Family)
	if err != nil {
		return netlink.Rule{}, err
	}
	matches := exactEndpointRules(rules, target)
	if len(matches) != 1 {
		return netlink.Rule{}, fmt.Errorf("expected one exact rule row, found %d", len(matches))
	}
	return matches[0], nil
}

func rollbackEndpointChanges(kernel endpointPolicyKernel, changes []endpointPolicyChange) error {
	var failures []error
	for i := len(changes) - 1; i >= 0; i-- {
		change := changes[i]
		switch change.kind {
		case "rule":
			if change.addedRule == nil {
				continue
			}
			rules, err := kernel.rules(change.addedRule.Family)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			count := 0
			var current *netlink.Rule
			for idx := range rules {
				if reflect.DeepEqual(rules[idx], *change.addedRule) {
					count++
					copy := rules[idx]
					current = &copy
				}
			}
			if count != 1 || current == nil {
				failures = append(failures, fmt.Errorf("cannot prove ownership of added rule at priority %d during rollback", change.addedRule.Priority))
				continue
			}
			if err := kernel.deleteRule(current); err != nil {
				failures = append(failures, err)
			}
		case "route":
			if change.afterRoute == nil {
				continue
			}
			rows, err := kernel.routes(change.afterRoute.Family)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			count := 0
			var current *netlink.Route
			for idx := range rows {
				if reflect.DeepEqual(rows[idx], *change.afterRoute) {
					count++
					copy := cloneRoute(rows[idx])
					current = &copy
				}
			}
			if count != 1 || current == nil {
				failures = append(failures, fmt.Errorf("cannot prove ownership of added or updated route during rollback"))
				continue
			}
			if change.beforeRoute != nil {
				if err := kernel.replaceRoute(change.beforeRoute); err != nil {
					failures = append(failures, err)
				}
			} else if err := kernel.deleteRoute(current); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}
