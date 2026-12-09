package control

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// The D7R committed-state matrix (08D1 post-D7 audit §5, companion coverage
// audit §1-§3): every test reconstructs the production startup from a staged
// durable crash state — a fresh deferred Manager, journal recovery, a fresh
// committed load, the restore — and proves the final mode, generation and
// config identity. The stale pre-recovery marker cache is gone; these tests
// are the regression proof.

// deferredManager builds a production-style deferred Manager over one temp
// directory: configDir == dir, an explicit leshy config path inside dir and a
// state subdirectory. The manager keeps its monitor goroutine stopped; tests
// close it through the cleanup.
// mustManagedZoneNames resolves the strict zone authority for test staging;
// a duplicate-zone configuration fails the test instead of staging a journal
// the production Enable would refuse.
func mustManagedZoneNames(t *testing.T, manager *Manager) []string {
	t.Helper()
	zones, err := manager.managedZoneNamesStrict()
	if err != nil {
		t.Fatalf("managed zone names: %v", err)
	}
	return zones
}

func deferredManager(t *testing.T) (*Manager, string, string) {
	t.Helper()
	dir := t.TempDir()
	configPath := writeConfig(t, dir, "primary", "openconnect")
	manager, err := NewManagerWithLegacyAndDeps(dir, []string{configPath}, &fakeLauncher{}, "", "", "", managerDependencies{
		restorePolicy: DeferManagedRestore,
	})
	if err != nil {
		t.Fatalf("new deferred manager: %v", err)
	}
	manager.monitorCancel()
	t.Cleanup(func() { _ = manager.Close() })
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager.SetStateDir(stateDir)
	// The generated config lives in the temp tree and the writer lock is
	// overridden into it: the config gate compares the rendered lock against
	// the platform default, not against this test override.
	manager.writerLockPath = filepath.Join(dir, "leshy-writer.lock")
	manager.leshyConfigPath = filepath.Join(dir, "leshy", "config.toml")
	manager.routingDir = filepath.Join(dir, "leshy", "domains")
	manager.bypassConfigPath = filepath.Join(dir, "leshy", "bypass.json")
	return manager, dir, stateDir
}

// stageAuthKey pre-creates the privileged credential: a crashed enable ran on
// a core whose startup already created it (EnsurePrivilegedAuthKey fails
// closed for a managed install without one). The canonical bytes are written
// directly — the hardened-DACL writer locks the file to SYSTEM/Administrators,
// which a non-elevated test process cannot read back; the VM matrices cover
// the real DACL path.
func stageAuthKey(t *testing.T, stateDir string) {
	t.Helper()
	raw := make([]byte, privilegedAuthKeyBytes)
	for i := range raw {
		raw[i] = byte(i + 3)
	}
	encoded := strings.ToLower(hex.EncodeToString(raw)) + "\n"
	if err := os.WriteFile(PrivilegedAuthKeyPath(stateDir), []byte(encoded), 0o600); err != nil {
		t.Fatalf("stage the privileged auth key: %v", err)
	}
}

func stageDesiredState(t *testing.T, manager *Manager, stateDir string, desired PersistedDesiredState) {
	t.Helper()
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	if err := store.Save(context.Background(), desired); err != nil {
		t.Fatalf("stage durable desired state: %v", err)
	}
	manager.SetDesiredStateStore(store)
}

// stageLocalToManagedJournal stages the crash state of an Enable that died
// after the journal write: committed generation 0, no marker, journal with
// the digest of the config the roll-forward must re-render.
func stageLocalToManagedJournal(t *testing.T, manager *Manager, stateDir, socket, activationID string, from uint64) {
	t.Helper()
	server, err := manager.buildLeshyServer(manager.leshyConfigPath, socket, activationID, from+1)
	if err != nil {
		t.Fatal(err)
	}
	zones, err := manager.buildLeshyZones()
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := config.RenderLeshyConfig(server, zones)
	if err != nil {
		t.Fatal(err)
	}
	transition, err := NewManagedLeshyTransition(ManagedLeshyLocal, ManagedLeshyManaged,
		socket, "", activationID, from, mustManagedZoneNames(t, manager), mustConfigDigestV2(t, rendered))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteTransitionJournal(stateDir, *transition); err != nil {
		t.Fatal(err)
	}
}

