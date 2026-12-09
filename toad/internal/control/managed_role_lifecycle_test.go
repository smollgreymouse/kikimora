package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

const lifecycleTestActivation = "0123456789abcdef0123456789abcdef"

func writeLifecycleTestMarker(t *testing.T, configDir string, zones ...string) {
	t.Helper()
	marker := managedModeMarker{
		Schema:         managedModeMarkerSchema,
		Socket:         "/run/kikimora/core.sock",
		ManagedZones:   zones,
		ActivationID:   lifecycleTestActivation,
		ModeGeneration: 1,
	}
	data, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "leshy-managed.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareManagedRoleLifecyclePromotesOnlyRecordedAdd(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	keepPath := writeConfigWithZone(t, configDir, "keep", "amneziawg2", "keep-zone")
	stageDir := managedRoleStageDir(stateDir)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stagePath := writeConfigWithZone(t, stageDir, "new", "amneziawg2", "new-zone")
	stageData, err := os.ReadFile(stagePath)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleTestMarker(t, configDir, "keep-zone", "new-zone")
	add := managedRoleAdd{
		OperationID:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Role:         "new",
		Zone:         "new-zone",
		ActivationID: lifecycleTestActivation,
		Generation:   1,
		ConfigSHA256: managedRoleConfigHash(stageData),
	}
	if err := writeManagedRoleLifecycle(stateDir, managedRoleLifecycleRecord{Schema: managedRoleLifecycleSchema, Adds: []managedRoleAdd{add}}); err != nil {
		t.Fatal(err)
	}

	paths, err := PrepareManagedRoleLifecycleStartup(configDir, stateDir, t.TempDir(), []string{keepPath})
	if err != nil {
		t.Fatalf("prepare staged add: %v", err)
	}
	activePath := filepath.Join(configDir, "new.toml")
	if len(paths) != 2 || paths[0] != keepPath || paths[1] != activePath {
		t.Fatalf("prepared paths = %v, want keep then promoted add", paths)
	}
	activeData, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("read promoted TOML: %v", err)
	}
	if managedRoleConfigHash(activeData) != add.ConfigSHA256 {
		t.Fatal("promoted TOML differs from the staged identity")
	}
	if _, err := os.Stat(stagePath); err != nil {
		t.Fatalf("stage must remain until startup policy verification: %v", err)
	}
}

