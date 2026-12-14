package control

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/lockfile"
)

func transactionManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "openconnect")}, &fakeLauncher{}, "")
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	manager.monitorCancel()
	t.Cleanup(func() { _ = manager.Close() })
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager.SetStateDir(stateDir)
	// These tests isolate the managed-mode file transaction. The synthetic
	// selected-route manager starts with an empty registry, so mark that empty
	// ownership snapshot proven as a real startup restore would.
	manager.selectedRoutes.SetRouteAuthorityReady()
	manager.writerLockPath = filepath.Join(dir, "leshy-writer.lock")
	manager.leshyConfigPath = filepath.Join(dir, "leshy", "config.toml")
	manager.routingDir = filepath.Join(dir, "leshy", "domains")
	manager.bypassConfigPath = filepath.Join(dir, "leshy", "bypass.json")
	return manager, stateDir
}

func testCapabilities() []string {
	return []string{"af_unix_control", "managed_selected_routes_latest", "managed_selected_routes_v2", "privileged_control_auth_v1"}
}

func TestEnableManagedLeshyWritesTheWholeTransaction(t *testing.T) {
	manager, stateDir := transactionManager(t)
	if status := manager.ManagedLeshyMode(); status.Mode != string(ManagedLeshyLocal) {
		t.Fatalf("fresh install must be local: %#v", status)
	}
	status, err := manager.EnableManagedLeshy("/run/kikimora/core.sock", "", testCapabilities())
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if status.Mode != string(ManagedLeshyManaged) || status.Generation != 1 {
		t.Fatalf("status after enable: %#v", status)
	}
	if status.ActivationIDFingerprint == "" {
		t.Fatal("the status must expose the activation fingerprint")
	}

	marker, found, err := readManagedMarker(filepath.Join(manager.configDir, "leshy-managed.json"))
	if err != nil || !found {
		t.Fatalf("marker: found=%v err=%v", found, err)
	}
	if marker.Schema != 2 || marker.ModeGeneration != 1 || len(marker.ActivationID) != 32 {
		t.Fatalf("marker content: %#v", marker)
	}
	if fingerprint := activationIDFingerprint(marker.ActivationID); fingerprint != status.ActivationIDFingerprint {
		t.Fatalf("fingerprint mismatch: %q vs %q", fingerprint, status.ActivationIDFingerprint)
	}

	data, err := os.ReadFile(manager.leshyConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		`routing_backend = "kikimora"`,
		`kikimora_socket = "/run/kikimora/core.sock"`,
		"kikimora_auth_file = " + strconv.Quote(PrivilegedAuthKeyPath(stateDir)),
		`kikimora_activation_id = "` + marker.ActivationID + `"`,
		"kikimora_mode_generation = 1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("generated managed config misses %q:\n%s", want, text)
		}
	}
	if _, found, err := ReadTransitionJournal(stateDir); err != nil || found {
		t.Fatalf("journal must be removed after a complete enable: found=%v err=%v", found, err)
	}
	if generation, err := ReadCommittedModeGeneration(stateDir); err != nil || generation != 1 {
		t.Fatalf("committed generation: %d err=%v", generation, err)
	}

	// The second transition proves the lock was released and the generation
	// advanced.
	status, err = manager.DisableManagedLeshy("")
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if status.Mode != string(ManagedLeshyLocal) || status.Generation != 2 {
		t.Fatalf("status after disable: %#v", status)
	}
	manager.mu.Lock()
	committed := manager.startupCommitted
	manager.mu.Unlock()
	if committed.Managed || committed.Generation != 2 || committed.Marker != nil {
		t.Fatalf("live disable did not publish its committed descriptor: %+v", committed)
	}
	if _, err := os.Stat(filepath.Join(manager.configDir, "leshy-managed.json")); !os.IsNotExist(err) {
		t.Fatal("the marker must be gone after disable")
	}
	data, err = os.ReadFile(manager.leshyConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"routing_backend", "kikimora_socket", "kikimora_auth_file", "kikimora_activation_id", "kikimora_mode_generation"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("local config still carries %q:\n%s", forbidden, data)
		}
	}
}

