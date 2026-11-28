package control

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W3.4: the canonical builders. An imported VLESS link receives a
// core-owned address and exactly the requested membership; a structured
// OpenConnect form writes its secret into the injected secret directory and
// populates only the matching file field; a nonexistent target profile is
// rejected before anything is written.
func TestBuildImportedAndOpenConnectConfigs(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManagerWithConfigDir(filepath.Join(dir, "toads"), nil,
		ExecLauncher{}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	roleState := filepath.Join(dir, "state", "toads")
	secrets := filepath.Join(dir, "secrets")
	if err := manager.SetRuntimePaths(RuntimePaths{RoleStateRoot: roleState, SecretsDir: secrets}); err != nil {
		t.Fatal(err)
	}

	vlessRaw := "vless://11111111-1111-1111-1111-111111111111@vless.example:443?" +
		"type=tcp&security=reality&fp=chrome&sni=sni.example&pbk=pk-value&sid=ab&flow=xtls-rprx-vision#ignored"
	cfg, err := manager.buildImportedConfig(ImportTunnelRequest{
		Raw: vlessRaw, Name: "probe-role", Profile: "default",
	})
	if err != nil {
		t.Fatalf("buildImportedConfig: %v", err)
	}
	if cfg.Name != "probe-role" || cfg.Protocol != config.ProtocolVLESSReality {
		t.Fatalf("imported config identity: %+v", cfg)
	}
	if cfg.Interface != config.TunnelInterface("probe-role") || cfg.MTU != 1380 ||
		cfg.StateDir != filepath.Join(roleState, "probe-role") || cfg.LeshyZone != "probe-role" {
		t.Fatalf("product-owned values were not overwritten: %+v", cfg)
	}
	// "default" membership is nil before Validate, and Validate normalizes
	// it to exactly [default]: the role belongs to the always-on profile
	// only.
	if len(cfg.Profiles) != 1 || cfg.Profiles[0] != "default" {
		t.Fatalf("default membership must normalize to [default], got %v", cfg.Profiles)
	}
	if len(cfg.Address) != 1 || !strings.HasPrefix(cfg.Address[0], "10.9.0.") {
		t.Fatalf("VLESS import must receive a core-owned address, got %v", cfg.Address)
	}
	if cfg.VLESS == nil || cfg.VLESS.UUID != "11111111-1111-1111-1111-111111111111" ||
		cfg.VLESS.ServerName != "sni.example" || cfg.VLESS.Flow != "xtls-rprx-vision" {
		t.Fatalf("VLESS fields did not survive: %+v", cfg.VLESS)
	}

	// A nonexistent profile is rejected before any write.
	if _, err := manager.buildImportedConfig(ImportTunnelRequest{
		Raw: vlessRaw, Name: "probe-role", Profile: "ghost",
	}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("ghost profile error = %v", err)
	}

	form := OpenConnectTunnelRequest{
		Name: "oc-probe", Profile: "default", Gateway: "vpn.example",
		Username: "tester", AuthMethod: "token", Secret: "tok-value",
	}
	ocCfg, cleanup, err := manager.buildOpenConnectConfig(form)
	if err != nil {
		t.Fatalf("buildOpenConnectConfig: %v", err)
	}
	if ocCfg.OpenConnect == nil || ocCfg.OpenConnect.TokenSecretFile == "" ||
		ocCfg.OpenConnect.PasswordFile != "" {
		t.Fatalf("token form must populate TokenSecretFile only: %+v", ocCfg.OpenConnect)
	}
	secretData, err := os.ReadFile(ocCfg.OpenConnect.TokenSecretFile)
	if err != nil || string(secretData) != "tok-value" {
		t.Fatalf("the secret file does not carry the value: %v", err)
	}
	if !strings.HasPrefix(ocCfg.OpenConnect.TokenSecretFile, secrets) {
		t.Fatalf("the secret landed outside the injected secrets dir: %q", ocCfg.OpenConnect.TokenSecretFile)
	}
	if ocCfg.StateDir != filepath.Join(roleState, "oc-probe") {
		t.Fatalf("OpenConnect StateDir was not product-owned: %q", ocCfg.StateDir)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	// A password form populates PasswordFile only.
	passCfg, passCleanup, err := manager.buildOpenConnectConfig(OpenConnectTunnelRequest{
		Name: "oc-pass", Profile: "default", Gateway: "vpn.example",
		Username: "tester", AuthMethod: "password", Secret: "pw",
	})
	if err != nil {
		t.Fatalf("buildOpenConnectConfig(password): %v", err)
	}
	if passCfg.OpenConnect.PasswordFile == "" || passCfg.OpenConnect.TokenSecretFile != "" {
		t.Fatalf("password form must populate PasswordFile only: %+v", passCfg.OpenConnect)
	}
	if err := passCleanup(); err != nil {
		t.Fatal(err)
	}

	// An unsupported auth method is rejected before the secret is written.
	if _, _, err := manager.buildOpenConnectConfig(OpenConnectTunnelRequest{
		Name: "oc-bad", Profile: "default", Gateway: "vpn.example",
		Username: "tester", AuthMethod: "qr-code", Secret: "x",
	}); err == nil || !strings.Contains(err.Error(), "password or token") {
		t.Fatalf("auth_method rejection = %v", err)
	}
}