// stageManagedToLocalJournal stages the crash state of a Disable that died
// before the marker removal: the old managed marker is still on disk and the
// journal names the local target.
func stageManagedToLocalJournal(t *testing.T, manager *Manager, stateDir, socket, fromActivationID string, from uint64) {
	t.Helper()
	server, err := manager.buildLeshyServer(manager.leshyConfigPath, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	zones, err := manager.buildLeshyZones()
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := config.RenderLeshyConfig(server, zones)
	if err != nil {
		t.Fatal(err)
	}
	transition, err := NewManagedLeshyTransition(ManagedLeshyManaged, ManagedLeshyLocal,
		socket, fromActivationID, "", from, mustManagedZoneNames(t, manager), mustConfigDigestV2(t, rendered))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteTransitionJournal(stateDir, *transition); err != nil {
		t.Fatal(err)
	}
}

func writeMarkerFile(t *testing.T, path string, marker managedModeMarker) {
	t.Helper()
	data, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestDeferredProductionRestoreReadsMarkerAfterRecoveryEnable is the §7.5
// "Enable crash before marker exists" case. Startup first restores the exact
// committed local side and retains the journal; desired-state preparation then
// proves the target digest before finalization publishes marker/generation.
func TestDeferredProductionRestoreReadsMarkerAfterRecoveryEnable(t *testing.T) {
	manager, _, stateDir := deferredManager(t)
	stageAuthKey(t, stateDir)
	activationID := "0123456789abcdef0123456789abcdef"
	socket := "/run/kikimora/core.sock"
	desired := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"primary": true}}
	stageDesiredState(t, manager, stateDir, desired)
	stageLocalToManagedJournal(t, manager, stateDir, socket, activationID, 0)

	if manager.ManagedModeActive() {
		t.Fatal("the deferred constructor must not arm managed state before recovery")
	}

	state, err := manager.StartupManagedAuthority(stateDir)
	if err != nil {
		t.Fatalf("startup managed authority: %v", err)
	}
	if state.Managed || state.Marker != nil || state.Generation != 0 {
		t.Fatalf("startup must return the committed local side while the journal is retained: %#v", state)
	}
	if manager.ManagedModeActive() {
		t.Fatal("the uncommitted mode target must not be published")
	}
	if _, found, err := ReadTransitionJournal(stateDir); err != nil || !found {
		t.Fatalf("the mode journal must remain until desired/config proof: found=%v err=%v", found, err)
	}
	if _, err := manager.LoadCommittedManagedState(); err == nil {
		t.Fatal("the public committed-state loader must refuse a retained mode journal")
	}
	if err := manager.PrepareStartupRoutingIntent(desired); err != nil {
		t.Fatalf("prepare durable desired intent: %v", err)
	}
	if err := manager.PrepareStartupModeTransition(desired); err != nil {
		t.Fatalf("prepare the mode target digest: %v", err)
	}
	if err := manager.CompleteStartupModeTransition(); err != nil {
		t.Fatalf("finalize the mode transition: %v", err)
	}
	state, err = manager.LoadCommittedManagedState()
	if err != nil {
		t.Fatalf("load finalized mode: %v", err)
	}
	if !state.Managed || state.Marker == nil || state.Generation != 1 || state.Marker.ActivationID != activationID || state.Marker.Socket != socket {
		t.Fatalf("descriptor after roll-forward: %#v", state)
	}
	if !manager.ManagedModeActive() {
		t.Fatal("the finalized state must arm managed mode")
	}
	snapshot := manager.Snapshot()
	if snapshot.ModeGeneration != 1 {
		t.Fatalf("generation after restore: %d", snapshot.ModeGeneration)
	}
	if snapshot.ActivationIDFingerprint != activationIDFingerprint(activationID) {
		t.Fatalf("activation fingerprint after restore: %q", snapshot.ActivationIDFingerprint)
	}
	if !manager.managedSelected("primary") {
		t.Fatal("the marker-managed role must be armed after restore")
	}
	if _, found, err := ReadTransitionJournal(stateDir); err != nil || found {
		t.Fatalf("journal must be gone after recovery: found=%v err=%v", found, err)
	}
	data, err := os.ReadFile(manager.leshyConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`routing_backend = "kikimora"`,
		`kikimora_socket = "` + socket + `"`,
		`kikimora_activation_id = "` + activationID + `"`,
		"kikimora_mode_generation = 1",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("generated config misses %q:\n%s", want, data)
		}
	}
}

