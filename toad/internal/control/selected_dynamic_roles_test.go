package control

import (
	"strings"
	"testing"
)

// 09G-W3.3: dynamic zone registration. RegisterRole indexes exactly one
// owner per zone (an empty zone is not indexed), UnregisterRole refuses
// in-flight/restore/quarantine state and removes the mapping together with
// the per-role selected state.
func TestSelectedRouteManagerDynamicRoleRegistration(t *testing.T) {
	m := NewSelectedRouteManager(nil, nil, nil, map[string][]string{"alpha-zone": {"alpha"}}, nil)

	if err := m.RegisterRole("", "zone"); err == nil || !strings.Contains(err.Error(), "role id") {
		t.Fatalf("RegisterRole(empty role) error = %v", err)
	}
	// An empty zone is legal and not indexed.
	if err := m.RegisterRole("beta", ""); err != nil {
		t.Fatalf("RegisterRole(beta, empty zone): %v", err)
	}
	if m.zoneRoles[""] != nil {
		t.Fatal("an empty zone must not be indexed")
	}
	// A zone owned by another role is rejected.
	if err := m.RegisterRole("beta", "alpha-zone"); err == nil ||
		!strings.Contains(err.Error(), "already belongs") {
		t.Fatalf("RegisterRole(beta, owned zone) error = %v", err)
	}
	// Exactly one owner: a duplicate registration is idempotent, not a second owner.
	if err := m.RegisterRole("beta", "beta-zone"); err != nil {
		t.Fatalf("RegisterRole(beta, beta-zone): %v", err)
	}
	if err := m.RegisterRole("beta", "beta-zone"); err != nil {
		t.Fatalf("re-RegisterRole(beta, beta-zone): %v", err)
	}
	if owners := m.zoneRoles["beta-zone"]; len(owners) != 1 || owners[0] != "beta" {
		t.Fatalf("beta-zone owners = %v, want exactly [beta]", owners)
	}

	// Unregistering a role with neither per-role state nor a mapping is a
	// successful no-op: the W3.7 caller only needs the mapping gone.
	if err := m.UnregisterRole("missing", "unrelated-zone"); err != nil {
		t.Fatalf("UnregisterRole(missing) = %v, want a no-op", err)
	}
	// The happy path removes the mapping and the per-role state together.
	if err := m.UnregisterRole("beta", "beta-zone"); err != nil {
		t.Fatalf("UnregisterRole(beta): %v", err)
	}
	if _, exists := m.zoneRoles["beta-zone"]; exists {
		t.Fatal("beta-zone survived the unregister")
	}
	if _, exists := m.roles["beta"]; exists {
		t.Fatal("beta selected state survived the unregister")
	}
	// The zone is free again.
	if err := m.RegisterRole("gamma", "beta-zone"); err != nil {
		t.Fatalf("RegisterRole(gamma, freed zone): %v", err)
	}
}
