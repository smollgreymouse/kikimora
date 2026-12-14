package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W5.7/W5.8 gates: the transactional role edit. A STOPPED role changes on
// disk with a generated-config reload; a CONNECTED role must prove the new
// configuration on a replacement process or be rolled back; a second edit and
// every other policy mutation are refused while one runs.

// editableManager builds a manager whose single role is backed by a real TOML
// file, so ReplaceTunnelConfig and the secret store exercise the production
// paths.
func editableManager(t *testing.T, protocol string) (*Manager, *config.Config) {
	t.Helper()
	root := t.TempDir()
	configDir := filepath.Join(root, "toad")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secretDir := filepath.Join(root, "secrets")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var body string
	switch protocol {
	case "openconnect":
		body = `name = "lab"
protocol = "openconnect"
interface = "kklab"
address = ["10.10.0.2/32"]
mtu = 1380
state_dir = ` + tomlString(filepath.Join(root, "state", "lab")) + `
profiles = ["default"]

[openconnect]
gateway = "vpn.example.com"
username = "operator"
token_mode = "none"
`
	default:
		body = `name = "lab"
protocol = "amneziawg2"
interface = "kklab"
address = ["10.10.0.2/32"]
mtu = 1380
state_dir = ` + tomlString(filepath.Join(root, "state", "lab")) + `
profiles = ["default"]

[awg2]
private_key = "private-key-value"
peer_public_key = "peer-key"
preshared_key = ""
endpoint = "vpn.example.com:51820"
allowed_ips = ["0.0.0.0/0"]
persistent_keepalive = 25
jc = 4
jmin = 40
jmax = 70
h1 = "111"
`
	}
	path := filepath.Join(configDir, "lab.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("load the fixture: %v", err)
	}
	manager, err := NewManagerWithConfigDir(configDir, []string{path}, &fakeLauncher{}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	manager.secretsDir = secretDir
	manager.bypassConfigPath = filepath.Join(root, "bypass.conf")
	manager.leshyConfigPath = filepath.Join(root, "config.toml")
	manager.routingDir = filepath.Join(root, "domains")
	manager.reloadHook = func(context.Context) error { return nil }
	return manager, loaded
}

// TestUpdateRoleStoppedRoleCommitsDurably: a stopped role keeps its process-free
// lifecycle and the edit lands on disk, in memory and in the generated config.
func TestUpdateRoleStoppedRoleCommitsDurably(t *testing.T) {
	manager, _ := editableManager(t, "awg")
	reloads := 0
	manager.reloadHook = func(context.Context) error { reloads++; return nil }

	patch := RolePatch{
		Role:        "lab",
		DisplayName: patchString("Дом · лаборатория"),
		MTU:         patchInt(1360),
		AWG: &AWGRolePatch{
			Endpoint:   patchString("other.example.com:51820"),
			AllowedIPs: patchStrings("0.0.0.0/0", "::/0"),
		},
	}
	if err := manager.UpdateRole(context.Background(), patch); err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}

	// Disk: the exact new values, still loadable and with the same mode.
	path := filepath.Join(manager.configDir, "lab.toml")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("config mode = %o, want 600", perm)
	}
	stored, err := config.Load(path)
	if err != nil {
		t.Fatalf("the edited TOML does not load: %v", err)
	}
	if stored.MTU != 1360 || stored.DisplayName != "Дом · лаборатория" ||
		stored.AWG2.Endpoint != "other.example.com:51820" || len(stored.AWG2.AllowedIPs) != 2 {
		t.Fatalf("the disk configuration did not receive the patch: %+v", stored)
	}
	// Identity survives.
	if stored.Name != "lab" || stored.Interface != "kklab" {
		t.Fatalf("the edit moved the technical identity: %+v", stored)
	}
	// Memory and the snapshot follow without a restart.
	manager.mu.Lock()
	memory := manager.roles["lab"].cfg
	manager.mu.Unlock()
	if memory.MTU != 1360 {
		t.Fatalf("the in-memory configuration is stale: %+v", memory)
	}
	var configured ConfiguredRoleSnapshot
	for _, role := range manager.Snapshot().Roles {
		if role.ID == "lab" {
			configured = role.Configured
		}
	}
	if configured.MTU != 1360 || configured.DisplayName != "Дом · лаборатория" {
		t.Fatalf("the snapshot did not follow the edit: %+v", configured)
	}
	if reloads == 0 {
		t.Fatal("a stopped-role edit must regenerate and reload the router config")
	}
	// No process was started by the edit.
	if enabled, hasProcess := roleFlags(manager, "lab"); enabled || hasProcess {
		t.Fatal("a stopped-role edit started the role")
	}
}

