package control

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
)

// 09G-W4.5-W4.7 gates: the complete profile lifecycle. Rename and remove edit
// one crash-atomic composition, an active profile is never deleted without a
// successful switch first, and the default owner keeps its fail-closed
// rejection while gaining a valid advertised action.

func lifecycleTestManager(t *testing.T, roles ...string) *Manager {
	t.Helper()
	manager := newProfileTestManager(t, &fakeLauncher{}, roles...)
	root := t.TempDir()
	manager.stateDir = filepath.Join(root, "state")
	if err := os.MkdirAll(manager.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager.bypassConfigPath = filepath.Join(root, "bypass.conf")
	manager.leshyConfigPath = filepath.Join(root, "config.toml")
	manager.routingDir = filepath.Join(root, "domains")
	manager.reloadHook = func(context.Context) error { return nil }
	manager.SetDesiredStateStore(FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")})
	return manager
}

func diskRoleProfiles(t *testing.T, manager *Manager, role string) []string {
	t.Helper()
	cfg, err := config.Load(filepath.Join(manager.configDir, role+".toml"))
	if err != nil {
		t.Fatalf("load %s: %v", role, err)
	}
	return cfg.Profiles
}

func TestRenameProfileMovesEveryReference(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "one")
	if err := manager.SetProfileDefault(context.Background(), "work", "one"); err != nil {
		t.Fatalf("SetProfileDefault(work, one): %v", err)
	}

	if err := manager.RenameProfile(context.Background(), "work", "office"); err != nil {
		t.Fatalf("RenameProfile(work, office): %v", err)
	}

	profiles := manager.Snapshot().Profiles
	if slices.Contains(profiles, "work") {
		t.Fatalf("the old profile name survived the rename: %v", profiles)
	}
	if !slices.Contains(profiles, "office") {
		t.Fatalf("the new profile name is missing: %v", profiles)
	}
	// Every durable reference moves together: role TOML, registry, defaults.
	if got := diskRoleProfiles(t, manager, "one"); !slices.Contains(got, "office") || slices.Contains(got, "work") {
		t.Fatalf("role TOML profiles = %v, want office only", got)
	}
	declared, err := config.ReadDeclaredProfiles(manager.configDir)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(declared, "work") || !slices.Contains(declared, "office") {
		t.Fatalf("declared profiles = %v, want office", declared)
	}
	if got := manager.ProfileDefault("office"); got != "one" {
		t.Fatalf("office default = %q, want one", got)
	}
	if _, exists := manager.ProfileDefaults()["work"]; exists {
		t.Fatal("the old defaults entry survived the rename")
	}
	// A rename changes no process: nothing was started or stopped.
	if enabled, hasProcess := roleFlags(manager, "one"); enabled || hasProcess {
		t.Fatal("a pure rename must not change the running composition")
	}
}

// createOtherProfile registers a second empty profile.
func createOtherProfile(t *testing.T, manager *Manager, name string) {
	t.Helper()
	result := manager.Handle(context.Background(), Request{
		Version: 2, Method: "CreateProfile", Profile: name,
	})
	if !result.OK {
		t.Fatalf("CreateProfile(%s): %s", name, result.Error)
	}
}

func TestRenameProfileRejectsBadTargets(t *testing.T) {
	manager := lifecycleTestManager(t, "one")
	createWorkProfile(t, manager, "one")
	createOtherProfile(t, manager, "other")

	for name, tc := range map[string]struct {
		from, to string
	}{
		"default is immutable": {from: "default", to: "renamed"},
		"unknown source":       {from: "ghost", to: "renamed"},
		"existing target":      {from: "work", to: "other"},
		"invalid target":       {from: "work", to: "bad name"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := manager.RenameProfile(context.Background(), tc.from, tc.to); err == nil {
				t.Fatalf("%s: rename must be rejected", name)
			}
		})
	}
}