func TestManagedRoleAddUsesModeCommittedByLiveEnable(t *testing.T) {
	manager, stateDir := transactionManager(t)
	manager.SetLeshyReloadHook(func(context.Context) error { return nil })

	if _, err := manager.EnableManagedLeshy("/run/kikimora/core.sock", "", testCapabilities()); err != nil {
		t.Fatalf("enable managed mode: %v", err)
	}
	manager.mu.Lock()
	committed := manager.startupCommitted
	manager.mu.Unlock()
	if !committed.Managed || committed.Generation != 1 || committed.Marker == nil {
		t.Fatalf("live enable did not publish its committed descriptor: %+v", committed)
	}

	candidatePath := writeConfigWithZone(t, t.TempDir(), "candidate", "amneziawg2", "candidate-zone")
	candidate, err := config.Load(candidatePath)
	if err != nil {
		t.Fatal(err)
	}
	candidate.EndpointPolicy.RulePriority = 1000

	manager.policyMu.Lock()
	name, err := manager.addRoleConfigLive(context.Background(), candidate, nil)
	manager.policyMu.Unlock()
	if err != nil {
		t.Fatalf("add role after live managed-mode enable: %v", err)
	}
	if name != "candidate" {
		t.Fatalf("staged role name = %q, want candidate", name)
	}
	if _, loaded := manager.roles[name]; loaded {
		t.Fatal("role added after live enable was enrolled before Core restart")
	}
	if _, err := os.Stat(filepath.Join(manager.configDir, name+".toml")); !os.IsNotExist(err) {
		t.Fatalf("role added after live enable appeared in the active config set: %v", err)
	}
	if _, err := os.Stat(managedRoleStagePath(stateDir, name)); err != nil {
		t.Fatalf("staged role TOML missing: %v", err)
	}
	lifecycle, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(lifecycle.Adds) != 1 || lifecycle.Adds[0].Role != name {
		t.Fatalf("managed lifecycle adds = %+v, want candidate", lifecycle.Adds)
	}
}

func TestEnableManagedLeshyRequiresEveryCapability(t *testing.T) {
	manager, _ := transactionManager(t)
	_, err := manager.EnableManagedLeshy("/run/kikimora/core.sock", "", []string{"af_unix_control", "managed_selected_routes_v1"})
	if err == nil {
		t.Fatal("a v1-only Leshy must be rejected")
	}
	if !strings.Contains(err.Error(), "managed_selected_routes_v2") {
		t.Fatalf("the error must name the missing capability: %v", err)
	}
	if status := manager.ManagedLeshyMode(); status.Mode != string(ManagedLeshyLocal) {
		t.Fatalf("a rejected activation must not change the mode: %#v", status)
	}
}

func TestModeTransactionRefusesABusyWriterLock(t *testing.T) {
	manager, stateDir := transactionManager(t)
	lock, err := lockfile.Acquire(manager.writerLockPath)
	if err != nil {
		t.Fatalf("hold the writer lock: %v", err)
	}
	defer lock.Close()

	_, err = manager.EnableManagedLeshy("/run/kikimora/core.sock", "", testCapabilities())
	if err == nil {
		t.Fatal("a busy writer lock must refuse the transaction")
	}
	if !strings.Contains(err.Error(), "busy") {
		t.Fatalf("the error must say the lock is busy: %v", err)
	}
	if _, found, _ := ReadTransitionJournal(stateDir); found {
		t.Fatal("a refused transaction must not leave a journal")
	}
	if _, err := os.Stat(filepath.Join(manager.configDir, "leshy-managed.json")); !os.IsNotExist(err) {
		t.Fatal("a refused transaction must not write the marker")
	}
}

func TestModeTransactionRefusesAStaleJournal(t *testing.T) {
	manager, stateDir := transactionManager(t)
	transition, err := NewManagedLeshyTransition(ManagedLeshyLocal, ManagedLeshyManaged,
		"/run/kikimora/core.sock", "", "0123456789abcdef0123456789abcdef", 0,
		[]string{"primary"}, strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteTransitionJournal(stateDir, *transition); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.EnableManagedLeshy("/run/kikimora/core.sock", "", testCapabilities()); err == nil {
		t.Fatal("an existing journal must refuse a new transition")
	}
}

func TestModeTransactionRefusesAForeignAuthFile(t *testing.T) {
	manager, _ := transactionManager(t)
	_, err := manager.EnableManagedLeshy("/run/kikimora/core.sock", "/tmp/other.key", testCapabilities())
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a foreign auth file must be rejected: %v", err)
	}
}