// TestUpdateRoleStoppedRoleRestoresExactBytesOnReloadFailure: a failed
// generated-config reload leaves the original file byte-for-byte.
func TestUpdateRoleStoppedRoleRestoresExactBytesOnReloadFailure(t *testing.T) {
	manager, _ := editableManager(t, "awg")
	path := filepath.Join(manager.configDir, "lab.toml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	manager.reloadHook = func(context.Context) error {
		return errReloadRefused
	}
	err = manager.UpdateRole(context.Background(), RolePatch{
		Role: "lab",
		MTU:  patchInt(1400),
	})
	if err == nil {
		t.Fatal("a failed reload must fail the edit")
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(before) != string(after) {
		t.Fatal("the failed edit did not restore the exact original configuration")
	}
	manager.mu.Lock()
	memory := manager.roles["lab"].cfg.MTU
	manager.mu.Unlock()
	if memory == 1400 {
		t.Fatal("the in-memory configuration kept the rejected edit")
	}
}

var errReloadRefused = reloadRefusedError{}

type reloadRefusedError struct{}

func (reloadRefusedError) Error() string { return "the router refused the configuration" }

// TestUpdateRoleRejectsInvalidPatchWithFieldErrors: the wire answer carries the
// stable field keys and changes nothing on disk.
func TestUpdateRoleRejectsInvalidPatchWithFieldErrors(t *testing.T) {
	manager, _ := editableManager(t, "awg")
	path := filepath.Join(manager.configDir, "lab.toml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	result := manager.Handle(context.Background(), Request{
		Version:   3,
		Method:    "UpdateRole",
		RolePatch: &RolePatch{Role: "lab", MTU: patchInt(10), DisplayName: patchString(" bad ")},
	})
	if result.OK {
		t.Fatal("an invalid patch must be rejected")
	}
	fieldErrors := result.FieldErrors
	if fieldErrors == nil {
		t.Fatal("the rejection must carry field errors")
	}
	for _, key := range []string{"mtu", "display_name"} {
		if _, exists := fieldErrors[key]; !exists {
			t.Fatalf("missing field error %q in %v", key, fieldErrors)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("a rejected patch changed the configuration on disk")
	}
}

// TestUpdateRoleRequiresPatch: the wire method refuses without a patch.
func TestUpdateRoleRequiresPatch(t *testing.T) {
	manager, _ := editableManager(t, "awg")
	result := manager.Handle(context.Background(), Request{Version: 3, Method: "UpdateRole"})
	if result.OK {
		t.Fatal("UpdateRole without a role_patch must be rejected")
	}
}

// TestRoleConfigUpdateGateBlocksOtherPolicyMutations: while one connected-role
// edit owns the slot, every other policy mutation is refused with zero change.
func TestRoleConfigUpdateGateBlocksOtherPolicyMutations(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "one", "two")

	manager.mu.Lock()
	token, err := manager.beginRoleConfigUpdateLocked("one")
	manager.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		manager.mu.Lock()
		manager.finishRoleConfigUpdateLocked("one", token)
		manager.mu.Unlock()
	}()

	if snapshot := manager.Snapshot(); snapshot.RoleConfigUpdate != "one" {
		t.Fatalf("the snapshot does not publish the update: %+v", snapshot.RoleConfigUpdate)
	}
	// A second edit is refused.
	if _, err := manager.beginRoleConfigUpdateLocked("two"); err == nil {
		t.Fatal("a second concurrent configuration update must be refused")
	}
	before := manager.Snapshot()
	if err := manager.SetProfileDefault(context.Background(), "work", "direct"); err == nil ||
		!strings.Contains(err.Error(), "being reconfigured") {
		t.Fatalf("SetProfileDefault during a config update = %v, want the gate rejection", err)
	}
	if _, err := manager.CreateProfile("other", nil); err == nil {
		t.Fatal("CreateProfile during a config update must be refused")
	}
	if err := manager.SetProfileRoles("work", []string{"one"}); err == nil {
		t.Fatal("SetProfileRoles during a config update must be refused")
	}
	if err := manager.DisconnectAll(); err == nil || !strings.Contains(err.Error(), "no matching durable undo journal") {
		t.Fatalf("DisconnectAll during a synthetic update without its required durable undo journal = %v", err)
	}
	if err := manager.DisconnectRole("one"); err == nil {
		t.Fatal("DisconnectRole during a config update must be refused")
	}
	if _, err := manager.SetTunnelProfiles("two", []string{"default"}); err == nil {
		t.Fatal("SetTunnelProfiles during a config update must be refused")
	}
	// 09G-W5.7: connect paths are policy transactions too.
	if err := manager.ConnectRole(context.Background(), "one"); err == nil {
		t.Fatal("ConnectRole during a config update must be refused")
	}
	if err := manager.ConnectAll(context.Background()); err == nil {
		t.Fatal("ConnectAll during a config update must be refused")
	}
	after := manager.Snapshot()
	if after.ProfileDefaults["work"] != before.ProfileDefaults["work"] || after.ActiveProfile != before.ActiveProfile {
		t.Fatal("a refused mutation changed the composition")
	}
}