func TestRenameActiveProfileKeepsCompositionAndDurableIntent(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "two")
	if err := manager.SetActiveProfile("work"); err != nil {
		t.Fatalf("SetActiveProfile(work): %v", err)
	}
	if err := manager.RenameProfile(context.Background(), "work", "office"); err != nil {
		t.Fatalf("RenameProfile(work, office): %v", err)
	}
	snapshot := manager.Snapshot()
	if snapshot.ActiveProfile != "office" {
		t.Fatalf("active profile = %q, want office", snapshot.ActiveProfile)
	}
	desired, err := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if desired.ActiveProfile != "office" {
		t.Fatalf("durable active profile = %q, want office", desired.ActiveProfile)
	}
}

func TestRemoveProfileWithoutFallbackRules(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "one")

	if err := manager.RemoveProfile(context.Background(), "default", ""); err == nil {
		t.Fatal("the default profile cannot be removed")
	}
	if err := manager.RemoveProfile(context.Background(), "ghost", ""); err == nil {
		t.Fatal("an unknown profile cannot be removed")
	}
	// An inactive profile needs no fallback.
	if err := manager.RemoveProfile(context.Background(), "work", ""); err != nil {
		t.Fatalf("RemoveProfile(work): %v", err)
	}
	if slices.Contains(manager.Snapshot().Profiles, "work") {
		t.Fatal("the removed profile is still listed")
	}
	if got := diskRoleProfiles(t, manager, "one"); slices.Contains(got, "work") {
		t.Fatalf("role TOML still names the removed profile: %v", got)
	}
}

func TestRemoveActiveProfileRequiresFallbackAndSwitchesFirst(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "two")
	if err := manager.SetActiveProfile("work"); err != nil {
		t.Fatalf("SetActiveProfile(work): %v", err)
	}

	if err := manager.RemoveProfile(context.Background(), "work", ""); err == nil {
		t.Fatal("removing the ACTIVE profile without a fallback must be rejected")
	}
	if err := manager.RemoveProfile(context.Background(), "work", "ghost"); err == nil {
		t.Fatal("an unknown fallback must be rejected")
	}
	if err := manager.RemoveProfile(context.Background(), "work", "work"); err == nil {
		t.Fatal("a fallback equal to the removed profile must be rejected")
	}
	if got := manager.Snapshot().ActiveProfile; got != "work" {
		t.Fatalf("a rejected removal moved the active profile to %q", got)
	}

	if err := manager.RemoveProfile(context.Background(), "work", "default"); err != nil {
		t.Fatalf("RemoveProfile(work, default): %v", err)
	}
	snapshot := manager.Snapshot()
	if snapshot.ActiveProfile != "default" {
		t.Fatalf("active profile = %q after the removal, want default", snapshot.ActiveProfile)
	}
	if slices.Contains(snapshot.Profiles, "work") {
		t.Fatal("the removed active profile is still listed")
	}
	// The removed profile's roles fall back to the implicit default profile
	// instead of vanishing from every view.
	if got := diskRoleProfiles(t, manager, "two"); len(got) == 0 {
		t.Fatal("a role lost every profile after the removal")
	}
	desired, err := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if desired.ActiveProfile != "default" {
		t.Fatalf("durable active profile = %q, want default", desired.ActiveProfile)
	}
}

func TestRemoveProfileDropsItsDefaultPreference(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "one", "two")
	if err := manager.SetProfileDefault(context.Background(), "work", "two"); err != nil {
		t.Fatalf("SetProfileDefault(work, two): %v", err)
	}
	if err := manager.RemoveProfile(context.Background(), "work", ""); err != nil {
		t.Fatalf("RemoveProfile(work): %v", err)
	}
	if _, exists := manager.ProfileDefaults()["work"]; exists {
		t.Fatal("the removed profile kept its default preference")
	}
	stored := config.ReadProfileDefaults
	value, err := stored(manager.configDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := value.Profiles["work"]; exists {
		t.Fatal("the removed profile's preference survived on disk")
	}
}