// TestDeferredProductionRestoreReadsAbsenceAfterRecoveryDisable proves the
// old managed side remains authoritative until desired/config proof, after
// which finalization removes the marker and commits the local generation.
func TestDeferredProductionRestoreReadsAbsenceAfterRecoveryDisable(t *testing.T) {
	manager, dir, stateDir := deferredManager(t)
	stageAuthKey(t, stateDir)
	desired := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"primary": false}}
	stageDesiredState(t, manager, stateDir, desired)
	oldActivation := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1"
	socket := "/run/kikimora/core.sock"
	if err := WriteCommittedModeGeneration(stateDir, 5); err != nil {
		t.Fatal(err)
	}
	writeMarkerFile(t, filepath.Join(dir, "leshy-managed.json"), managedModeMarker{
		Schema:         managedModeMarkerSchema,
		Socket:         socket,
		CoreVersion:    "test",
		ManagedZones:   []string{"primary"},
		ActivationID:   oldActivation,
		ModeGeneration: 5,
	})
	stageManagedToLocalJournal(t, manager, stateDir, socket, oldActivation, 5)

	if manager.ManagedModeActive() {
		t.Fatal("the deferred constructor must not apply the marker it saw before recovery")
	}

	state, err := manager.StartupManagedAuthority(stateDir)
	if err != nil {
		t.Fatalf("startup managed authority: %v", err)
	}
	if !state.Managed || state.Marker == nil || state.Generation != 5 {
		t.Fatalf("startup must retain the committed managed source side: %#v", state)
	}
	if !manager.ManagedModeActive() {
		t.Fatal("the current managed side must stay active behind the transition fence")
	}
	if err := manager.PrepareStartupRoutingIntent(desired); err != nil {
		t.Fatalf("prepare all-off desired intent: %v", err)
	}
	if err := manager.PrepareStartupModeTransition(desired); err != nil {
		t.Fatalf("prepare the local target digest: %v", err)
	}
	if err := manager.CompleteStartupModeTransition(); err != nil {
		t.Fatalf("finalize the local target: %v", err)
	}
	state, err = manager.LoadCommittedManagedState()
	if err != nil {
		t.Fatalf("load finalized local mode: %v", err)
	}
	if state.Managed || state.Generation != 6 {
		t.Fatalf("generation after the rollback: %#v", state)
	}
	if manager.ManagedModeActive() {
		t.Fatal("the old managed marker must not survive finalization")
	}
	snapshot := manager.Snapshot()
	if snapshot.ManagedMode || snapshot.ModeGeneration != 6 || snapshot.ActivationIDFingerprint != "" {
		t.Fatalf("snapshot after the rollback: %#v", snapshot)
	}
	if _, err := os.Stat(filepath.Join(dir, "leshy-managed.json")); !os.IsNotExist(err) {
		t.Fatalf("the marker must be gone after the rollback: %v", err)
	}
	data, err := os.ReadFile(manager.leshyConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"routing_backend", "kikimora_socket", "kikimora_activation_id", "kikimora_mode_generation"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("local config still carries %q:\n%s", forbidden, data)
		}
	}
}

// TestCommittedMarkerGenerationMustEqualCommittedCounter is the P0-2 gate: a
// marker whose generation differs from the committed counter fails startup in
// both directions.
func TestCommittedMarkerGenerationMustEqualCommittedCounter(t *testing.T) {
	for _, tc := range []struct {
		name      string
		markerGen uint64
		committed uint64
	}{
		{"marker older than committed", 3, 4},
		{"marker newer than committed", 5, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, dir, stateDir := deferredManager(t)
			stageAuthKey(t, stateDir)
			if err := WriteCommittedModeGeneration(stateDir, tc.committed); err != nil {
				t.Fatal(err)
			}
			writeMarkerFile(t, filepath.Join(dir, "leshy-managed.json"), managedModeMarker{
				Schema:         managedModeMarkerSchema,
				Socket:         "/run/kikimora/core.sock",
				CoreVersion:    "test",
				ManagedZones:   []string{"primary"},
				ActivationID:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1",
				ModeGeneration: tc.markerGen,
			})
			if _, err := manager.StartupManagedAuthority(stateDir); err == nil {
				t.Fatal("a marker generation that contradicts the committed counter must fail startup")
			}
		})
	}
}

