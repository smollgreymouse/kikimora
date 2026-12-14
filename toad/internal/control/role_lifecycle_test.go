package control

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hermeticLifecycleManager builds a Manager with the injected runtime roots
// and a no-op Leshy reload, so the live role lifecycle tests never touch the
// host's /etc, /var/lib or the real Leshy unit.
func hermeticLifecycleManager(t *testing.T, configDir string, paths []string) *Manager {
	t.Helper()
	manager, err := NewManagerWithConfigDir(configDir, paths, &fakeLauncher{}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	manager.monitorCancel()
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.SetRuntimePaths(RuntimePaths{
		LeshyConfig:   filepath.Join(configDir, "leshy", "config.toml"),
		RoutingDir:    filepath.Join(configDir, "routing"),
		BypassConfig:  filepath.Join(configDir, "leshy", "bypass.conf"),
		RoleStateRoot: filepath.Join(configDir, "state", "toads"),
		SecretsDir:    filepath.Join(configDir, "secrets"),
	}); err != nil {
		t.Fatal(err)
	}
	manager.SetLeshyReloadHook(func(context.Context) error { return nil })
	return manager
}

const lifecycleVless = "vless://11111111-1111-1111-1111-111111111111" +
	"@lifecycle.example:443?type=tcp&security=reality&fp=chrome" +
	"&sni=lifecycle.example&pbk=pk-lifecycle&sid=0a&flow=xtls-rprx-vision#lifecycle"

// 09G-W3 mandatory gates: a live create into an inactive custom profile is
// visible immediately with desired=false; a duplicate name is rejected
// before any mutation; the committed role survives a core restart as a
// stopped committed member; a desired-store save failure rolls the whole
// create back and removes the TOML.
func TestLiveCreateIntoCustomProfileRollbackAndRestart(t *testing.T) {
	dir := t.TempDir()
	one := writeConfig(t, dir, "one", "openconnect")
	manager := hermeticLifecycleManager(t, dir, []string{one})

	if created := manager.Handle(context.Background(), Request{Version: 3, Method: "CreateProfile", Profile: "work"}); !created.OK {
		t.Fatalf("CreateProfile: %s", created.Error)
	}

	created := manager.Handle(context.Background(), Request{
		Version: 3, Method: "ImportTunnel",
		Import: &ImportTunnelRequest{Raw: lifecycleVless, Name: "lab", Profile: "work"},
	})
	if !created.OK {
		t.Fatalf("live import: %s", created.Error)
	}
	snapshot := manager.Snapshot()
	var live *RoleSnapshot
	for i := range snapshot.Roles {
		if snapshot.Roles[i].ID == "lab" {
			live = &snapshot.Roles[i]
			break
		}
	}
	if live == nil {
		t.Fatalf("the created role is not live: %v", snapshot.Roles)
	}
	if live.DesiredEnabled || live.State != "Stopped" {
		t.Fatalf("a created role must be stopped and desired=false: %+v", live)
	}
	// The snapshot membership always lists "default" (every role is in the
	// always-on profile); the requested custom profile must be present.
	hasWork := false
	for _, p := range live.Profiles {
		if p == "work" {
			hasWork = true
		}
	}
	if !hasWork {
		t.Fatalf("membership = %v, want it to contain work", live.Profiles)
	}
	if _, err := os.Stat(filepath.Join(dir, "lab.toml")); err != nil {
		t.Fatalf("the create linearization point did not publish the TOML: %v", err)
	}

	// A duplicate name is rejected before any mutation: the second request
	// fails and no state moves.
	duplicate := manager.Handle(context.Background(), Request{
		Version: 3, Method: "ImportTunnel",
		Import: &ImportTunnelRequest{Raw: lifecycleVless, Name: "lab", Profile: "work"},
	})
	if duplicate.OK {
		t.Fatal("a duplicate live import succeeded")
	}
	if !strings.Contains(duplicate.Error, "already loaded") {
		t.Fatalf("duplicate error = %q", duplicate.Error)
	}

	// Restart: the committed create survives as a stopped committed member.
	restartedPaths, err := filepath.Glob(filepath.Join(dir, "*.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(restartedPaths) < 2 {
		t.Fatalf("the restart fixture is missing TOMLs: %v", restartedPaths)
	}
	restarted := hermeticLifecycleManager(t, dir, restartedPaths)
	restartedSnapshot := restarted.Snapshot()
	var sawLab, sawOne bool
	for _, r := range restartedSnapshot.Roles {
		if r.ID == "lab" && !r.DesiredEnabled && r.State == "Stopped" {
			sawLab = true
		}
		if r.ID == "one" {
			sawOne = true
		}
	}
	if !sawLab || !sawOne {
		t.Fatalf("the restart did not reload the committed roles: %v", restartedSnapshot.Roles)
	}

	// The connected/default-owner remove rejection is a precondition row:
	// a stopped role removes fine; a connected one must not.
	if removal := manager.Handle(context.Background(), Request{Version: 3, Method: "RemoveTunnel", Role: "lab"}); !removal.OK {
		t.Fatalf("live remove of a stopped role: %s", removal.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, "lab.toml")); !os.IsNotExist(err) {
		t.Fatalf("the TOML survived the live remove: %v", err)
	}
	if removal := manager.Handle(context.Background(), Request{Version: 3, Method: "RemoveTunnel", Role: "lab"}); removal.OK {
		t.Fatal("removing an absent role succeeded")
	}

}

// 09G-W3 mandatory gate: a desired-store save failure rolls the create back
// — the TOML is removed and no role stays live.
func TestLiveCreateRollsBackWhenDesiredStoreFails(t *testing.T) {
	dir := t.TempDir()
	one := writeConfig(t, dir, "one", "openconnect")
	manager := hermeticLifecycleManager(t, dir, []string{one})
	// An injected store makes the persistence failure deterministic across
	// operating systems; a path under /proc is not reliably unwritable on
	// Windows and can let this rollback test pass its create unexpectedly.
	manager.SetDesiredStateStore(&failingDesiredStateStore{})

	created := manager.Handle(context.Background(), Request{
		Version: 3, Method: "ImportTunnel",
		Import: &ImportTunnelRequest{Raw: lifecycleVless, Name: "lab", Profile: "default"},
	})
	if created.OK {
		t.Fatal("the create succeeded despite the desired-store failure")
	}
	if _, err := os.Stat(filepath.Join(dir, "lab.toml")); !os.IsNotExist(err) {
		t.Fatalf("the rolled-back create left the TOML behind: %v", err)
	}
	if _, exists := manager.roles["lab"]; exists {
		t.Fatal("the rolled-back create left the Manager role live")
	}
	// The desired persistence is the one rollback step the broken store
	// makes unprovable: the plan requires quarantining policy authority in
	// exactly this case, after the TOML and the live role are gone.
	if manager.policyAuthorityError == "" ||
		!strings.Contains(manager.policyAuthorityError, "live role create rollback is unproved") {
		t.Fatalf("policyAuthorityError = %q, want the unproved-rollback quarantine", manager.policyAuthorityError)
	}
}