func TestManagedModeAPIRejectsAWrongCredential(t *testing.T) {
	manager, _ := transactionManager(t)
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	manager.SetPrivilegedAuth(key)
	wrong := hex.EncodeToString(make([]byte, 32))

	response := manager.Handle(context.Background(), Request{
		Version:        APIVersion,
		Method:         "EnableManagedLeshy",
		Socket:         "/run/kikimora/core.sock",
		Capabilities:   testCapabilities(),
		PrivilegedAuth: wrong,
	})
	if response.OK {
		t.Fatal("a wrong credential must be denied")
	}
	if status := manager.ManagedLeshyMode(); status.Mode != string(ManagedLeshyLocal) {
		t.Fatalf("a denied request must not change the mode: %#v", status)
	}
}

func TestManagedModeAPIEnablesThroughTheTransaction(t *testing.T) {
	manager, _ := transactionManager(t)
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	manager.SetPrivilegedAuth(key)
	token := hex.EncodeToString(key)

	response := manager.Handle(context.Background(), Request{
		Version:        APIVersion,
		Method:         "EnableManagedLeshy",
		Socket:         "/run/kikimora/core.sock",
		Capabilities:   testCapabilities(),
		PrivilegedAuth: token,
	})
	if !response.OK {
		t.Fatalf("enable through the API: %s", response.Error)
	}
	if response.ManagedMode == nil || response.ManagedMode.Mode != string(ManagedLeshyManaged) {
		t.Fatalf("response status: %#v", response.ManagedMode)
	}

	statusResponse := manager.Handle(context.Background(), Request{
		Version:        APIVersion,
		Method:         "GetManagedLeshyMode",
		PrivilegedAuth: token,
	})
	if !statusResponse.OK || statusResponse.ManagedMode == nil {
		t.Fatalf("status through the API: %s", statusResponse.Error)
	}
	if statusResponse.ManagedMode.Generation != 1 {
		t.Fatalf("committed generation: %#v", statusResponse.ManagedMode)
	}

	disableResponse := manager.Handle(context.Background(), Request{
		Version:        APIVersion,
		Method:         "DisableManagedLeshy",
		PrivilegedAuth: token,
	})
	if !disableResponse.OK {
		t.Fatalf("disable through the API: %s", disableResponse.Error)
	}
	if disableResponse.ManagedMode == nil || disableResponse.ManagedMode.Mode != string(ManagedLeshyLocal) {
		t.Fatalf("disable status: %#v", disableResponse.ManagedMode)
	}
}

