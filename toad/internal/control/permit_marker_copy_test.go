package control

import (
	"encoding/json"
	"testing"
)

// A permit carries its own copy of the committed marker and is later
// compared to a freshly read one with sameManagedMarker. The last managed
// role's retirement leaves "managed_zones": [] in the marker, and that copy
// must still compare equal to it, or the startup retirement proof refuses
// forever and the core cannot start (R8A row 18, 2026-12-11).
func TestPermitMarkerCopyComparesEqualWithNoManagedZones(t *testing.T) {
	for name, zones := range map[string][]string{
		"nil":     nil,
		"empty":   {},
		"present": {"role-a"},
	} {
		t.Run(name, func(t *testing.T) {
			marker := managedModeMarker{
				ActivationID: "activation", ModeGeneration: 1, ManagedZones: zones,
			}
			copied := permitMarker(marker)
			if !sameManagedMarker(marker, copied) {
				t.Fatalf("the permit copy of a marker with zones %#v does not compare equal to it", zones)
			}
			// The copy must stay a copy: appending to it cannot reach the original.
			copied.ManagedZones = append(copied.ManagedZones, "other")
			if len(marker.ManagedZones) != len(zones) {
				t.Fatalf("appending to the permit copy changed the committed marker: %#v", marker.ManagedZones)
			}
		})
	}
}

// JSON round trip of the real marker file: "managed_zones": [] reads back as
// an empty, non-nil list, which is the shape the startup proof meets.
func TestPermitMarkerCopySurvivesTheMarkerFileRoundTrip(t *testing.T) {
	data := []byte(`{"schema":2,"socket":"/run/kikimora/core.sock","managed_zones":[],` +
		`"activation_id":"activation","mode_generation":1}`)
	var fromFile managedModeMarker
	if err := json.Unmarshal(data, &fromFile); err != nil {
		t.Fatalf("unmarshal marker: %v", err)
	}
	if fromFile.ManagedZones == nil {
		t.Fatalf("the marker file read back a nil zone list; the test no longer covers the empty-list shape")
	}
	if !sameManagedMarker(fromFile, permitMarker(fromFile)) {
		t.Fatal("the permit copy of a marker read from file with no zones does not compare equal to it")
	}
}