// TestRoleConfigUpdateFingerprintCoversTheUpdate: entering and leaving the
// update state must push even with identical role runtime state.
func TestRoleConfigUpdateFingerprintCoversTheUpdate(t *testing.T) {
	base := Snapshot{CoreState: "Ready", AggregateState: "Ready", ActiveProfile: "default"}
	idle := subscriptionFingerprint(base)
	busy := base
	busy.RoleConfigUpdate = "lab"
	if subscriptionFingerprint(busy) == idle {
		t.Fatal("an in-flight configuration update must move the fingerprint")
	}
}

// TestUpdateRoleRejectsWhileAConfigUpdateIsActive: the public entry also
// refuses, so no second replacement can start.
func TestUpdateRoleRejectsWhileAConfigUpdateIsActive(t *testing.T) {
	manager, _ := editableManager(t, "awg")
	manager.mu.Lock()
	token, err := manager.beginRoleConfigUpdateLocked("lab")
	manager.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		manager.mu.Lock()
		manager.finishRoleConfigUpdateLocked("lab", token)
		manager.mu.Unlock()
	}()
	if err := manager.UpdateRole(context.Background(), RolePatch{Role: "lab", MTU: patchInt(1400)}); err == nil {
		t.Fatal("a second configuration update must be refused")
	}
}

// TestUpdateRoleRejectsWhileAProfileSwitchIsActive: the two policy tokens never
// overlap.
func TestUpdateRoleRejectsWhileAProfileSwitchIsActive(t *testing.T) {
	manager, _ := editableManager(t, "awg")
	manager.mu.Lock()
	id, err := manager.beginCompositionTransitionLocked("default", "work", "")
	manager.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		manager.mu.Lock()
		manager.clearCompositionTransitionLocked(id)
		manager.mu.Unlock()
	}()
	if err := manager.UpdateRole(context.Background(), RolePatch{Role: "lab", MTU: patchInt(1400)}); err == nil ||
		!isSwitchInProgress(err) {
		t.Fatalf("UpdateRole during a profile switch = %v, want the switch rejection", err)
	}
}

// TestUpdateRoleOpenConnectSecretRoundTripsTheCoreOwnedFile: the secret never
// enters the TOML and the file is written 0600.
func TestUpdateRoleOpenConnectSecretRoundTripsTheCoreOwnedFile(t *testing.T) {
	manager, _ := editableManager(t, "openconnect")
	if err := manager.UpdateRole(context.Background(), RolePatch{
		Role: "lab",
		OpenConnect: &OpenConnectRolePatch{
			Gateway: patchString("vpn2.example.com"),
			Secret:  patchString("secret-password-value"),
		},
	}); err != nil {
		t.Fatalf("UpdateRole: %v", err)
	}
	secretPath := filepath.Join(manager.secretsDir, "lab.password")
	info, err := os.Stat(secretPath)
	if err != nil {
		t.Fatalf("the core-owned secret was not written: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("secret mode = %o, want 600", perm)
	}
	raw, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "secret-password-value" {
		t.Fatal("the secret file does not carry the new credential")
	}
	tomlBytes, err := os.ReadFile(filepath.Join(manager.configDir, "lab.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(tomlBytes), "secret-password-value") {
		t.Fatal("the credential reached the TOML")
	}
	// The snapshot reports only that a secret is configured.
	var configured ConfiguredRoleSnapshot
	for _, role := range manager.Snapshot().Roles {
		if role.ID == "lab" {
			configured = role.Configured
		}
	}
	if configured.OpenConnect == nil || !configured.OpenConnect.SecretConfigured {
		t.Fatalf("the snapshot does not report the configured secret: %+v", configured.OpenConnect)
	}
	encoded, err := json.Marshal(manager.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret-password-value") {
		t.Fatal("the snapshot leaked the OpenConnect credential")
	}
}

// TestRoleSecretPathMatchesTheWrittenFile: the edit path derives exactly the
// path the create path writes.
func TestRoleSecretPathMatchesTheWrittenFile(t *testing.T) {
	dir := t.TempDir()
	path, err := config.RoleSecretPath(dir, "lab", config.SecretPassword)
	if err != nil {
		t.Fatal(err)
	}
	written, cleanup, err := config.WriteRoleSecret(dir, "lab", config.SecretPassword, "value")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cleanup() }()
	if path != written {
		t.Fatalf("RoleSecretPath = %q but WriteRoleSecret wrote %q", path, written)
	}
	if _, err := config.RoleSecretPath(dir, "bad name", config.SecretPassword); err == nil {
		t.Fatal("an invalid role name must be rejected")
	}
	if _, err := config.RoleSecretPath(dir, "lab", config.SecretKind("nonsense")); err == nil {
		t.Fatal("an unknown secret kind must be rejected")
	}
}