func TestStagedAddMarkerCommitWaitsForLifecycleReplay(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	routingDir := t.TempDir()
	keepPath := writeConfigWithZone(t, configDir, "keep", "amneziawg2", "keep-zone")
	stageDir := managedRoleStageDir(stateDir)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stagePath := writeConfigWithZone(t, stageDir, "new", "amneziawg2", "new-zone")
	stageData, err := os.ReadFile(stagePath)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleTestMarker(t, configDir, "keep-zone")
	add := managedRoleAdd{
		OperationID:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Role:         "new",
		Zone:         "new-zone",
		ActivationID: lifecycleTestActivation,
		Generation:   1,
		ConfigSHA256: managedRoleConfigHash(stageData),
	}
	if err := writeManagedRoleLifecycle(stateDir, managedRoleLifecycleRecord{
		Schema: managedRoleLifecycleSchema, Adds: []managedRoleAdd{add},
	}); err != nil {
		t.Fatal(err)
	}
	paths, err := PrepareManagedRoleLifecycleStartup(configDir, stateDir, routingDir, []string{keepPath})
	if err != nil {
		t.Fatalf("prepare staged add: %v", err)
	}

	manager, err := NewManagerWithLegacyAndDeps(configDir, paths, &fakeLauncher{}, "", "", "", managerDependencies{
		restorePolicy: DeferManagedRestore,
	})
	if err != nil {
		t.Fatalf("new deferred manager: %v", err)
	}
	manager.monitorCancel()
	t.Cleanup(func() { _ = manager.Close() })
	runtimeDir := t.TempDir()
	if err := manager.SetRuntimePaths(RuntimePaths{
		LeshyConfig:      filepath.Join(runtimeDir, "leshy.toml"),
		RoutingDir:       filepath.Join(runtimeDir, "routing"),
		BypassConfig:     filepath.Join(runtimeDir, "bypass.json"),
		LeshyPublication: filepath.Join(runtimeDir, "published"),
		RoleStateRoot:    filepath.Join(runtimeDir, "role-state"),
		SecretsDir:       filepath.Join(runtimeDir, "secrets"),
	}); err != nil {
		t.Fatalf("set hermetic runtime paths: %v", err)
	}
	stageAuthKey(t, stateDir)
	if err := WriteCommittedModeGeneration(stateDir, 1); err != nil {
		t.Fatal(err)
	}

	state, err := manager.StartupManagedAuthority(stateDir)
	if err != nil {
		t.Fatalf("startup managed authority: %v", err)
	}
	if !state.Managed || state.Marker == nil {
		t.Fatalf("startup descriptor = %#v, want managed marker", state)
	}
	marker, found, err := readManagedMarker(filepath.Join(configDir, "leshy-managed.json"))
	if err != nil || !found {
		t.Fatalf("read marker before lifecycle replay: found=%v err=%v", found, err)
	}
	if len(marker.ManagedZones) != 1 || marker.ManagedZones[0] != "keep-zone" {
		t.Fatalf("startup authority enrolled staged zone before lifecycle replay: %v", marker.ManagedZones)
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Adds) != 1 {
		t.Fatalf("staged-add record was removed before final policy verification: %+v", record.Adds)
	}
	if _, err := os.Stat(manager.leshyConfigPath); !os.IsNotExist(err) {
		t.Fatalf("strict config gate ran before lifecycle replay: %v", err)
	}

	if err := manager.ResumeManagedRoleRetirements(context.Background()); err != nil {
		t.Fatalf("replay managed lifecycle: %v", err)
	}
	marker, found, err = readManagedMarker(filepath.Join(configDir, "leshy-managed.json"))
	if err != nil || !found {
		t.Fatalf("read marker after lifecycle replay: found=%v err=%v", found, err)
	}
	if len(marker.ManagedZones) != 2 || marker.ManagedZones[0] != "keep-zone" || marker.ManagedZones[1] != "new-zone" {
		t.Fatalf("marker after lifecycle replay = %v, want keep-zone and new-zone", marker.ManagedZones)
	}
	record, err = readManagedRoleLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Adds) != 0 {
		t.Fatalf("staged-add record remains after policy verification: %+v", record.Adds)
	}
	if _, err := config.ReadLeshyServerStrict(manager.leshyConfigPath); err != nil {
		t.Fatalf("read back generated Leshy config: %v", err)
	}
}

