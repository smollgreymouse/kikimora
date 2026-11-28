package core

import (
	"strings"
	"testing"
)

// 09G-W3.2: dynamic role registration. AddRole inserts a Stopped, desired=false
// role and bumps the revision; RemoveRole refuses unknown and desired=true
// roles; neither recreates the Controller.
func TestControllerDynamicRoleRegistration(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "alpha", Protocol: "amneziawg2", LeshyZone: "alpha"}})
	before := c.Snapshot().Revision

	if err := c.AddRole(RoleSpec{ID: "  ", Protocol: "openconnect"}); err == nil ||
		!strings.Contains(err.Error(), "empty") {
		t.Fatalf("AddRole(empty) error = %v, want empty-id rejection", err)
	}
	if err := c.AddRole(RoleSpec{ID: "alpha"}); err == nil ||
		!strings.Contains(err.Error(), "already loaded") {
		t.Fatalf("AddRole(duplicate) error = %v, want duplicate rejection", err)
	}
	if err := c.AddRole(RoleSpec{ID: "beta", Protocol: "vless-reality", LeshyZone: "beta"}); err != nil {
		t.Fatalf("AddRole(beta): %v", err)
	}
	after := c.Snapshot()
	if after.Revision <= before {
		t.Fatalf("revision did not move: %d -> %d", before, after.Revision)
	}
	beta, ok := after.Roles["beta"]
	if !ok {
		t.Fatal("beta missing from the snapshot")
	}
	if beta.Desired {
		t.Fatal("a dynamically added role must be desired=false")
	}
	if beta.State != RoleStopped {
		t.Fatalf("dynamic role state = %q, want Stopped", beta.State)
	}

	if err := c.RemoveRole("missing"); err == nil ||
		!strings.Contains(err.Error(), "unknown role") {
		t.Fatalf("RemoveRole(missing) error = %v, want unknown rejection", err)
	}
	if err := c.SetRoleDesired(t.Context(), "beta", true); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveRole("beta"); err == nil ||
		!strings.Contains(err.Error(), "desired=true") {
		t.Fatalf("RemoveRole(desired) error = %v, want desired rejection", err)
	}
	if err := c.SetRoleDesired(t.Context(), "beta", false); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveRole("beta"); err != nil {
		t.Fatalf("RemoveRole(beta): %v", err)
	}
	if _, exists := c.Snapshot().Roles["beta"]; exists {
		t.Fatal("beta survived RemoveRole")
	}
	// The original role is untouched by the whole exchange.
	if _, exists := c.Snapshot().Roles["alpha"]; !exists {
		t.Fatal("alpha was disturbed by the dynamic registration")
	}
}
