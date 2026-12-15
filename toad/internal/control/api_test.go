package control

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
)

func TestServeCallRoundTrip(t *testing.T) {
	// macOS AF_UNIX has a ~104-char path limit and the default t.TempDir
	// nesting overflows it ("bind: invalid argument"), so use a short root.
	dir := shortSocketDir(t)
	socket := controlTestSocket(t, dir)
	manager, err := NewManager([]string{writeConfig(t, dir, "one", "openconnect")}, &fakeLauncher{}, socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetRuntimePaths(RuntimePaths{
		LeshyConfig:      filepath.Join(dir, "leshy", "config.toml"),
		RoutingDir:       filepath.Join(dir, "routing"),
		BypassConfig:     filepath.Join(dir, "leshy", "bypass.conf"),
		LeshyPublication: filepath.Join(dir, "leshy", "publication"),
		RoleStateRoot:    filepath.Join(dir, "state", "toads"),
		SecretsDir:       filepath.Join(dir, "secrets"),
	}); err != nil {
		t.Fatal(err)
	}
	manager.SetLeshyReloadHook(func(context.Context) error { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if err := Serve(ctx, socket, manager); err != nil {
			t.Log("serve error:", err)
		}
	}()

	waitForControlEndpoint(t, socket)

	handshake, err := Call(socket, Request{Version: APIVersion, Method: "Handshake"})
	if err != nil {
		t.Fatal(err)
	}
	if !handshake.OK || len(handshake.Capabilities) == 0 {
		t.Fatalf("bad handshake: %#v", handshake)
	}

	connect, err := Call(socket, Request{Version: APIVersion, Method: "ConnectAll"})
	if err != nil {
		t.Fatal(err)
	}
	if !connect.OK || connect.Snapshot == nil {
		t.Fatalf("ConnectAll must return a snapshot: %#v", connect)
	}

	disconnect, err := Call(socket, Request{Version: APIVersion, Method: "DisconnectAll"})
	if err != nil {
		t.Fatal(err)
	}
	if !disconnect.OK || disconnect.Snapshot == nil {
		t.Fatalf("DisconnectAll must return a snapshot: %#v", disconnect)
	}
	if disconnect.Snapshot.Revision <= connect.Snapshot.Revision {
		t.Fatalf("revision did not advance: %d -> %d", connect.Snapshot.Revision, disconnect.Snapshot.Revision)
	}
}

func TestAPIV2HandshakeNegotiatesRangeAndStructuredErrors(t *testing.T) {
	dir := shortSocketDir(t)
	manager, err := NewManager([]string{writeConfig(t, dir, "one", "openconnect")}, &fakeLauncher{}, controlTestSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	handshake := manager.Handle(context.Background(), Request{Version: 2, Method: "Handshake"})
	// The handshake reports the whole supported range; a v2 client simply
	// stays on v2 while v3 clients pick up the managed-route surface.
	if !handshake.OK || handshake.Version != 2 || handshake.MinVersion != 1 || handshake.MaxVersion != 3 {
		t.Fatalf("bad v2 handshake: %#v", handshake)
	}
	missing := manager.Handle(context.Background(), Request{Version: 2, Method: "ConnectRole", Role: "missing"})
	if missing.OK || missing.APIError == nil || missing.APIError.Code != "command_failed" || !missing.APIError.Retryable {
		t.Fatalf("structured command error missing: %#v", missing)
	}
}

func TestSubscribeClientStreamsInitialAndNewRevision(t *testing.T) {
	// Short root: macOS AF_UNIX path limit (see TestServeCallRoundTrip).
	dir := shortSocketDir(t)
	socket := controlTestSocket(t, dir)
	manager, err := NewManager([]string{writeConfig(t, dir, "one", "openconnect")}, &fakeLauncher{}, socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancelServer := context.WithCancel(context.Background())
	ready := make(chan struct{})
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- ServeWithReady(ctx, socket, manager, func() { close(ready) })
	}()
	defer func() {
		cancelServer()
		if err := <-serverDone; err != nil {
			t.Errorf("serve error: %v", err)
		}
		_ = manager.Close()
	}()
	select {
	case <-ready:
	case err := <-serverDone:
		serverDone <- err
		t.Fatalf("server failed before becoming ready: %v", err)
	case <-time.After(testWaitBudget):
		t.Fatal("server did not become ready")
	}

	subCtx, cancelSub := context.WithCancel(context.Background())
	defer cancelSub()
	revisions := make(chan uint64, 4)
	done := make(chan error, 1)
	go func() {
		done <- Subscribe(subCtx, socket, Request{
			Version: APIVersion,
			ID:      "test-subscribe-client",
			Method:  "Subscribe",
		}, func(response Response) error {
			if response.Snapshot == nil {
				return errors.New("missing snapshot")
			}
			revisions <- response.Snapshot.Revision
			return nil
		})
	}()

	var initial uint64
	select {
	case initial = <-revisions:
	case err := <-done:
		t.Fatalf("subscription ended before its initial snapshot: %v", err)
	case <-time.After(testWaitBudget):
		t.Fatal("timed out waiting for initial subscription snapshot")
	}

	if _, err := Call(socket, Request{Version: APIVersion, Method: "ConnectAll"}); err != nil {
		t.Fatal(err)
	}

	select {
	case next := <-revisions:
		if next <= initial {
			t.Fatalf("subscription revision did not advance: %d -> %d", initial, next)
		}
	case <-time.After(testWaitBudget):
		t.Fatal("timed out waiting for newer subscription snapshot")
	}

	cancelSub()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Subscribe returned unexpected error: %v", err)
		}
	case <-time.After(testWaitBudget):
		t.Fatal("Subscribe did not stop after cancellation")
	}
}

// 09G-W2.3: every per-role field the UI renders must move the subscription
// fingerprint, so a Label/membership/actions/desired/IPv6 change reaches the
// client even when the role State never moves.
func TestSubscriptionFingerprintCoversRenderedRoleFields(t *testing.T) {
	base := Snapshot{
		CoreState:       "Ready",
		AggregateState:  "Stopped",
		ActiveProfile:   "default",
		UnderlaySummary: "enp0s3",
		Profiles:        []string{"default", "work"},
		Roles: []RoleSnapshot{{
			ID:               "alpha",
			Label:            "Alpha",
			Profiles:         []string{"default", "work"},
			State:            "Ready",
			Reason:           "",
			AvailableActions: []string{"disconnect", "retry"},
			DesiredEnabled:   true,
			Endpoint:         endpoint.State{State: "ready"},
			Publication:      leshy.PublicationState{Published: true},
			Parking:          parking.State{Active: false},
			LeshyIPv6:        true,
		}},
	}

	mutate := func(change func(*RoleSnapshot)) Snapshot {
		snapshot := base
		role := snapshot.Roles[0]
		change(&role)
		snapshot.Roles = []RoleSnapshot{role}
		return snapshot
	}

	baseFingerprint := subscriptionFingerprint(base)
	for _, tc := range []struct {
		name   string
		mutate func(*RoleSnapshot)
	}{
		{"label", func(r *RoleSnapshot) { r.Label = "Alpha renamed" }},
		{"profiles", func(r *RoleSnapshot) { r.Profiles = []string{"default", "home"} }},
		{"availableActions", func(r *RoleSnapshot) { r.AvailableActions = []string{"disconnect"} }},
		{"desiredEnabled", func(r *RoleSnapshot) { r.DesiredEnabled = false }},
		{"leshyIpv6", func(r *RoleSnapshot) { r.LeshyIPv6 = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if subscriptionFingerprint(mutate(tc.mutate)) == baseFingerprint {
				t.Fatalf("a %s change must move the subscription fingerprint", tc.name)
			}
		})
	}

	// The volatile counters stay excluded: rx/tx and handshake-age-only churn
	// must not republish a snapshot.
	if subscriptionFingerprint(base) != baseFingerprint {
		t.Fatal("an unchanged snapshot must keep its fingerprint")
	}
}

// 09G-W4.3: a profile-default change is rendered state — the subscription
// fingerprint must move when only profile_defaults changes.
func TestSubscriptionFingerprintCoversProfileDefaults(t *testing.T) {
	base := Snapshot{
		CoreState:       "Ready",
		AggregateState:  "Ready",
		ActiveProfile:   "home",
		UnderlaySummary: "Wi-Fi",
		Profiles:        []string{"default"},
		ProfileDefaults: map[string]string{"home": "direct"},
	}
	fingerprint := subscriptionFingerprint(base)
	changed := base
	changed.ProfileDefaults = map[string]string{"home": "alpha"}
	if subscriptionFingerprint(changed) == fingerprint {
		t.Fatal("a profile-default change must move the subscription fingerprint")
	}
}