// TestCommittedLocalDescriptorRecordsTheCommittedGeneration: no marker means
// local mode at the committed generation, and the diagnostics carry it.
func TestCommittedLocalDescriptorRecordsTheCommittedGeneration(t *testing.T) {
	manager, _, stateDir := deferredManager(t)
	stageAuthKey(t, stateDir)
	if err := WriteCommittedModeGeneration(stateDir, 4); err != nil {
		t.Fatal(err)
	}
	state, err := manager.StartupManagedAuthority(stateDir)
	if err != nil {
		t.Fatalf("startup managed authority: %v", err)
	}
	if state.Managed || state.Generation != 4 {
		t.Fatalf("descriptor: %#v", state)
	}
	snapshot := manager.Snapshot()
	if snapshot.ManagedMode || snapshot.ModeGeneration != 4 || snapshot.ActivationIDFingerprint != "" {
		t.Fatalf("snapshot: %#v", snapshot)
	}
}

// TestCorruptGenerationFileFailsStartup: an unreadable committed counter must
// fail startup instead of being reported as a warning (P0-2).
func TestCorruptGenerationFileFailsStartup(t *testing.T) {
	manager, _, stateDir := deferredManager(t)
	stageAuthKey(t, stateDir)
	if err := os.WriteFile(ModeGenerationPath(stateDir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.StartupManagedAuthority(stateDir); err == nil {
		t.Fatal("a corrupt committed generation must fail startup")
	}
}

// TestStartupConfigGateRewritesStaleConfigs covers the §5.5 rewrite cases: a
// managed descriptor repairs a stale local config, and a local descriptor
// strips managed-only fields from a stale managed config — both before
// readiness.
func TestStartupConfigGateRewritesStaleConfigs(t *testing.T) {
	t.Run("managed descriptor over stale local config", func(t *testing.T) {
		manager, dir, stateDir := deferredManager(t)
		stageAuthKey(t, stateDir)
		if err := WriteCommittedModeGeneration(stateDir, 2); err != nil {
			t.Fatal(err)
		}
		activation := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb2"
		socket := "/run/kikimora/core.sock"
		writeMarkerFile(t, filepath.Join(dir, "leshy-managed.json"), managedModeMarker{
			Schema:         managedModeMarkerSchema,
			Socket:         socket,
			CoreVersion:    "test",
			ManagedZones:   []string{"primary"},
			ActivationID:   activation,
			ModeGeneration: 2,
		})
		staleLocal := "# stale local config\n[server]\nlisten_address = \"127.0.0.1:53053\"\n"
		if err := os.MkdirAll(filepath.Dir(manager.leshyConfigPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manager.leshyConfigPath, []byte(staleLocal), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := manager.StartupManagedAuthority(stateDir)
		if err != nil {
			t.Fatalf("startup managed authority: %v", err)
		}
		if !state.Managed {
			t.Fatalf("descriptor: %#v", state)
		}
		if err := manager.VerifyStartupLeshyConfig(); err != nil {
			t.Fatalf("post-intent startup config gate: %v", err)
		}
		data, err := os.ReadFile(manager.leshyConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `kikimora_activation_id = "`+activation+`"`) {
			t.Fatalf("the managed gate must rewrite the stale local config:\n%s", data)
		}
	})
	t.Run("local descriptor over stale managed config", func(t *testing.T) {
		manager, _, stateDir := deferredManager(t)
		stageAuthKey(t, stateDir)
		if err := WriteCommittedModeGeneration(stateDir, 3); err != nil {
			t.Fatal(err)
		}
		// PC8A §1.3: the stale fixture stays a VALID TOML file (forward
		// slashes) — a malformed generated config is now a fail-closed startup
		// error, not a silent rewrite with default server settings.
		staleManaged := `[server]
listen_address = "127.0.0.1:53053"
routing_backend = "kikimora"
kikimora_socket = "/run/kikimora/core.sock"
writer_lock = "` + strings.ReplaceAll(config.LeshyWriterLockPath(), `\`, `/`) + `"
kikimora_auth_file = "C:/gone.key"
kikimora_activation_id = "cccccccccccccccccccccccccccccccc"
kikimora_mode_generation = 2
`
		if err := os.MkdirAll(filepath.Dir(manager.leshyConfigPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manager.leshyConfigPath, []byte(staleManaged), 0o644); err != nil {
			t.Fatal(err)
		}
		state, err := manager.StartupManagedAuthority(stateDir)
		if err != nil {
			t.Fatalf("startup managed authority: %v", err)
		}
		if state.Managed {
			t.Fatalf("descriptor: %#v", state)
		}
		if err := manager.VerifyStartupLeshyConfig(); err != nil {
			t.Fatalf("post-intent startup config gate: %v", err)
		}
		server, err := config.ReadLeshyServerStrict(manager.leshyConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		if server.RoutingBackend != "" || server.KikimoraSocket != "" || server.KikimoraActivationID != "" || server.KikimoraModeGeneration != 0 {
			t.Fatalf("the local gate must strip the managed fields: %#v", server)
		}
	})
}

// TestStartupConfigGateFailsClosedOnWriteFailure: a config write failure must
// return a startup error — never serve a managed install whose generated
// config could not be produced.
func TestStartupConfigGateFailsClosedOnWriteFailure(t *testing.T) {
	manager, dir, stateDir := deferredManager(t)
	stageAuthKey(t, stateDir)
	if err := WriteCommittedModeGeneration(stateDir, 2); err != nil {
		t.Fatal(err)
	}
	writeMarkerFile(t, filepath.Join(dir, "leshy-managed.json"), managedModeMarker{
		Schema:         managedModeMarkerSchema,
		Socket:         "/run/kikimora/core.sock",
		CoreVersion:    "test",
		ManagedZones:   []string{"primary"},
		ActivationID:   "dddddddddddddddddddddddddddddddd",
		ModeGeneration: 2,
	})
	// The atomic writer creates missing parent directories, so the failure is
	// staged where the rename lands: the config path itself is a directory.
	blocked := filepath.Join(dir, "config.toml")
	if err := os.MkdirAll(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	manager.leshyConfigPath = blocked
	if _, err := manager.StartupManagedAuthority(stateDir); err != nil {
		t.Fatalf("startup managed authority before desired intent: %v", err)
	}
	if err := manager.VerifyStartupLeshyConfig(); err == nil {
		t.Fatal("a managed config write failure must fail the post-intent startup gate")
	}
}

// TestStartupAuthorityRefusesAJournalWithoutMutation: recovery failures keep
// the durable state exactly as staged (fail closed, zero mutation).
func TestStartupAuthorityRefusesAJournalWithoutMutation(t *testing.T) {
	manager, dir, stateDir := deferredManager(t)
	stageAuthKey(t, stateDir)
	// committed 5 + a journal claiming from=0: matches neither generation.
	if err := WriteCommittedModeGeneration(stateDir, 5); err != nil {
		t.Fatal(err)
	}
	stageLocalToManagedJournal(t, manager, stateDir, "/run/kikimora/core.sock",
		"0123456789abcdef0123456789abcdef", 0)
	if _, err := manager.StartupManagedAuthority(stateDir); err == nil {
		t.Fatal("a stale journal must fail startup")
	}
	if _, err := os.Stat(filepath.Join(dir, "leshy-managed.json")); !os.IsNotExist(err) {
		t.Fatal("a refused startup must not write the marker")
	}
	if generation, err := ReadCommittedModeGeneration(stateDir); err != nil || generation != 5 {
		t.Fatalf("a refused startup must not move the generation: %d err=%v", generation, err)
	}
}

// R8B §2.8 (2026-11-17 residual audit): ValidateStartupDesiredPolicy rejects
// persisted policy contradictions before the route-authority reconciler can
// become Ready.
func TestValidateStartupDesiredPolicy(t *testing.T) {
	manager, _ := transactionManager(t)
	if err := manager.SetRuntimePaths(RuntimePaths{
		BypassConfig: filepath.Join(t.TempDir(), "bypass.conf"),
	}); err != nil {
		t.Fatal(err)
	}
	// Load the strict bypass cache (PC8A §1.3 ordering).
	if err := manager.loadRuntimePolicySources(); err != nil {
		t.Fatal(err)
	}

	// Direct bypass: no bypass owner to validate — always OK.
	if err := manager.ValidateStartupDesiredPolicy(PersistedDesiredState{ActiveProfile: "default"}); err != nil {
		t.Fatalf("direct bypass: %v", err)
	}

	// Non-direct bypass owner desired=true: allowed.
	if err := os.WriteFile(manager.bypassConfigPath, []byte("primary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.loadRuntimePolicySources(); err != nil {
		t.Fatal(err)
	}
	desired := PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"primary": true}}
	if err := manager.ValidateStartupDesiredPolicy(desired); err != nil {
		t.Fatalf("bypass owner desired=true: %v", err)
	}

	// Non-direct bypass owner desired=false with no desired sibling: explicit
	// all-off. The configured owner stays dormant and validation accepts it
	// (R8B §2.8 permanent rows). The genuine contradiction — the owner
	// desired=false while a sibling stays desired — needs a second role and
	// is covered by TestValidateStartupDesiredPolicyAllOffKeepsOwnerDormant.
	desired.Roles["primary"] = false
	if err := manager.ValidateStartupDesiredPolicy(desired); err != nil {
		t.Fatalf("explicit all-off keeps the configured owner dormant: %v", err)
	}

	// A nonexistent active profile falls back to default (same fallback as
	// RestoreDesiredState). The bypass owner primary IS in the default
	// profile, so the fallback validation succeeds.
	desired.Roles["primary"] = true
	desired.ActiveProfile = "nonexistent"
	if err := manager.ValidateStartupDesiredPolicy(desired); err != nil {
		t.Fatalf("nonexistent profile falls back to default and validates: %v", err)
	}
}

// R8B §2.8: a desired=true role outside the resolved active profile is
// rejected as stale persisted state.
func TestValidateStartupDesiredPolicyRejectsOutsideProfile(t *testing.T) {
	manager, _ := transactionManager(t)
	if err := manager.SetRuntimePaths(RuntimePaths{
		BypassConfig: filepath.Join(t.TempDir(), "bypass.conf"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.loadRuntimePolicySources(); err != nil {
		t.Fatal(err)
	}
	// desired.json has "ghost" desired=true, but the default profile only
	// contains the loaded roles. "ghost" is not a loaded role.
	desired := PersistedDesiredState{
		ActiveProfile: "default",
		Roles:         map[string]bool{"ghost": true},
	}
	if err := manager.ValidateStartupDesiredPolicy(desired); err == nil {
		t.Fatal("a desired=true role outside the active profile must be rejected")
	}
}

func TestValidateStartupDesiredPolicyRejectsZonelessManagedBypassOwner(t *testing.T) {
	for _, managed := range []bool{false, true} {
		name := "local"
		if managed {
			name = "managed"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			rolePath := writeConfigWithZone(t, dir, "one", "openconnect", "")
			manager, err := NewManager([]string{rolePath}, &fakeLauncher{}, "")
			if err != nil {
				t.Fatal(err)
			}
			manager.monitorCancel()
			t.Cleanup(func() { _ = manager.Close() })

			bypassPath := filepath.Join(dir, "leshy", "bypass.conf")
			if err := manager.SetRuntimePaths(RuntimePaths{
				BypassConfig: bypassPath,
				RoutingDir:   filepath.Join(dir, "leshy", "domains"),
			}); err != nil {
				t.Fatal(err)
			}
			if managed {
				manager.SetStateDir(filepath.Join(dir, "state"))
				activateManagedRoleForTest(manager, "one")
			}
			if err := os.MkdirAll(filepath.Dir(bypassPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bypassPath, []byte("one\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := manager.loadRuntimePolicySources(); err != nil {
				t.Fatal(err)
			}

			err = manager.ValidateStartupDesiredPolicy(PersistedDesiredState{
				ActiveProfile: "default",
				Roles:         map[string]bool{"one": true},
			})
			if managed {
				if err == nil || !strings.Contains(err.Error(), "no leshy_zone") {
					t.Fatalf("managed startup validation error = %v, want missing-zone rejection", err)
				}
			} else if err != nil {
				t.Fatalf("local mode should preserve zone-less bypass compatibility: %v", err)
			}
		})
	}
}
