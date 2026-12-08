package control

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

func TestManagedRoleAddReplayRetriesAfterMarkerCommitBeforeCleanup(t *testing.T) {
	const activationID = "0123456789abcdef0123456789abcdef"
	configDir := t.TempDir()
	stateDir := t.TempDir()
	routingDir := t.TempDir()
	for role, domain := range map[string]string{"keep": "keep.example", "new": "new.example"} {
		if err := os.WriteFile(filepath.Join(routingDir, role+".txt"), []byte(domain+"\n"), 0o600); err != nil {
			t.Fatalf("write routing list for %s: %v", role, err)
		}
	}
	keepPath := writeConfigWithZone(t, configDir, "keep", "amneziawg2", "keep-zone")
	setManagedAddReplayRulePriority(t, keepPath, 50)
	stageDir := managedRoleStageDir(stateDir)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stagePath := writeConfigWithZone(t, stageDir, "new", "amneziawg2", "new-zone")
	setManagedAddReplayRulePriority(t, stagePath, 51)
	stageData, err := os.ReadFile(stagePath)
	if err != nil {
		t.Fatal(err)
	}
	marker := managedModeMarker{
		Schema:         managedModeMarkerSchema,
		Socket:         "/run/kikimora/core.sock",
		ManagedZones:   []string{"keep-zone"},
		ActivationID:   activationID,
		ModeGeneration: 1,
	}
	markerData, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "leshy-managed.json"), markerData, 0o600); err != nil {
		t.Fatal(err)
	}
	add := managedRoleAdd{
		OperationID:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Role:         "new",
		Zone:         "new-zone",
		ActivationID: activationID,
		Generation:   1,
		ConfigSHA256: managedRoleConfigHash(stageData),
	}
	if err := writeManagedRoleLifecycle(stateDir, managedRoleLifecycleRecord{
		Schema: managedRoleLifecycleSchema,
		Adds:   []managedRoleAdd{add},
	}); err != nil {
		t.Fatal(err)
	}

	paths, err := PrepareManagedRoleLifecycleStartup(configDir, stateDir, routingDir, []string{keepPath})
	if err != nil {
		t.Fatalf("prepare staged add: %v", err)
	}
	if len(paths) != 2 || paths[0] != keepPath || paths[1] != filepath.Join(configDir, "new.toml") {
		t.Fatalf("prepared paths = %v, want keep then promoted role", paths)
	}

	var managers []*Manager
	closed := make(map[*Manager]bool)
	t.Cleanup(func() {
		for _, manager := range managers {
			if !closed[manager] {
				_ = manager.Close()
			}
		}
	})
	newManager := func(rolePaths []string) *Manager {
		t.Helper()
		manager, err := NewManagerWithLegacyAndDeps(configDir, rolePaths, &fakeLauncher{}, "", "", "", managerDependencies{
			restorePolicy: DeferManagedRestore,
		})
		if err != nil {
			t.Fatalf("create deferred manager: %v", err)
		}
		manager.monitorCancel()
		runtimeDir := t.TempDir()
		if err := manager.SetRuntimePaths(RuntimePaths{
			LeshyConfig:      filepath.Join(runtimeDir, "leshy.toml"),
			RoutingDir:       routingDir,
			BypassConfig:     filepath.Join(runtimeDir, "bypass.json"),
			LeshyPublication: filepath.Join(runtimeDir, "published"),
			RoleStateRoot:    filepath.Join(runtimeDir, "role-state"),
			SecretsDir:       filepath.Join(runtimeDir, "secrets"),
		}); err != nil {
			t.Fatalf("set hermetic runtime paths: %v", err)
		}
		stageAuthKey(t, stateDir)
		if err := WriteCommittedModeGeneration(stateDir, 1); err != nil {
			t.Fatalf("write committed mode generation: %v", err)
		}
		if _, err := manager.StartupManagedAuthority(stateDir); err != nil {
			t.Fatalf("start managed authority: %v", err)
		}
		managers = append(managers, manager)
		return manager
	}

	manager := newManager(paths)
	if err := os.Remove(stagePath); err != nil {
		t.Fatalf("remove stage file to inject cleanup failure: %v", err)
	}
	if err := os.Mkdir(stagePath, 0o700); err != nil {
		t.Fatalf("replace stage file with non-empty directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stagePath, "cleanup-blocker"), []byte("preserve"), 0o600); err != nil {
		t.Fatalf("create cleanup obstruction: %v", err)
	}
	if err := manager.ResumeManagedRoleRetirements(context.Background()); err == nil || !strings.Contains(err.Error(), `remove promoted stage for role "new"`) {
		t.Fatalf("first lifecycle replay error = %v, want stage cleanup failure after marker commit", err)
	}

	committedMarker, found, err := readManagedMarker(filepath.Join(configDir, "leshy-managed.json"))
	if err != nil || !found {
		t.Fatalf("read marker after interrupted cleanup: found=%v err=%v", found, err)
	}
	if count := countString(committedMarker.ManagedZones, "new-zone"); count != 1 {
		t.Fatalf("committed marker contains new-zone %d times, want once: %v", count, committedMarker.ManagedZones)
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Adds) != 1 || record.Adds[0] != add {
		t.Fatalf("lifecycle add witness after interrupted cleanup = %+v, want the original add", record.Adds)
	}
	if _, err := config.ReadLeshyServerStrict(manager.leshyConfigPath); err != nil {
		t.Fatalf("Leshy policy was not verified before cleanup failure: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close first manager before replay: %v", err)
	}
	closed[manager] = true

	if err := os.RemoveAll(stagePath); err != nil {
		t.Fatalf("remove injected cleanup obstruction: %v", err)
	}
	if err := os.WriteFile(stagePath, stageData, 0o600); err != nil {
		t.Fatalf("restore the exact staged TOML for startup replay: %v", err)
	}
	paths, err = PrepareManagedRoleLifecycleStartup(configDir, stateDir, routingDir, []string{keepPath})
	if err != nil {
		t.Fatalf("prepare startup replay after committed marker: %v", err)
	}
	restarted := newManager(paths)
	if err := restarted.ResumeManagedRoleRetirements(context.Background()); err != nil {
		t.Fatalf("replay staged add after restart: %v", err)
	}
	if err := restarted.ResumeManagedRoleRetirements(context.Background()); err != nil {
		t.Fatalf("repeat completed lifecycle replay: %v", err)
	}

	committedMarker, found, err = readManagedMarker(filepath.Join(configDir, "leshy-managed.json"))
	if err != nil || !found {
		t.Fatalf("read marker after startup replay: found=%v err=%v", found, err)
	}
	if count := countString(committedMarker.ManagedZones, "new-zone"); count != 1 {
		t.Fatalf("replayed marker contains new-zone %d times, want once: %v", count, committedMarker.ManagedZones)
	}
	record, err = readManagedRoleLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Adds) != 0 {
		t.Fatalf("staged-add record remains after startup replay: %+v", record.Adds)
	}
	if _, err := os.Stat(stagePath); !os.IsNotExist(err) {
		t.Fatalf("staged TOML remains after startup replay or could not be inspected: %v", err)
	}
	zones, err := config.ReadLeshyZones(restarted.leshyConfigPath)
	if err != nil {
		t.Fatalf("read generated Leshy zones after startup replay: %v", err)
	}
	if count := countLeshyZones(zones, "new-zone"); count != 1 {
		t.Fatalf("generated policy contains new-zone %d times, want once", count)
	}
}

func countString(values []string, want string) int {
	count := 0
	for _, value := range values {
		if value == want {
			count++
		}
	}
	return count
}

func setManagedAddReplayRulePriority(t *testing.T, path string, priority int) {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load role config %s: %v", path, err)
	}
	cfg.EndpointPolicy.RulePriority = priority
	var data bytes.Buffer
	if err := config.Encode(&data, cfg); err != nil {
		t.Fatalf("encode role config %s with endpoint priority: %v", path, err)
	}
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatalf("write role config %s with endpoint priority: %v", path, err)
	}
}

func countLeshyZones(zones []config.LeshyZone, want string) int {
	count := 0
	for _, zone := range zones {
		if zone.Name == want {
			count++
		}
	}
	return count
}