// TestDisconnectDefaultRoleIsTheValidOwnerAction: the owner keeps the
// fail-closed bare rejection, and the composite action performs the protected
// handover to direct followed by the ordinary disconnect.
func TestDisconnectDefaultRoleIsTheValidOwnerAction(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "one", "two")
	connectBypassRoles(t, manager, "one")
	waitRoleState(t, manager, "one", true, true)
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	if err := manager.DisconnectRole("one"); err == nil {
		t.Fatal("the bare DisconnectRole owner rejection must stay in place")
	}

	// The snapshot advertises the composite action instead of the impossible
	// one.
	snapshot := manager.Snapshot()
	var advertised []string
	for _, role := range snapshot.Roles {
		if role.ID == "one" {
			advertised = role.AvailableActions
		}
	}
	if !slices.Contains(advertised, actionDisconnectAndDirect) {
		t.Fatalf("the default owner advertised %v, want %q", advertised, actionDisconnectAndDirect)
	}
	if slices.Contains(advertised, "disconnect") {
		t.Fatalf("the default owner still advertises the impossible bare disconnect: %v", advertised)
	}

	if err := manager.DisconnectDefaultRole(context.Background(), "one"); err != nil {
		t.Fatalf("DisconnectDefaultRole(one): %v", err)
	}
	if got := manager.BypassMode(); got != config.BypassDirect {
		t.Fatalf("effective default = %q, want direct", got)
	}
	if enabled, _ := roleFlags(manager, "one"); enabled {
		t.Fatal("the role stayed desired after the composite disconnect")
	}
	if got := manager.ProfileDefault(manager.Snapshot().ActiveProfile); got != config.BypassDirect {
		t.Fatalf("the active profile default = %q, want direct", got)
	}
}

func TestDisconnectDefaultRoleDrainsRecoveringOwnerWithoutPublication(t *testing.T) {
	manager, _ := managedBypassManager(t)
	connectBypassRoles(t, manager, "one")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	intent := LeshyRouteIntent{Zone: config.BypassList, Prefix: "203.0.113.201/32", Source: LeshyRouteDNS}
	if _, err := manager.selectedRoutes.Ensure(context.Background(), intent); err != nil {
		t.Fatalf("Ensure bypass route: %v", err)
	}

	readyRuntimeForRole := manager.selectedRoutes.roleRuntime
	manager.selectedRoutes.roleRuntime = func(role string) (core.RoleRuntime, bool) {
		runtime, ok := readyRuntimeForRole(role)
		if role == "one" {
			runtime.State = core.RoleRecovering
			runtime.Reason = "awaiting AWG2 handshake"
			runtime.Publication.Published = false
			runtime.Validation.Healthy = false
		}
		return runtime, ok
	}

	if err := manager.DisconnectDefaultRole(context.Background(), "one"); err != nil {
		t.Fatalf("DisconnectDefaultRole(one) from Recovering: %v", err)
	}
	if got := manager.BypassMode(); got != config.BypassDirect {
		t.Fatalf("effective default = %q, want direct", got)
	}
	if enabled, _ := roleFlags(manager, "one"); enabled {
		t.Fatal("the recovering owner stayed desired after disconnect")
	}
	if entries := manager.selectedRoutes.RegistrySnapshot("one"); len(entries) != 0 {
		t.Fatalf("selected-route ownership remained after disconnect: %#v", entries)
	}
}

func TestDisconnectDefaultRoleRejectsNonOwner(t *testing.T) {
	manager := lifecycleTestManager(t, "one", "two")
	createWorkProfile(t, manager, "one", "two")
	connectBypassRoles(t, manager, "two")
	waitRoleState(t, manager, "two", true, true)
	if err := manager.DisconnectDefaultRole(context.Background(), "two"); err == nil {
		t.Fatal("a role that is not the effective default owner must be rejected")
	}
	if enabled, _ := roleFlags(manager, "two"); !enabled {
		t.Fatal("a rejected composite disconnect still disabled the role")
	}
}