func TestPrepareManagedRoleLifecycleKeepsRetiringTOMLUntilResourcesClean(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	routingDir := t.TempDir()
	keepPath := writeConfigWithZone(t, configDir, "keep", "amneziawg2", "keep-zone")
	retiringPath := writeConfigWithZone(t, configDir, "retiring", "amneziawg2", "old-zone")
	data, err := os.ReadFile(retiringPath)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleTestMarker(t, configDir, "keep-zone", "old-zone")
	retirement := managedRoleRetirement{
		OperationID:  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Role:         "retiring",
		Zone:         "old-zone",
		ActivationID: lifecycleTestActivation,
		Generation:   1,
		ConfigSHA256: managedRoleConfigHash(data),
		Phase:        managedRoleRetiring,
	}
	writeRecord := func(phase string) {
		t.Helper()
		retirement.Phase = phase
		if err := writeManagedRoleLifecycle(stateDir, managedRoleLifecycleRecord{
			Schema: managedRoleLifecycleSchema, Retirements: []managedRoleRetirement{retirement},
		}); err != nil {
			t.Fatal(err)
		}
	}

	writeRecord(managedRoleRetiring)
	paths, err := PrepareManagedRoleLifecycleStartup(configDir, stateDir, routingDir, []string{keepPath})
	if err != nil {
		t.Fatalf("prepare retiring role: %v", err)
	}
	if len(paths) != 2 || paths[1] != retiringPath {
		t.Fatalf("retiring phase paths = %v, source TOML must remain loadable", paths)
	}
	if _, err := os.Stat(retiringPath); err != nil {
		t.Fatalf("retiring phase removed source TOML: %v", err)
	}

	if err := os.WriteFile(filepath.Join(routingDir, "retiring.txt"), []byte("example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeRecord(managedRoleResourcesClean)
	paths, err = PrepareManagedRoleLifecycleStartup(configDir, stateDir, routingDir, []string{keepPath, retiringPath})
	if err != nil {
		t.Fatalf("prepare resources-clean role: %v", err)
	}
	if len(paths) != 1 || paths[0] != keepPath {
		t.Fatalf("resources-clean paths = %v, want only the unaffected role", paths)
	}
	if _, err := os.Stat(retiringPath); !os.IsNotExist(err) {
		t.Fatalf("resources-clean TOML still exists or could not be inspected: %v", err)
	}
	if _, err := os.Stat(filepath.Join(routingDir, "retiring.txt")); !os.IsNotExist(err) {
		t.Fatalf("resources-clean routing list still exists or could not be inspected: %v", err)
	}
}

func TestManagedRoleLifecycleValidationAllowsZoneLessRetirementOnly(t *testing.T) {
	base := managedRoleRetirement{
		OperationID:  "cccccccccccccccccccccccccccccccc",
		Role:         "local-role",
		ActivationID: lifecycleTestActivation,
		Generation:   1,
		ConfigSHA256: managedRoleConfigHash([]byte("role config")),
		Phase:        managedRoleRetiring,
	}
	if err := validateManagedRoleLifecycleRecord(managedRoleLifecycleRecord{
		Schema: managedRoleLifecycleSchema, Retirements: []managedRoleRetirement{base},
	}); err != nil {
		t.Fatalf("zone-less retirement should be valid: %v", err)
	}
	if err := validateManagedRoleLifecycleRecord(managedRoleLifecycleRecord{
		Schema: managedRoleLifecycleSchema,
		Adds: []managedRoleAdd{{
			OperationID: base.OperationID, Role: base.Role, ActivationID: base.ActivationID,
			Generation: base.Generation, ConfigSHA256: base.ConfigSHA256,
		}},
	}); err == nil {
		t.Fatal("zone-less managed add should be rejected")
	}
}

func TestManagedRoleAddIsStagedWithoutLiveEnrollment(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	existingPath := writeConfigWithZone(t, configDir, "existing", "amneziawg2", "existing-zone")
	candidatePath := writeConfigWithZone(t, t.TempDir(), "candidate", "amneziawg2", "candidate-zone")
	candidate, err := config.Load(candidatePath)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManagerWithConfigDir(configDir, []string{existingPath}, &fakeLauncher{}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	manager.SetStateDir(stateDir)
	manager.mu.Lock()
	manager.startupCommitted = committedManagedState{
		Managed: true,
		Marker: &managedModeMarker{
			Schema: managedModeMarkerSchema, Socket: "/run/kikimora/core.sock",
			ManagedZones: []string{"existing-zone"}, ActivationID: lifecycleTestActivation,
			ModeGeneration: 1,
		},
	}
	manager.mu.Unlock()

	manager.policyMu.Lock()
	name, err := manager.addRoleConfigLive(context.Background(), candidate, nil)
	manager.policyMu.Unlock()
	if err != nil {
		t.Fatalf("stage managed role add: %v", err)
	}
	if name != "candidate" {
		t.Fatalf("staged role name = %q, want candidate", name)
	}
	if _, loaded := manager.roles[name]; loaded {
		t.Fatal("staged role was enrolled in the running manager")
	}
	if _, err := os.Stat(filepath.Join(configDir, name+".toml")); !os.IsNotExist(err) {
		t.Fatalf("staged role appeared in the active config set: %v", err)
	}
	if _, err := os.Stat(managedRoleStagePath(stateDir, name)); err != nil {
		t.Fatalf("staged TOML missing: %v", err)
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Adds) != 1 || record.Adds[0].Role != name {
		t.Fatalf("managed lifecycle adds = %+v, want candidate", record.Adds)
	}
}

func TestProductionConstructorDefersProfileDefaultValidation(t *testing.T) {
	configDir := t.TempDir()
	rolePath := writeConfig(t, configDir, "primary", "amneziawg2")
	if err := os.WriteFile(filepath.Join(configDir, "profile-defaults.json"),
		[]byte(`{"schema":1,"profiles":{"default":"missing-role"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManagerWithConfigDir(configDir, []string{rolePath}, &fakeLauncher{}, "", "", "")
	if err != nil {
		t.Fatalf("production constructor should defer profile-reference validation: %v", err)
	}
	defer manager.Close()
	if err := manager.ValidateProfileDefaults(); err == nil {
		t.Fatal("deferred profile-default validation accepted an unknown role")
	}
}

func TestRemoveRoleIPv6SettingPreservesSiblingPolicies(t *testing.T) {
	dir := t.TempDir()
	if _, err := config.WriteRoleIPv6Setting(dir, "keep", true); err != nil {
		t.Fatal(err)
	}
	if _, err := config.WriteRoleIPv6Setting(dir, "retiring", false); err != nil {
		t.Fatal(err)
	}
	settings, err := config.RemoveRoleIPv6Setting(dir, "retiring")
	if err != nil {
		t.Fatalf("remove retired IPv6 policy: %v", err)
	}
	if len(settings) != 1 || settings["keep"] != true {
		t.Fatalf("remaining IPv6 settings = %v, want only keep=true", settings)
	}
	if _, exists := settings["retiring"]; exists {
		t.Fatal("retired role IPv6 setting remains in memory")
	}
	if _, err := config.RemoveRoleIPv6Setting(dir, "retiring"); err != nil {
		t.Fatalf("repeat role IPv6 cleanup: %v", err)
	}
}

func TestRetirementDesiredStateUpdatesPreserveOtherRolesAndActiveProfile(t *testing.T) {
	store := FileDesiredStateStore{Path: filepath.Join(t.TempDir(), "desired.json")}
	initial := PersistedDesiredState{
		Schema:        DesiredStateSchema,
		ActiveProfile: "work",
		Roles:         map[string]bool{"keep": true, "retiring": true, "sleeping": false},
	}
	if err := store.Save(context.Background(), initial); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{desiredStore: store}
	if err := manager.updateDesiredRoleForRetirement(context.Background(), "retiring", false); err != nil {
		t.Fatalf("persist desired=false: %v", err)
	}
	state, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveProfile != "work" || state.Roles["keep"] != true || state.Roles["sleeping"] != false || state.Roles["retiring"] {
		t.Fatalf("desired state after stop = %+v, other intent changed", state)
	}
	if err := manager.updateDesiredRoleForRetirement(context.Background(), "retiring", true); err != nil {
		t.Fatalf("remove retired role intent: %v", err)
	}
	state, err = store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveProfile != "work" || state.Roles["keep"] != true || state.Roles["sleeping"] != false {
		t.Fatalf("desired state after removal = %+v, sibling intent changed", state)
	}
	if _, exists := state.Roles["retiring"]; exists {
		t.Fatalf("retired role remains in desired state: %+v", state.Roles)
	}
}

func TestManagedRemovalRejectsDefaultOwnersBeforeWritingTombstone(t *testing.T) {
	for _, tc := range []struct {
		name           string
		bypassMode     string
		profileDefault bool
	}{
		{name: "global bypass owner", bypassMode: "primary"},
		{name: "profile default owner", bypassMode: config.BypassDirect, profileDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configDir := t.TempDir()
			stateDir := t.TempDir()
			rolePath := writeConfigWithZone(t, configDir, "primary", "amneziawg2", "primary-zone")
			manager, err := NewManagerWithConfigDir(configDir, []string{rolePath}, &fakeLauncher{}, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			manager.SetStateDir(stateDir)
			manager.mu.Lock()
			manager.startupCommitted = committedManagedState{
				Managed: true,
				Marker: &managedModeMarker{
					Schema: managedModeMarkerSchema, Socket: "/run/kikimora/core.sock",
					ManagedZones: []string{"primary-zone"}, ActivationID: lifecycleTestActivation,
					ModeGeneration: 1,
				},
			}
			manager.bypassMode = tc.bypassMode
			if tc.profileDefault {
				manager.profileDefaults["work"] = "primary"
			}
			manager.mu.Unlock()

			if _, err := manager.RemoveTunnelCtx(context.Background(), "primary"); err == nil {
				t.Fatal("default owner retirement should be rejected")
			}
			if _, err := os.Stat(rolePath); err != nil {
				t.Fatalf("rejected retirement removed source TOML: %v", err)
			}
			if _, err := os.Stat(managedRoleLifecyclePath(stateDir)); !os.IsNotExist(err) {
				t.Fatalf("rejected retirement left a tombstone or failed to inspect it: %v", err)
			}
		})
	}
}

func TestPolicySettersRejectRetiringRoleBeforeWrites(t *testing.T) {
	manager := newProfileTestManager(t, &fakeLauncher{}, "one")
	manager.monitorCancel()

	stateDir := t.TempDir()
	routingDir := t.TempDir()
	runtimeDir := t.TempDir()
	leshyConfig := filepath.Join(runtimeDir, "leshy.toml")
	if err := manager.SetRuntimePaths(RuntimePaths{
		LeshyConfig:      leshyConfig,
		RoutingDir:       routingDir,
		BypassConfig:     filepath.Join(runtimeDir, "bypass.json"),
		LeshyPublication: filepath.Join(runtimeDir, "published"),
	}); err != nil {
		t.Fatalf("set hermetic runtime paths: %v", err)
	}
	manager.SetStateDir(stateDir)

	reloadCalled := false
	manager.SetLeshyReloadHook(func(context.Context) error {
		reloadCalled = true
		return nil
	})
	if err := writeManagedRoleLifecycle(stateDir, managedRoleLifecycleRecord{
		Schema: managedRoleLifecycleSchema,
		Retirements: []managedRoleRetirement{{
			OperationID:  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Role:         "one",
			Zone:         "one-zone",
			ActivationID: lifecycleTestActivation,
			Generation:   1,
			ConfigSHA256: strings.Repeat("a", 64),
			Phase:        managedRoleRetiring,
		}},
	}); err != nil {
		t.Fatalf("write retirement record: %v", err)
	}

	if err := manager.SetRoleIPv6("one", false); err == nil || !strings.Contains(err.Error(), "retirement in progress") {
		t.Fatalf("SetRoleIPv6 error = %v, want retirement conflict", err)
	}
	if err := manager.SetRoutingListLive(context.Background(), "one", "example.test\n"); err == nil || !strings.Contains(err.Error(), "retirement in progress") {
		t.Fatalf("SetRoutingListLive error = %v, want retirement conflict", err)
	}
	if reloadCalled {
		t.Fatal("policy setter reloaded Leshy for a retiring role")
	}
	for _, path := range []string{
		config.RoleIPv6SettingsPath(routingDir),
		filepath.Join(routingDir, "one.txt"),
		leshyConfig,
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("policy setter created or failed to inspect %s: %v", path, err)
		}
	}
}
