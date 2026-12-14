package control

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W5.1/W5.2 gates: the technical role id stays immutable while the display
// name is a separate editable label, and the snapshot carries a non-secret
// configured projection that never leaks a credential.

// secretFixtureConfig builds a configuration whose credentials are literal
// marker values, so a snapshot that leaks one is detectable.
func secretFixtureConfig(t *testing.T, name string) *config.Config {
	t.Helper()
	return &config.Config{
		Name:        name,
		DisplayName: "Lab " + name,
		Protocol:    config.ProtocolAWG2,
		Interface:   "kk" + name,
		Address:     []string{"10.10.0.2/32"},
		MTU:         1380,
		StateDir:    filepath.Join(t.TempDir(), "state", name),
		Profiles:    []string{"default"},
		AWG2: &config.AWG2Config{
			PrivateKey:    "SECRET-PRIVATE-KEY-MARKER",
			PeerPublicKey: "peer-public-key",
			PresharedKey:  "SECRET-PRESHARED-KEY-MARKER",
			Endpoint:      "vpn.example.com:51820",
			AllowedIPs:    []string{"0.0.0.0/0"},
			JC:            3,
			JMin:          10,
			JMax:          20,
			H1:            "111",
		},
	}
}

func TestValidateDisplayNameRules(t *testing.T) {
	for name, tc := range map[string]struct {
		value string
		ok    bool
	}{
		"empty means the id":  {value: "", ok: true},
		"plain label":         {value: "Дом · Амстердам", ok: true},
		"leading whitespace":  {value: " lab", ok: false},
		"trailing whitespace": {value: "lab ", ok: false},
		"newline":             {value: "lab\nsecond", ok: false},
		"tab":                 {value: "lab\tsecond", ok: false},
		"control character":   {value: "lab\x00second", ok: false},
		"too long":            {value: strings.Repeat("я", 81), ok: false},
		"exact limit":         {value: strings.Repeat("я", 80), ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			err := config.ValidateDisplayName(tc.value)
			if tc.ok && err != nil {
				t.Fatalf("ValidateDisplayName(%q) = %v, want nil", tc.value, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("ValidateDisplayName(%q) must be rejected", tc.value)
			}
		})
	}
}

// TestDisplayNameIsNotIdentity: two roles may share a label while their ids
// stay the command addresses.
func TestDisplayNameIsNotIdentity(t *testing.T) {
	manager := newProfileTestManager(t, &fakeLauncher{}, "one", "two")
	manager.mu.Lock()
	manager.roles["one"].cfg.DisplayName = "Общий"
	manager.roles["two"].cfg.DisplayName = "Общий"
	manager.bumpLocked()
	manager.mu.Unlock()

	snapshot := manager.Snapshot()
	ids := map[string]string{}
	labels := map[string]string{}
	for _, role := range snapshot.Roles {
		ids[role.ID] = role.Label
		labels[role.Label] = role.ID
	}
	if len(ids) != 2 {
		t.Fatalf("the ids collapsed: %v", ids)
	}
	if ids["one"] != "Общий" || ids["two"] != "Общий" {
		t.Fatalf("labels = %v, want both roles to share the label", ids)
	}
	// The label is never an address: a command by id still resolves exactly.
	if err := manager.ConnectRole(context.Background(), "one"); err != nil {
		t.Fatalf("ConnectRole(one): %v", err)
	}
	if enabled, _ := roleFlags(manager, "one"); !enabled {
		t.Fatal("the id-addressed connect did not reach the role")
	}
	if enabled, _ := roleFlags(manager, "two"); enabled {
		t.Fatal("an id-addressed command reached a different role")
	}
	// No display name falls back to the technical id.
	manager.mu.Lock()
	manager.roles["one"].cfg.DisplayName = ""
	manager.bumpLocked()
	manager.mu.Unlock()
	for _, role := range manager.Snapshot().Roles {
		if role.ID == "one" && role.Label != "one" {
			t.Fatalf("empty display name resolved to %q, want the id", role.Label)
		}
	}
}

