package core

import (
	"context"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

func TestCommitManagedRecoveryReadyClearsProgressAtomically(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{
		Epoch: 4,
		IPv4:  &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"},
	}, netstate.ChangeInitial)
	if !c.ObserveToad("one", toadctl.Snapshot{Generation: 7, Revision: 1, State: "online", RouteReady: true}) {
		t.Fatal("replacement Toad snapshot was rejected")
	}
	if !c.SetRecovery("one", RecoveryState{
		Operation: 1,
		Epoch:     4,
		Step:      RecoveryStartTransport,
		LastError: "previous attempt",
	}, RoleRecovering, "replacement pending") {
		t.Fatal("recovery state was not recorded")
	}
	if !c.UpdateRoleResources("one", endpoint.State{}, leshy.PublicationState{
		Published:  true,
		Generation: 6,
	}, parking.State{}, toadctl.ValidationResult{}) {
		t.Fatal("published role resources were not recorded")
	}
	token, ok := c.BeginValidation("one")
	if !ok {
		t.Fatal("replacement validation did not begin")
	}
	if !c.CompleteValidationDeferredReady(token, toadctl.ValidationResult{Healthy: true, State: "ready"}) {
		t.Fatal("healthy replacement validation did not retain the recovery reservation")
	}

	if !c.CommitManagedRecoveryReady("one", 1, 7, 4, 6, 7) {
		t.Fatal("managed recovery finalization was rejected")
	}
	role, ok := c.Role("one")
	if !ok || role.State != RoleReady || role.Publication.Generation != 7 || role.Recovery.Step != "" || role.Recovery.LastError != "" {
		t.Fatalf("Ready finalization must commit generation and clear recovery progress atomically: %#v", role)
	}
}