func TestRecoverManagedModeTransitionRollsForward(t *testing.T) {
	manager, stateDir := transactionManager(t)
	// A crash after `prepared`: the config/marker/generation were never
	// written, but the journal names the target.
	from, err := ReadCommittedModeGeneration(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	to := from + 1
	activationID := "0123456789abcdef0123456789abcdef"
	server, err := manager.buildLeshyServer(manager.leshyConfigPath, "/run/kikimora/core.sock", activationID, to)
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
		"/run/kikimora/core.sock", "", activationID, from, mustManagedZoneNames(t, manager), mustConfigDigestV2(t, rendered))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteTransitionJournal(stateDir, *transition); err != nil {
		t.Fatal(err)
	}

	recovered, err := manager.RecoverManagedModeTransition()
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if !recovered {
		t.Fatal("a pending journal must report a recovery")
	}
	marker, found, err := readManagedMarker(filepath.Join(manager.configDir, "leshy-managed.json"))
	if err != nil || !found {
		t.Fatalf("marker after recovery: found=%v err=%v", found, err)
	}
	if marker.ActivationID != activationID || marker.ModeGeneration != to {
		t.Fatalf("marker after recovery: %#v", marker)
	}
	if generation, err := ReadCommittedModeGeneration(stateDir); err != nil || generation != to {
		t.Fatalf("generation after recovery: %d err=%v", generation, err)
	}
	if _, found, _ := ReadTransitionJournal(stateDir); found {
		t.Fatal("the journal must be removed after a successful roll-forward")
	}
	data, err := os.ReadFile(manager.leshyConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(rendered) {
		t.Fatal("the recovered config must equal the journaled bytes")
	}
}

func TestRecoverManagedModeTransitionVerifiesACommittedTarget(t *testing.T) {
	manager, stateDir := transactionManager(t)
	if _, err := manager.EnableManagedLeshy("/run/kikimora/core.sock", "", testCapabilities()); err != nil {
		t.Fatal(err)
	}
	// A crash after the generation commit but before the journal removal: the
	// durable state already matches the target.
	generation, err := ReadCommittedModeGeneration(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(manager.leshyConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	marker, _, err := readManagedMarker(filepath.Join(manager.configDir, "leshy-managed.json"))
	if err != nil {
		t.Fatal(err)
	}
	transition, err := NewManagedLeshyTransition(ManagedLeshyLocal, ManagedLeshyManaged,
		marker.Socket, "", marker.ActivationID, generation-1, marker.ManagedZones, mustConfigDigestV2(t, data))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteTransitionJournal(stateDir, *transition); err != nil {
		t.Fatal(err)
	}
	recovered, err := manager.RecoverManagedModeTransition()
	if err != nil {
		t.Fatalf("verify-and-clean: %v", err)
	}
	if !recovered {
		t.Fatal("a pending journal must report a recovery")
	}
	if _, found, _ := ReadTransitionJournal(stateDir); found {
		t.Fatal("the journal must be removed after verification")
	}
}

func TestRecoverManagedModeTransitionFailsClosedOnAStaleJournal(t *testing.T) {
	manager, stateDir := transactionManager(t)
	if err := WriteCommittedModeGeneration(stateDir, 5); err != nil {
		t.Fatal(err)
	}
	transition, err := NewManagedLeshyTransition(ManagedLeshyLocal, ManagedLeshyManaged,
		"/run/kikimora/core.sock", "", "0123456789abcdef0123456789abcdef", 0,
		[]string{"primary"}, strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteTransitionJournal(stateDir, *transition); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RecoverManagedModeTransition(); err == nil {
		t.Fatal("a journal that matches neither generation must fail closed")
	}
}

func TestBeginStartupModeTransitionRecoveryAcceptsJournaledMarkerBoundary(t *testing.T) {
	cases := []struct {
		name          string
		from          ManagedLeshyMode
		to            ManagedLeshyMode
		phase         ManagedLeshyTransitionPhase
		physicalTo    bool
		wantManaged   bool
		wantMarkerGen uint64
	}{
		{name: "enable config-written source marker", from: ManagedLeshyLocal, to: ManagedLeshyManaged, phase: ManagedTransitionConfigWritten},
		{name: "enable after marker operation", from: ManagedLeshyLocal, to: ManagedLeshyManaged, phase: ManagedTransitionConfigWritten, physicalTo: true},
		{name: "enable after marker-written", from: ManagedLeshyLocal, to: ManagedLeshyManaged, phase: ManagedTransitionMarkerWritten, physicalTo: true},
		{name: "disable config-written source marker", from: ManagedLeshyManaged, to: ManagedLeshyLocal, phase: ManagedTransitionConfigWritten, wantManaged: true, wantMarkerGen: 1},
		{name: "disable after marker operation", from: ManagedLeshyManaged, to: ManagedLeshyLocal, phase: ManagedTransitionConfigWritten, physicalTo: true, wantManaged: true, wantMarkerGen: 1},
		{name: "disable after marker-written", from: ManagedLeshyManaged, to: ManagedLeshyLocal, phase: ManagedTransitionMarkerWritten, physicalTo: true, wantManaged: true, wantMarkerGen: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manager, _, transition := startupModeTransitionFixture(t, tc.from, tc.to, tc.phase)
			if tc.physicalTo {
				if tc.to == ManagedLeshyManaged {
					if err := manager.writeManagedMarker(transition.Socket, transition.Zones, transition.ToActivationID, transition.ToGeneration); err != nil {
						t.Fatalf("write target marker: %v", err)
					}
				} else if err := manager.clearManagedMarker(); err != nil {
					t.Fatalf("clear target marker: %v", err)
				}
			}

			current, found, err := manager.beginStartupModeTransitionRecovery()
			if err != nil {
				t.Fatalf("begin startup recovery: %v", err)
			}
			if !found || current.Generation != transition.FromGeneration || current.Managed != tc.wantManaged {
				t.Fatalf("source state: found=%v state=%#v", found, current)
			}
			if tc.wantManaged {
				if current.Marker == nil || current.Marker.ActivationID != transition.FromActivationID || current.Marker.ModeGeneration != tc.wantMarkerGen {
					t.Fatalf("reconstructed source marker: %#v", current.Marker)
				}
			} else if current.Marker != nil {
				t.Fatalf("local source must not publish the physical target marker: %#v", current.Marker)
			}
		})
	}
}

func TestBeginStartupModeTransitionRecoveryRejectsForeignOrReversedMarker(t *testing.T) {
	t.Run("foreign activation", func(t *testing.T) {
		manager, stateDir, transition := startupModeTransitionFixture(t, ManagedLeshyLocal, ManagedLeshyManaged, ManagedTransitionConfigWritten)
		if err := manager.writeManagedMarker(transition.Socket, transition.Zones, "33333333333333333333333333333333", transition.ToGeneration); err != nil {
			t.Fatalf("write foreign marker: %v", err)
		}
		if _, found, err := manager.beginStartupModeTransitionRecovery(); err == nil || found {
			t.Fatalf("foreign marker must fail closed: found=%v err=%v", found, err)
		}
		if _, found, err := ReadTransitionJournal(stateDir); err != nil || !found {
			t.Fatalf("failed recovery must retain its journal: found=%v err=%v", found, err)
		}
	})

	t.Run("target marker before marker phase", func(t *testing.T) {
		manager, _, transition := startupModeTransitionFixture(t, ManagedLeshyLocal, ManagedLeshyManaged, ManagedTransitionPrepared)
		if err := manager.writeManagedMarker(transition.Socket, transition.Zones, transition.ToActivationID, transition.ToGeneration); err != nil {
			t.Fatalf("write target marker: %v", err)
		}
		if _, found, err := manager.beginStartupModeTransitionRecovery(); err == nil || found {
			t.Fatalf("prepared journal must reject a target marker: found=%v err=%v", found, err)
		}
	})

	t.Run("committed counter with source marker", func(t *testing.T) {
		manager, stateDir, transition := startupModeTransitionFixture(t, ManagedLeshyManaged, ManagedLeshyLocal, ManagedTransitionMarkerWritten)
		if err := WriteCommittedModeGeneration(stateDir, transition.ToGeneration); err != nil {
			t.Fatalf("commit target counter: %v", err)
		}
		if _, found, err := manager.beginStartupModeTransitionRecovery(); err == nil || found {
			t.Fatalf("committed target must reject the source marker: found=%v err=%v", found, err)
		}
		if _, found, err := ReadTransitionJournal(stateDir); err != nil || !found {
			t.Fatalf("failed recovery must retain its journal: found=%v err=%v", found, err)
		}
	})
}

func startupModeTransitionFixture(
	t *testing.T,
	from, to ManagedLeshyMode,
	phase ManagedLeshyTransitionPhase,
) (*Manager, string, *ManagedLeshyTransition) {
	t.Helper()
	manager, stateDir := transactionManager(t)
	fromGeneration := uint64(0)
	fromActivationID := ""
	toActivationID := "22222222222222222222222222222222"
	zones := []string{"primary"}
	if from == ManagedLeshyManaged {
		fromGeneration = 1
		fromActivationID = "11111111111111111111111111111111"
		if err := manager.writeManagedMarker("/run/kikimora/core.sock", zones, fromActivationID, fromGeneration); err != nil {
			t.Fatalf("write source marker: %v", err)
		}
	}
	if to == ManagedLeshyLocal {
		toActivationID = ""
	}
	if err := WriteCommittedModeGeneration(stateDir, fromGeneration); err != nil {
		t.Fatalf("write source generation: %v", err)
	}
	transition, err := NewManagedLeshyTransition(from, to, "/run/kikimora/core.sock",
		fromActivationID, toActivationID, fromGeneration, zones, strings.Repeat("a", 64))
	if err != nil {
		t.Fatalf("create transition: %v", err)
	}
	transition.Phase = phase
	if err := WriteTransitionJournal(stateDir, *transition); err != nil {
		t.Fatalf("write transition journal: %v", err)
	}
	return manager, stateDir, transition
}

func TestVerifyConfigDigestDetectsDrift(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nlisten_address = \"127.0.0.1:53053\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	matching := mustConfigDigestV2(t, []byte("[server]\nlisten_address = \"127.0.0.1:53053\"\n"))
	if err := verifyConfigDigest(path, matching); err != nil {
		t.Fatalf("matching digest: %v", err)
	}
	drifting := mustConfigDigestV2(t, []byte("[server]\nlisten_address = \"127.0.0.1:53054\"\n"))
	if err := verifyConfigDigest(path, drifting); err == nil {
		t.Fatal("a drifting file must fail the digest proof")
	}
	if err := verifyConfigDigest(filepath.Join(dir, "missing.toml"), "x"); err == nil {
		t.Fatal("a missing file must fail the digest proof")
	}
	_ = errors.New
}