// TestConfiguredSnapshotNeverCarriesASecret is the safety gate: the encoded
// snapshot must not contain any credential literal.
func TestConfiguredSnapshotNeverCarriesASecret(t *testing.T) {
	cfg := secretFixtureConfig(t, "one")
	projection := configuredRoleSnapshot(cfg)
	encoded, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET-PRIVATE-KEY-MARKER", "SECRET-PRESHARED-KEY-MARKER"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("the configured projection leaked %q: %s", secret, encoded)
		}
	}
	if !projection.AWG.PrivateKeySet || !projection.AWG.PresharedKeySet {
		t.Fatal("the projection must report that a credential is configured")
	}
	if projection.AWG.Endpoint != "vpn.example.com:51820" || projection.MTU != 1380 {
		t.Fatalf("the projection dropped non-secret configuration: %+v", projection)
	}
	if projection.DisplayName != "Lab one" {
		t.Fatalf("display name = %q", projection.DisplayName)
	}

	// The same invariant through the full role snapshot, which is what reaches
	// the wire.
	manager := newProfileTestManager(t, &fakeLauncher{}, "one")
	manager.mu.Lock()
	manager.roles["one"].cfg = cfg
	manager.roles["one"].configPath = cfg.StateDir + "/one.toml"
	manager.bumpLocked()
	manager.mu.Unlock()
	full, err := json.Marshal(manager.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET-PRIVATE-KEY-MARKER", "SECRET-PRESHARED-KEY-MARKER"} {
		if strings.Contains(string(full), secret) {
			t.Fatalf("the role snapshot leaked %q", secret)
		}
	}
}

// TestConfiguredFingerprintMovesOnConfiguredChange: a label/endpoint/MTU edit
// is rendered state, so the subscription must push without any runtime change.
func TestConfiguredFingerprintMovesOnConfiguredChange(t *testing.T) {
	base := Snapshot{
		CoreState:      "Ready",
		AggregateState: "Ready",
		ActiveProfile:  "default",
		Profiles:       []string{"default"},
		Roles: []RoleSnapshot{{
			ID:    "one",
			Label: "Lab one",
			Configured: ConfiguredRoleSnapshot{
				DisplayName: "Lab one",
				Address:     []string{"10.10.0.2/32"},
				MTU:         1380,
				AWG:         &ConfiguredAWGSnapshot{Endpoint: "vpn.example.com:51820"},
			},
		}},
	}
	fingerprint := subscriptionFingerprint(base)

	for name, mutate := range map[string]func(*Snapshot){
		"display name": func(s *Snapshot) { s.Roles[0].Configured.DisplayName = "Переименовано" },
		"endpoint":     func(s *Snapshot) { s.Roles[0].Configured.AWG.Endpoint = "other.example.com:51820" },
		"mtu":          func(s *Snapshot) { s.Roles[0].Configured.MTU = 1400 },
		"address":      func(s *Snapshot) { s.Roles[0].Configured.Address = []string{"10.10.0.9/32"} },
	} {
		t.Run(name, func(t *testing.T) {
			changed := base
			changed.Roles = []RoleSnapshot{base.Roles[0]}
			changed.Roles[0].Configured.AWG = &ConfiguredAWGSnapshot{Endpoint: "vpn.example.com:51820"}
			mutate(&changed)
			if subscriptionFingerprint(changed) == fingerprint {
				t.Fatalf("a %s change must move the subscription fingerprint", name)
			}
		})
	}
}

// TestConfigCloneIsDeep is the copy contract applyRolePatch relies on: mutating
// a clone must never touch the live configuration.
func TestConfigCloneIsDeep(t *testing.T) {
	original := secretFixtureConfig(t, "one")
	original.VLESS = &config.VLESSRealityConfig{
		Endpoint: "example.com:443",
		UUID:     "uuid-value",
		XHTTP:    &config.VLESSXHTTPConfig{Host: "example.com", Path: "/x"},
	}
	original.OpenConnect = &config.OpenConnectConfig{Gateway: "vpn.example.com", Username: "operator"}

	clone := original.Clone()
	if clone == original {
		t.Fatal("Clone must return a new value")
	}
	clone.Address[0] = "10.10.0.99/32"
	clone.Profiles[0] = "work"
	clone.AWG2.AllowedIPs[0] = "10.0.0.0/8"
	clone.AWG2.PrivateKey = "changed"
	clone.VLESS.UUID = "changed"
	clone.VLESS.XHTTP.Host = "changed"
	clone.OpenConnect.Username = "changed"

	if original.Address[0] != "10.10.0.2/32" {
		t.Fatal("Address aliased the clone")
	}
	if original.Profiles[0] != "default" {
		t.Fatal("Profiles aliased the clone")
	}
	if original.AWG2.AllowedIPs[0] != "0.0.0.0/0" {
		t.Fatal("AllowedIPs aliased the clone")
	}
	if original.AWG2.PrivateKey == "changed" || original.VLESS.UUID == "changed" ||
		original.VLESS.XHTTP.Host == "changed" || original.OpenConnect.Username == "changed" {
		t.Fatal("a nested pointer aliased the clone")
	}
	if original.Clone() == nil {
		t.Fatal("a nil receiver must clone to nil")
	}
	var nilConfig *config.Config
	if nilConfig.Clone() != nil {
		t.Fatal("a nil receiver must clone to nil")
	}
}
