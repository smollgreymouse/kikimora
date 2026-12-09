package config

import (
	"strings"
	"testing"
)

func TestRoleIPv6SettingsRoundTripAndDefault(t *testing.T) {
	dir := t.TempDir()
	// A fresh directory reads as the product default (no entries).
	settings := ReadRoleIPv6Settings(dir)
	if _, ok := settings["primary"]; ok {
		t.Fatal("a fresh directory must have no entries")
	}
	if _, err := WriteRoleIPv6Setting(dir, "primary", false); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteRoleIPv6Setting(dir, "secondary", true); err != nil {
		t.Fatal(err)
	}
	settings = ReadRoleIPv6Settings(dir)
	if settings["primary"] || !settings["secondary"] {
		t.Fatalf("settings round-trip mismatch: %#v", settings)
	}
}

func TestBuildLeshyZonesForRolesUsesStableZoneAndRolePublication(t *testing.T) {
	dir := t.TempDir()
	vpnDir := t.TempDir()
	if err := WriteRoutingList(dir, "fra-amn", "example.org\n"); err != nil {
		t.Fatal(err)
	}

	zones, err := BuildLeshyZonesForRoles(dir, vpnDir, "fra-amn", map[string]string{
		"fra-amn": "frankfurt-zone",
		"other":   "other-zone",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(zones) != 2 {
		t.Fatalf("got %d zones, want role and bypass zones: %#v", len(zones), zones)
	}
	if zones[0].Name != "frankfurt-zone" {
		t.Fatalf("generated zone = %q, want configured zone", zones[0].Name)
	}
	if zones[0].RouteTarget != RoleZoneTarget(vpnDir, "fra-amn") {
		t.Fatalf("role publication target = %q", zones[0].RouteTarget)
	}
	if zones[1].Name != BypassList || zones[1].RouteTarget != RoleZoneTarget(vpnDir, "fra-amn") {
		t.Fatalf("default zone did not resolve to the loaded owner: %#v", zones[1])
	}
}

func TestBuildLeshyZonesForRolesRejectsOrphanEmptyAndDuplicateZones(t *testing.T) {
	dir := t.TempDir()
	vpnDir := t.TempDir()
	if err := WriteRoutingList(dir, "ghost", "example.org\n"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		roleZones map[string]string
		wantError string
	}{
		{name: "orphan", roleZones: map[string]string{"known": "stable"}, wantError: "no loaded role"},
		{name: "empty zone", roleZones: map[string]string{"ghost": ""}, wantError: "no configured Leshy zone"},
		{name: "duplicate zones", roleZones: map[string]string{"ghost": "stable", "other": "stable"}, wantError: "claimed by roles"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildLeshyZonesForRoles(dir, vpnDir, BypassDirect, tc.roleZones)
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantError)
			}
		})
	}
}
