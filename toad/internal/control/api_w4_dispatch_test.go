package control

import (
	"context"
	"testing"
)

func TestW4APIDispatch(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "one", "two")

	// SetProfileDefault via the wire method (the missing W4.3 dispatch).
	if res := manager.Handle(context.Background(), Request{Version: 3, Method: "SetProfileDefault", Profile: "work", Mode: "two"}); !res.OK {
		t.Fatalf("SetProfileDefault: %s", res.Error)
	}
	if got := manager.ProfileDefault("work"); got != "two" {
		t.Fatalf("work default = %q", got)
	}
	// RenameProfile
	if res := manager.Handle(context.Background(), Request{Version: 3, Method: "RenameProfile", Profile: "work", NewProfile: "office"}); !res.OK {
		t.Fatalf("RenameProfile: %s", res.Error)
	}
	// RemoveProfile (inactive, no fallback)
	if res := manager.Handle(context.Background(), Request{Version: 3, Method: "RemoveProfile", Profile: "office"}); !res.OK {
		t.Fatalf("RemoveProfile: %s", res.Error)
	}
	// Capabilities advertise the W4 surface.
	hs := manager.Handle(context.Background(), Request{Version: 3, Method: "Handshake"})
	for _, want := range []string{"profile-defaults-v1", "profile-crud-v1", "SetProfileDefault", "RenameProfile", "RemoveProfile", "DisconnectDefaultRole"} {
		found := false
		for _, cap := range hs.Capabilities {
			if cap == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("handshake is missing %q: %v", want, hs.Capabilities)
		}
	}
}
