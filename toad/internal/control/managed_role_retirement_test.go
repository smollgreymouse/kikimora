package control

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
)

func TestProveManagedRoleResourcesCleanRejectsLiveResources(t *testing.T) {
	t.Run("missing role", func(t *testing.T) {
		manager := &Manager{roles: map[string]*role{}}
		if err := manager.proveManagedRoleResourcesClean("primary"); err == nil || !strings.Contains(err.Error(), "disappeared") {
			t.Fatalf("proof error = %v, want disappeared role", err)
		}
	})

	t.Run("desired role", func(t *testing.T) {
		manager := &Manager{roles: map[string]*role{"primary": {enabled: true}}}
		if err := manager.proveManagedRoleResourcesClean("primary"); err == nil || !strings.Contains(err.Error(), "live process or desired state") {
			t.Fatalf("proof error = %v, want live role rejection", err)
		}
	})

	t.Run("live process", func(t *testing.T) {
		manager := &Manager{roles: map[string]*role{"primary": {
			process: &fakeProcess{done: make(chan error, 1)},
		}}}
		if err := manager.proveManagedRoleResourcesClean("primary"); err == nil || !strings.Contains(err.Error(), "live process or desired state") {
			t.Fatalf("proof error = %v, want live process rejection", err)
		}
	})

	t.Run("missing selected-route manager", func(t *testing.T) {
		manager := &Manager{roles: map[string]*role{"primary": {}}}
		if err := manager.proveManagedRoleResourcesClean("primary"); err == nil || !strings.Contains(err.Error(), "selected-route manager is unavailable") {
			t.Fatalf("proof error = %v, want missing selected-route manager", err)
		}
	})

	t.Run("registered selected route", func(t *testing.T) {
		fake := newSelectedRoutesFake()
		selected := newTestSelectedManager(t, readyRuntime("primary", true, false), fake)
		if _, err := selected.Ensure(context.Background(), LeshyRouteIntent{
			Zone: "primary", Prefix: "203.0.113.10/32", Source: LeshyRouteDNS,
		}); err != nil {
			t.Fatalf("register selected route: %v", err)
		}
		manager := &Manager{
			roles:          map[string]*role{"primary": {}},
			selectedRoutes: selected,
		}
		if err := manager.proveManagedRoleResourcesClean("primary"); err == nil || !strings.Contains(err.Error(), "still owns 1 selected routes or parks") {
			t.Fatalf("proof error = %v, want residual route rejection", err)
		}
	})
}

const (
	managedRetirementCrashRootEnv  = "KIKIMORA_TEST_MANAGED_RETIREMENT_ROOT"
	managedRetirementCrashStageEnv = "KIKIMORA_TEST_MANAGED_RETIREMENT_STAGE"
	managedRetirementCrashExit     = 73
)

type managedRetirementCrashFixture struct {
	root                 string
	configDir            string
	stateDir             string
	runtimeDir           string
	routingDir           string
	secretsDir           string
	keepPath             string
	retiringPath         string
	keepPasswordPath     string
	retiringPasswordPath string
	retiringTokenPath    string
	resourceLedgerPath   string
}

func prepareManagedRetirementCrashFixture(t *testing.T, root string) managedRetirementCrashFixture {
	t.Helper()
	fixture := managedRetirementCrashFixture{
		root:       root,
		configDir:  filepath.Join(root, "config"),
		stateDir:   filepath.Join(root, "state"),
		runtimeDir: filepath.Join(root, "runtime"),
	}
	fixture.routingDir = filepath.Join(fixture.runtimeDir, "routing")
	fixture.secretsDir = filepath.Join(fixture.runtimeDir, "secrets")
	fixture.resourceLedgerPath = filepath.Join(fixture.runtimeDir, "resource-ledger.txt")
	for _, dir := range []string{fixture.configDir, fixture.stateDir, fixture.routingDir, fixture.secretsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("create fixture directory %s: %v", dir, err)
		}
	}
	fixture.keepPath = writeConfigWithZone(t, fixture.configDir, "keep", "amneziawg2", "keep-zone")
	fixture.retiringPath = writeConfigWithZone(t, fixture.configDir, "retiring", "amneziawg2", "retiring-zone")
	writeConfigEndpointRulePriority(t, fixture.keepPath, 60)
	writeConfigEndpointRulePriority(t, fixture.retiringPath, 61)
	writeLifecycleTestMarker(t, fixture.configDir, "keep-zone", "retiring-zone")
	stageAuthKey(t, fixture.stateDir)
	if err := WriteCommittedModeGeneration(fixture.stateDir, 1); err != nil {
		t.Fatalf("write committed mode generation: %v", err)
	}
	for role, content := range map[string]string{
		"keep":     "keep.example\n",
		"retiring": "retiring.example\n",
	} {
		if err := os.WriteFile(filepath.Join(fixture.routingDir, role+".txt"), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s routing list: %v", role, err)
		}
	}
	if _, err := config.WriteRoleIPv6Setting(fixture.routingDir, "keep", true); err != nil {
		t.Fatalf("write keep IPv6 setting: %v", err)
	}
	if _, err := config.WriteRoleIPv6Setting(fixture.routingDir, "retiring", false); err != nil {
		t.Fatalf("write retiring IPv6 setting: %v", err)
	}
	var err error
	fixture.keepPasswordPath, _, err = config.WriteRoleSecret(fixture.secretsDir, "keep", config.SecretPassword, "keep-test-password")
	if err != nil {
		t.Fatalf("write keep password: %v", err)
	}
	fixture.retiringPasswordPath, _, err = config.WriteRoleSecret(fixture.secretsDir, "retiring", config.SecretPassword, "retiring-test-password")
	if err != nil {
		t.Fatalf("write retiring password: %v", err)
	}
	fixture.retiringTokenPath, _, err = config.WriteRoleSecret(fixture.secretsDir, "retiring", config.SecretToken, "retiring-test-token")
	if err != nil {
		t.Fatalf("write retiring token: %v", err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(fixture.stateDir, "desired.json")}
	if err := store.Save(context.Background(), PersistedDesiredState{
		Schema:        DesiredStateSchema,
		ActiveProfile: "default",
		Roles:         map[string]bool{"keep": true, "retiring": true},
	}); err != nil {
		t.Fatalf("write initial desired state: %v", err)
	}
	if err := os.WriteFile(fixture.resourceLedgerPath, []byte(
		"retiring:route:203.0.113.10/32\nretiring:park:203.0.113.10/32\n"+
			"retiring:route:2001:db8::10/128\nretiring:park:2001:db8::10/128\n"+
			"foreign:route:198.51.100.10/32\nforeign:park:198.51.100.10/32\n"+
			"foreign:route:2001:db8::20/128\nforeign:park:2001:db8::20/128\n"), 0o600); err != nil {
		t.Fatalf("write fake resource ledger: %v", err)
	}
	return fixture
}

func writeConfigEndpointRulePriority(t *testing.T, path string, priority int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read role config %s: %v", path, err)
	}
	data = append(data, []byte("\n[endpoint_policy]\nrule_priority = "+strconv.Itoa(priority)+"\n")...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write role endpoint priority in %s: %v", path, err)
	}
}

type managedRetirementCrashDriver struct {
	releaseRecordingDriver
	ledgerPath string
	crash      func()
}

type managedRetirementStartupObserver struct {
	manager         *Manager
	binaryPath      string
	configPath      string
	mutation        string
	serviceRead     int
	jobRead         int
	consumed        int
	activeID        string
	barrierChecking bool
	barrierReady    bool
	barrierCalls    int
}

func (o *managedRetirementStartupObserver) ReadServiceIdentity() (StartupLeshyServiceIdentity, error) {
	o.serviceRead++
	identity := StartupLeshyServiceIdentity{
		Type: "exec", ControlGroup: "/system.slice/leshy.service",
		BinaryPath: o.binaryPath, ConfigPath: o.configPath,
		ExecStartArgs: []string{o.binaryPath, o.configPath},
	}
	if o.consumed != 0 {
		identity.ActiveState = "active"
		identity.InvocationID = o.activeID
		identity.MainPID = 4242
		if o.mutation == "invocation" {
			identity.InvocationID = "22222222222222222222222222222222"
		}
		return identity, nil
	}
	if o.barrierReady {
		identity.ActiveState = "activating"
		identity.InvocationID = "11111111111111111111111111111111"
		identity.ControlPID = 5151
		return identity, nil
	}
	identity.ActiveState = "inactive"
	return identity, nil
}

func (o *managedRetirementStartupObserver) ReadUnitJob() (id, jobType string, active bool, err error) {
	o.jobRead++
	if o.consumed != 0 {
		return "", "", false, nil
	}
	if o.mutation == "job" && o.jobRead >= 3 {
		return "54", "start", true, nil
	}
	if o.jobRead >= 3 && !o.barrierReady && !o.barrierChecking {
		o.barrierChecking = true
		o.barrierCalls++
		ready, barrierErr := o.manager.coreStartupBarrierReady()
		o.barrierChecking = false
		if barrierErr != nil {
			return "", "", false, barrierErr
		}
		o.barrierReady = ready
	}
	if o.barrierChecking {
		return "53", "start", false, nil
	}
	return "53", "start", o.barrierReady, nil
}

func (o *managedRetirementStartupObserver) ReadProcessIdentity(pid int) (StartupLeshyProcessIdentity, error) {
	return StartupLeshyProcessIdentity{
		PID: pid, StartTimeTicks: 9876, Cgroup: "0::/system.slice/leshy.service\n",
	}, nil
}

func (o *managedRetirementStartupObserver) ConsumeStartupPermit(
	peer StartupLeshyPeerIdentity,
	authorize func(invocationID, jobID string) (bool, error),
) error {
	peer.PID = 5151
	peer.UID = 0
	peer.StartTimeTicks = 123
	peer.Cgroup = "0::/system.slice/leshy.service\n"
	peer.Command = []string{"/usr/libexec/leshy", "wait-leshy-startup", "--socket", "test.sock"}
	if err := ValidateStartupLeshyPeerIdentity(peer); err != nil {
		return err
	}
	if o.mutation == "operation" {
		o.manager.leshyStartupMu.Lock()
		if permit := o.manager.leshyReloadPermit; permit != nil && len(permit.retirementRecords) != 0 {
			permit.retirementRecords[0].OperationID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		}
		o.manager.leshyStartupMu.Unlock()
	}
	if o.mutation == "digest" {
		configBytes, err := os.ReadFile(o.configPath)
		if err != nil {
			return err
		}
		configBytes = append(configBytes, []byte("\n# substituted but valid TOML\n")...)
		if err := os.WriteFile(o.configPath, configBytes, 0o600); err != nil {
			return err
		}
	}
	ready, err := authorize(peer.InvocationID, peer.JobID)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("the exact queued start job did not consume the retirement permit")
	}
	o.activeID = peer.InvocationID
	o.consumed++
	return nil
}

func finalizeManagedRoleRetirementWithObserver(
	t *testing.T,
	manager *Manager,
	fixture managedRetirementCrashFixture,
	mutation string,
) (*managedRetirementStartupObserver, error) {
	t.Helper()
	binaryPath := filepath.Join(fixture.runtimeDir, "leshy-test-binary")
	if err := os.WriteFile(binaryPath, []byte("leshy test binary identity\n"), 0o700); err != nil {
		t.Fatalf("write fake Leshy binary: %v", err)
	}
	observer := &managedRetirementStartupObserver{
		manager: manager, binaryPath: binaryPath, configPath: manager.leshyConfigFile(), mutation: mutation,
	}
	manager.SetLeshyReloadHook(nil)
	manager.SetStartupLeshyObserver(observer)
	return observer, manager.FinalizeManagedRoleRetirements(context.Background())
}

func (d *managedRetirementCrashDriver) ReleaseResources(_ context.Context, role string) error {
	if role != "retiring" {
		return nil
	}
	data, err := os.ReadFile(d.ledgerPath)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	kept := make([]string, 0, len(lines))
	removedOne := false
	for _, line := range lines {
		if strings.HasPrefix(line, "retiring:") {
			if d.crash != nil && !removedOne {
				removedOne = true
				continue
			}
			if d.crash != nil {
				kept = append(kept, line)
			}
			continue
		}
		kept = append(kept, line)
	}
	if err := os.WriteFile(d.ledgerPath, []byte(strings.Join(kept, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	if d.crash != nil && removedOne {
		d.crash()
	}
	return nil
}

func openManagedRetirementCrashManager(t *testing.T, fixture managedRetirementCrashFixture, paths []string, reload func(context.Context) error, driver core.RecoveryDriver) (*Manager, *fakeLauncher) {
	t.Helper()
	launcher := &fakeLauncher{}
	manager, err := NewManagerWithConfigDir(fixture.configDir, paths, launcher, "", "", "")
	if err != nil {
		t.Fatalf("new deferred managed manager: %v", err)
	}
	manager.monitorCancel()
	if err := manager.SetRuntimePaths(RuntimePaths{
		LeshyConfig:      filepath.Join(fixture.runtimeDir, "leshy.toml"),
		RoutingDir:       fixture.routingDir,
		BypassConfig:     filepath.Join(fixture.runtimeDir, "bypass.conf"),
		LeshyPublication: filepath.Join(fixture.runtimeDir, "published"),
		RoleStateRoot:    filepath.Join(fixture.runtimeDir, "role-state"),
		SecretsDir:       fixture.secretsDir,
	}); err != nil {
		t.Fatalf("set hermetic runtime paths: %v", err)
	}
	manager.SetDesiredStateStore(FileDesiredStateStore{Path: filepath.Join(fixture.stateDir, "desired.json")})
	manager.SetLeshyReloadHook(reload)
	manager.SetRecoveryDriver(driver)
	state, err := manager.StartupManagedAuthority(fixture.stateDir)
	if err != nil {
		t.Fatalf("startup managed authority: %v", err)
	}
	if !state.Managed || state.Marker == nil {
		t.Fatalf("startup state = %#v, want committed managed marker", state)
	}
	return manager, launcher
}

func TestManagedRoleRetirementCrashRestartMatrix(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("crash/restart acceptance matrix requires Linux systemd startup gates")
	}
	if root := os.Getenv(managedRetirementCrashRootEnv); root != "" {
		stage := os.Getenv(managedRetirementCrashStageEnv)
		fixture := managedRetirementCrashFixture{
			root: root, configDir: filepath.Join(root, "config"), stateDir: filepath.Join(root, "state"),
			runtimeDir: filepath.Join(root, "runtime"),
		}
		fixture.routingDir = filepath.Join(fixture.runtimeDir, "routing")
		fixture.secretsDir = filepath.Join(fixture.runtimeDir, "secrets")
		fixture.resourceLedgerPath = filepath.Join(fixture.runtimeDir, "resource-ledger.txt")
		var releaseCrash func()
		if stage == "during_teardown" {
			releaseCrash = func() { os.Exit(managedRetirementCrashExit) }
		}
		manager, _ := openManagedRetirementCrashManager(t, fixture, []string{
			filepath.Join(fixture.configDir, "keep.toml"), filepath.Join(fixture.configDir, "retiring.toml"),
		}, func(context.Context) error { return nil }, &managedRetirementCrashDriver{
			ledgerPath: fixture.resourceLedgerPath,
			crash:      releaseCrash,
		})
		manager.mu.Lock()
		manager.managedRoleRetirementStageHook = func(observed string) {
			if observed == stage {
				os.Exit(managedRetirementCrashExit)
			}
		}
		role := manager.roles["retiring"]
		role.enabled = true
		role.process = &fakeProcess{done: make(chan error, 1)}
		manager.managedSelectedRoles["retiring"] = true
		keep := manager.roles["keep"]
		keep.enabled = true
		manager.roles["keep"] = keep
		manager.mu.Unlock()
		if err := manager.product.SetRoleDesired(context.Background(), "retiring", true); err != nil {
			t.Fatalf("seed live desired role: %v", err)
		}
		if err := manager.product.SetRoleDesired(context.Background(), "keep", true); err != nil {
			t.Fatalf("seed retained sibling desired role: %v", err)
		}
		manager.mu.Lock()
		desired := manager.desiredStateLocked()
		store := manager.desiredStore
		manager.mu.Unlock()
		if store == nil {
			t.Fatal("managed retirement fixture has no desired-state store")
		}
		if err := store.Save(context.Background(), desired); err != nil {
			t.Fatalf("persist live desired role: %v", err)
		}
		manager.policyMu.Lock()
		proofErr := manager.publishDesiredDefaultPolicyProofLocked(context.Background())
		manager.policyMu.Unlock()
		if proofErr != nil {
			t.Fatalf("prove the seeded managed desired/default state: %v", proofErr)
		}
		// The fixture starts from an already reconciled, empty route registry.
		manager.selectedRoutes.SetRouteAuthorityReady()
		if _, err := manager.RemoveTunnelCtx(context.Background(), "retiring"); err != nil {
			t.Fatalf("remove retiring role before crash point: %v", err)
		}
		t.Fatalf("retirement completed without reaching crash stage %q", stage)
	}

	stages := []string{
		"tombstone_committed",
		"desired_false_committed",
		"during_teardown",
		"teardown_returned",
		"resources_clean_committed",
		"toml_removed",
		"desired_entry_removed",
		"marker_reconciled",
		"before_tombstone_clear",
	}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			fixture := prepareManagedRetirementCrashFixture(t, t.TempDir())
			cmd := exec.Command(os.Args[0], "-test.run=^TestManagedRoleRetirementCrashRestartMatrix$")
			cmd.Env = append(os.Environ(),
				managedRetirementCrashRootEnv+"="+fixture.root,
				managedRetirementCrashStageEnv+"="+stage,
			)
			output, err := cmd.CombinedOutput()
			exitErr, ok := err.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != managedRetirementCrashExit {
				t.Fatalf("child did not crash at %q: err=%v output=%s", stage, err, output)
			}

			paths, err := PrepareManagedRoleLifecycleStartup(
				fixture.configDir, fixture.stateDir, fixture.routingDir,
				[]string{fixture.keepPath, fixture.retiringPath},
			)
			if err != nil {
				t.Fatalf("prepare restart after %s: %v", stage, err)
			}
			retirementBeforeReplayRecord, err := readManagedRoleLifecycle(fixture.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			retirementBeforeReplay, found := findManagedRoleRetirement(retirementBeforeReplayRecord, "retiring")
			if !found {
				t.Fatalf("retirement tombstone missing before replay after %s", stage)
			}
			reloadCalls := 0
			manager, launcher := openManagedRetirementCrashManager(t, fixture, paths, func(context.Context) error {
				reloadCalls++
				return nil
			}, &managedRetirementCrashDriver{ledgerPath: fixture.resourceLedgerPath})
			defer manager.Close()
			launcher.startMu.Lock()
			startedBeforeReplay := slices.Clone(launcher.started)
			launcher.startMu.Unlock()
			if len(startedBeforeReplay) != 0 {
				t.Fatalf("startup launched roles before retirement replay: %v", startedBeforeReplay)
			}
			if err := manager.ResumeManagedRoleRetirements(context.Background()); err != nil {
				t.Fatalf("resume retirement after %s: %v", stage, err)
			}
			if reloadCalls != 0 {
				t.Fatalf("early retirement replay reloaded Leshy %d times before desired-state restore", reloadCalls)
			}

			manager.mu.Lock()
			_, retiringLoaded := manager.roles["retiring"]
			roleIPv6 := manager.roleIPv6
			manager.mu.Unlock()
			if retiringLoaded {
				t.Fatal("retiring role remained loaded after startup replay")
			}
			if _, exists := roleIPv6["retiring"]; exists || !roleIPv6["keep"] {
				t.Fatalf("IPv6 policy after replay = %#v, want keep only", roleIPv6)
			}
			launcher.startMu.Lock()
			startedAfterReplay := slices.Clone(launcher.started)
			launcher.startMu.Unlock()
			if len(startedAfterReplay) != 0 {
				t.Fatalf("startup launched roles during retirement replay: %v", startedAfterReplay)
			}
			lifecycleAfterEarlyReplay, err := readManagedRoleLifecycle(fixture.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			pendingRetirement, exists := findManagedRoleRetirement(lifecycleAfterEarlyReplay, "retiring")
			if !exists || pendingRetirement.Phase != managedRoleResourcesClean {
				t.Fatalf("early replay retirement = %+v, found=%v; want resources_clean tombstone retained", pendingRetirement, exists)
			}
			if pendingRetirement.OperationID != retirementBeforeReplay.OperationID {
				t.Fatalf("retirement operation identity changed during early replay: before=%q after=%q", retirementBeforeReplay.OperationID, pendingRetirement.OperationID)
			}

			for path, label := range map[string]string{
				fixture.retiringPath:                              "retiring TOML",
				fixture.retiringPasswordPath:                      "retiring password",
				fixture.retiringTokenPath:                         "retiring token",
				filepath.Join(fixture.routingDir, "retiring.txt"): "retiring routing list",
			} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("%s survived replay: %v", label, err)
				}
			}
			for path, label := range map[string]string{
				fixture.keepPath:                              "sibling TOML",
				fixture.keepPasswordPath:                      "sibling password",
				filepath.Join(fixture.routingDir, "keep.txt"): "sibling routing list",
			} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("%s was not preserved: %v", label, err)
				}
			}
			store := FileDesiredStateStore{Path: filepath.Join(fixture.stateDir, "desired.json")}
			desired, err := store.Load(context.Background())
			if err != nil {
				t.Fatalf("read desired state after replay: %v", err)
			}
			if _, exists := desired.Roles["retiring"]; exists || !desired.Roles["keep"] {
				t.Fatalf("desired roles after replay = %#v, want keep only", desired.Roles)
			}
			marker, found, err := readManagedMarker(filepath.Join(fixture.configDir, "leshy-managed.json"))
			if err != nil || !found || len(marker.ManagedZones) != 1 || marker.ManagedZones[0] != "keep-zone" {
				t.Fatalf("marker after replay = %+v, found=%v err=%v", marker, found, err)
			}
			ledger, err := os.ReadFile(fixture.resourceLedgerPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(ledger)); got != "foreign:route:198.51.100.10/32\nforeign:park:198.51.100.10/32\n"+
				"foreign:route:2001:db8::20/128\nforeign:park:2001:db8::20/128" {
				t.Fatalf("resource ledger after replay = %q, want only foreign rows", got)
			}
			if err := manager.RestoreDesiredState(context.Background(), desired); err != nil {
				t.Fatalf("restore desired state after early retirement replay: %v", err)
			}
			if stage == "resources_clean_committed" {
				for _, mutation := range []string{"job", "invocation", "operation", "digest"} {
					observer, err := finalizeManagedRoleRetirementWithObserver(t, manager, fixture, mutation)
					if err == nil {
						t.Fatalf("retirement startup proof accepted %s substitution", mutation)
					}
					lifecycleAfterFailure, readErr := readManagedRoleLifecycle(fixture.stateDir)
					if readErr != nil {
						t.Fatal(readErr)
					}
					retained, found := findManagedRoleRetirement(lifecycleAfterFailure, "retiring")
					if !found || retained.OperationID != retirementBeforeReplay.OperationID || retained.Phase != managedRoleResourcesClean {
						t.Fatalf("%s substitution lost or changed the retirement fence: %+v, found=%v", mutation, retained, found)
					}
					if mutation == "job" && observer.consumed != 0 {
						t.Fatalf("substituted start job consumed the permit %d times", observer.consumed)
					}
				}
			}
			observer, err := finalizeManagedRoleRetirementWithObserver(t, manager, fixture, "")
			if err != nil {
				t.Fatalf("finalize retirement proof after desired-state restore: %v", err)
			}
			if observer.consumed != 1 {
				t.Fatalf("exact queued Leshy start consumed the permit %d times, want one", observer.consumed)
			}
			if !observer.barrierReady || observer.barrierCalls != 1 {
				t.Fatalf("Core barrier state = ready:%t calls:%d, want one successful waiting-job barrier", observer.barrierReady, observer.barrierCalls)
			}
			if reloadCalls != 0 {
				t.Fatalf("startup proof used the ordinary reload hook %d times", reloadCalls)
			}
			record, err := readManagedRoleLifecycle(fixture.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			if _, exists := findManagedRoleRetirement(record, "retiring"); exists {
				t.Fatalf("retirement tombstone remains after final startup proof: %+v", record.Retirements)
			}
			zones, err := config.ReadLeshyZones(manager.leshyConfigFile())
			if err != nil {
				t.Fatalf("read final Leshy policy: %v", err)
			}
			for _, zone := range zones {
				if zone.Name == "retiring-zone" {
					t.Fatalf("retired zone remains in generated Leshy policy: %+v", zones)
				}
			}
		})
	}
}

func TestProveManagedRoleResourcesCleanRemovesEmptyCheckpoint(t *testing.T) {
	checkpointDir := t.TempDir()
	checkpointPath := filepath.Join(checkpointDir, "selected-routes.json")
	if err := os.WriteFile(checkpointPath, []byte("stale empty checkpoint"), 0o600); err != nil {
		t.Fatal(err)
	}
	selected := newTestSelectedManager(t, readyRuntime("primary", true, false), newSelectedRoutesFake())
	selected.stateDir = func(string) (string, bool) { return checkpointDir, true }
	manager := &Manager{
		roles:          map[string]*role{"primary": {}},
		selectedRoutes: selected,
	}

	if err := manager.proveManagedRoleResourcesClean("primary"); err != nil {
		t.Fatalf("prove clean resources: %v", err)
	}
	if _, err := os.Stat(checkpointPath); !os.IsNotExist(err) {
		t.Fatalf("empty selected-route checkpoint remains: %v", err)
	}
}

func TestFinishManagedRoleRetirementRetainsTombstoneUntilFinalProof(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	keepPath := writeConfigWithZone(t, configDir, "keep", "amneziawg2", "keep-zone")
	retiringPath := writeConfigWithZone(t, configDir, "retiring", "amneziawg2", "retiring-zone")
	appendConfig := func(path, section string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, []byte(section)...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	appendConfig(keepPath, "\n[endpoint_policy]\nrule_priority = 50\n")
	appendConfig(retiringPath, "\n[endpoint_policy]\nrule_priority = 51\n")
	manager, err := NewManagerWithConfigDir(configDir, []string{keepPath, retiringPath}, &fakeLauncher{}, "", "", "")
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	manager.monitorCancel()
	t.Cleanup(func() { _ = manager.Close() })

	runtimeDir := t.TempDir()
	routingDir := filepath.Join(runtimeDir, "routing")
	secretsDir := filepath.Join(runtimeDir, "secrets")
	if err := manager.SetRuntimePaths(RuntimePaths{
		LeshyConfig:      filepath.Join(runtimeDir, "leshy.toml"),
		RoutingDir:       routingDir,
		BypassConfig:     filepath.Join(runtimeDir, "bypass.json"),
		LeshyPublication: filepath.Join(runtimeDir, "published"),
		RoleStateRoot:    filepath.Join(runtimeDir, "role-state"),
		SecretsDir:       secretsDir,
	}); err != nil {
		t.Fatalf("set hermetic runtime paths: %v", err)
	}
	if err := os.MkdirAll(routingDir, 0o700); err != nil {
		t.Fatalf("create routing directory: %v", err)
	}
	manager.SetStateDir(stateDir)
	stageAuthKey(t, stateDir)
	writeLifecycleTestMarker(t, configDir, "keep-zone", "retiring-zone")

	for roleName, content := range map[string]string{
		"keep":     "keep.example\n",
		"retiring": "retiring.example\n",
	} {
		if err := os.WriteFile(filepath.Join(routingDir, roleName+".txt"), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s routing list: %v", roleName, err)
		}
	}
	if _, err := config.WriteRoleIPv6Setting(routingDir, "keep", true); err != nil {
		t.Fatalf("write keep IPv6 policy: %v", err)
	}
	if _, err := config.WriteRoleIPv6Setting(routingDir, "retiring", false); err != nil {
		t.Fatalf("write retiring IPv6 policy: %v", err)
	}
	passwordPath, _, err := config.WriteRoleSecret(secretsDir, "retiring", config.SecretPassword, "retirement-test-password")
	if err != nil {
		t.Fatalf("write retiring password: %v", err)
	}
	tokenPath, _, err := config.WriteRoleSecret(secretsDir, "retiring", config.SecretToken, "retirement-test-token")
	if err != nil {
		t.Fatalf("write retiring token: %v", err)
	}

	configData, err := os.ReadFile(retiringPath)
	if err != nil {
		t.Fatal(err)
	}
	retirement := managedRoleRetirement{
		OperationID:  "dddddddddddddddddddddddddddddddd",
		Role:         "retiring",
		Zone:         "retiring-zone",
		ActivationID: lifecycleTestActivation,
		Generation:   1,
		ConfigSHA256: managedRoleConfigHash(configData),
		Phase:        managedRoleResourcesClean,
	}
	if err := writeManagedRoleLifecycle(stateDir, managedRoleLifecycleRecord{
		Schema: managedRoleLifecycleSchema, Retirements: []managedRoleRetirement{retirement},
	}); err != nil {
		t.Fatalf("write resources-clean retirement: %v", err)
	}

	manager.mu.Lock()
	manager.managedSocket = "/run/kikimora/core.sock"
	manager.managedActivationID = lifecycleTestActivation
	manager.activationIDFingerprint = activationIDFingerprint(lifecycleTestActivation)
	manager.modeGeneration = 1
	manager.startupCommitted = committedManagedState{
		Managed: true,
		Marker: &managedModeMarker{
			Schema: managedModeMarkerSchema, Socket: "/run/kikimora/core.sock",
			ManagedZones: []string{"keep-zone", "retiring-zone"},
			ActivationID: lifecycleTestActivation, ModeGeneration: 1,
		},
	}
	manager.bypassMode = config.BypassDirect
	manager.bypassModeLoaded = true
	manager.mu.Unlock()

	reloadCalls := 0
	manager.SetLeshyReloadHook(func(context.Context) error {
		reloadCalls++
		if reloadCalls == 1 {
			return errors.New("injected Leshy reload failure")
		}
		return nil
	})

	manager.policyMu.Lock()
	firstErr := manager.finishManagedRoleRetirementLocked(context.Background(), stateDir, retirement)
	manager.policyMu.Unlock()
	if firstErr == nil || !strings.Contains(firstErr.Error(), "injected Leshy reload failure") {
		t.Fatalf("first retirement finish error = %v, want injected reload failure", firstErr)
	}
	if _, err := os.Stat(retiringPath); !os.IsNotExist(err) {
		t.Fatalf("retired TOML remains after resources_clean: %v", err)
	}
	if _, err := os.Stat(passwordPath); !os.IsNotExist(err) {
		t.Fatalf("retired password remains after cleanup: %v", err)
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("retired token remains after cleanup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(routingDir, "retiring.txt")); !os.IsNotExist(err) {
		t.Fatalf("retired routing list remains: %v", err)
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatalf("sibling TOML was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(routingDir, "keep.txt")); err != nil {
		t.Fatalf("sibling routing list was removed: %v", err)
	}
	retireRecord, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if found, ok := findManagedRoleRetirement(retireRecord, "retiring"); !ok || found.Phase != managedRoleResourcesClean {
		t.Fatalf("resources-clean tombstone not retained for retry: %+v", retireRecord.Retirements)
	}
	marker, found, err := readManagedMarker(filepath.Join(configDir, "leshy-managed.json"))
	if err != nil || !found || len(marker.ManagedZones) != 1 || marker.ManagedZones[0] != "keep-zone" {
		t.Fatalf("marker after partial cleanup = %+v, found=%v err=%v", marker, found, err)
	}

	manager.policyMu.Lock()
	secondErr := manager.finishManagedRoleRetirementLocked(context.Background(), stateDir, retirement)
	manager.policyMu.Unlock()
	if secondErr != nil {
		t.Fatalf("retry retirement finish: %v", secondErr)
	}
	if reloadCalls != 2 {
		t.Fatalf("Leshy reload attempts = %d, want 2", reloadCalls)
	}
	retireRecord, err = readManagedRoleLifecycle(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if found, ok := findManagedRoleRetirement(retireRecord, "retiring"); !ok || found.OperationID != retirement.OperationID || found.Phase != managedRoleResourcesClean {
		t.Fatalf("retirement tombstone = %+v, found=%v; want same resources_clean operation until final proof", found, ok)
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatalf("sibling TOML disappeared after retry: %v", err)
	}
	zones, err := config.ReadLeshyZones(manager.leshyConfigFile())
	if err != nil {
		t.Fatalf("read regenerated zones: %v", err)
	}
	for _, zone := range zones {
		if zone.Name == "retiring-zone" {
			t.Fatalf("retired zone remains in generated Leshy config: %+v", zones)
		}
	}
}

type failOnceManagedRetirementReleaseDriver struct {
	core.RecoveryDriver
	roles []string
}

func (d *failOnceManagedRetirementReleaseDriver) releaseOnce(
	ctx context.Context,
	role string,
	release func(context.Context, string) error,
) error {
	d.roles = append(d.roles, role)
	if err := release(ctx, role); err != nil {
		return err
	}
	if len(d.roles) == 1 {
		return errors.New("injected managed role resource release failure")
	}
	return nil
}

func (d *failOnceManagedRetirementReleaseDriver) ReleaseResources(ctx context.Context, role string) error {
	return d.releaseOnce(ctx, role, d.RecoveryDriver.ReleaseResources)
}

func (d *failOnceManagedRetirementReleaseDriver) ReleaseResourcesForDisconnectAll(ctx context.Context, role string) error {
	releaser, ok := d.RecoveryDriver.(core.DisconnectAllResourceReleaser)
	if !ok {
		return errors.New("underlying recovery driver cannot preserve the disconnect-all checkpoint")
	}
	return d.releaseOnce(ctx, role, releaser.ReleaseResourcesForDisconnectAll)
}

func TestManagedRoleRemovalRetryKeepsRetirementOperationIdentity(t *testing.T) {
	fixture := prepareManagedRetirementCrashFixture(t, t.TempDir())
	baseDriver := &managedRetirementCrashDriver{ledgerPath: fixture.resourceLedgerPath}
	driver := &failOnceManagedRetirementReleaseDriver{RecoveryDriver: baseDriver}
	paths := []string{fixture.keepPath, fixture.retiringPath}
	manager, _ := openManagedRetirementCrashManager(t, fixture, paths, func(context.Context) error { return nil }, driver)
	defer manager.Close()

	manager.mu.Lock()
	role := manager.roles["retiring"]
	role.enabled = true
	role.process = &fakeProcess{done: make(chan error, 1)}
	manager.managedSelectedRoles["retiring"] = true
	keep := manager.roles["keep"]
	keep.enabled = true
	manager.mu.Unlock()
	for _, name := range []string{"retiring", "keep"} {
		if err := manager.product.SetRoleDesired(context.Background(), name, true); err != nil {
			t.Fatalf("seed desired role %q: %v", name, err)
		}
	}
	manager.mu.Lock()
	desired := manager.desiredStateLocked()
	store := manager.desiredStore
	manager.mu.Unlock()
	if store == nil {
		t.Fatal("managed retirement fixture has no desired-state store")
	}
	if err := store.Save(context.Background(), desired); err != nil {
		t.Fatalf("persist desired roles: %v", err)
	}
	manager.policyMu.Lock()
	proofErr := manager.publishDesiredDefaultPolicyProofLocked(context.Background())
	manager.policyMu.Unlock()
	if proofErr != nil {
		t.Fatalf("prove the seeded managed desired/default state: %v", proofErr)
	}
	manager.selectedRoutes.SetRouteAuthorityReady()

	if _, err := manager.RemoveTunnelCtx(context.Background(), "retiring"); err == nil || !strings.Contains(err.Error(), "injected managed role resource release failure") {
		t.Fatalf("first removal error = %v, want injected resource release failure", err)
	}
	record, err := readManagedRoleLifecycle(fixture.stateDir)
	if err != nil {
		t.Fatalf("read retirement after failed removal: %v", err)
	}
	first, found := findManagedRoleRetirement(record, "retiring")
	if !found || first.OperationID == "" || first.Phase != managedRoleRetiring {
		t.Fatalf("failed removal tombstone = %+v, found=%v; want the original retiring operation", first, found)
	}

	var retryOperationID string
	manager.mu.Lock()
	manager.managedRoleRetirementStageHook = func(stage string) {
		if stage != "tombstone_committed" {
			return
		}
		retryRecord, readErr := readManagedRoleLifecycle(fixture.stateDir)
		if readErr == nil {
			if retirement, ok := findManagedRoleRetirement(retryRecord, "retiring"); ok {
				retryOperationID = retirement.OperationID
			}
		}
	}
	manager.mu.Unlock()
	message, err := manager.RemoveTunnelCtx(context.Background(), "retiring")
	if err != nil {
		t.Fatalf("retry removal: %v", err)
	}
	if message != "removed retiring" {
		t.Fatalf("retry removal message = %q, want completed removal", message)
	}
	if retryOperationID != first.OperationID {
		t.Fatalf("retry operation ID = %q, want original %q", retryOperationID, first.OperationID)
	}
	if !slices.Equal(driver.roles, []string{"retiring", "retiring"}) {
		t.Fatalf("resource release roles = %v, want [retiring retiring]", driver.roles)
	}
	record, err = readManagedRoleLifecycle(fixture.stateDir)
	if err != nil {
		t.Fatalf("read lifecycle after retry: %v", err)
	}
	if _, found := findManagedRoleRetirement(record, "retiring"); found {
		t.Fatalf("completed retirement tombstone remains: %+v", record.Retirements)
	}
	manager.mu.Lock()
	_, retiringLoaded := manager.roles["retiring"]
	_, keepLoaded := manager.roles["keep"]
	manager.mu.Unlock()
	if retiringLoaded || !keepLoaded {
		t.Fatalf("loaded roles after retry: retiring=%v keep=%v", retiringLoaded, keepLoaded)
	}
}

type blockingManagedRetirementReleaseDriver struct {
	core.RecoveryDriver
	started      chan struct{}
	releaseGate  <-chan struct{}
	releasedRole []string
}

func (d *blockingManagedRetirementReleaseDriver) ReleaseResources(ctx context.Context, role string) error {
	d.releasedRole = append(d.releasedRole, role)
	select {
	case d.started <- struct{}{}:
	default:
	}
	select {
	case <-d.releaseGate:
	case <-ctx.Done():
		return ctx.Err()
	}
	return d.RecoveryDriver.ReleaseResources(ctx, role)
}

func TestManagedRoleRetirementFencesAggregateAdmission(t *testing.T) {
	fixture := prepareManagedRetirementCrashFixture(t, t.TempDir())
	releaseGate := make(chan struct{})
	gateReleased := false
	releaseBarrier := func() {
		if !gateReleased {
			close(releaseGate)
			gateReleased = true
		}
	}
	defer releaseBarrier()
	driver := &blockingManagedRetirementReleaseDriver{
		RecoveryDriver: &managedRetirementCrashDriver{ledgerPath: fixture.resourceLedgerPath},
		started:        make(chan struct{}, 1),
		releaseGate:    releaseGate,
	}
	manager, _ := openManagedRetirementCrashManager(t, fixture, []string{fixture.keepPath, fixture.retiringPath},
		func(context.Context) error { return nil }, driver)
	var removeDone chan struct{}
	defer func() {
		releaseBarrier()
		if removeDone != nil {
			select {
			case <-removeDone:
			case <-time.After(5 * time.Second):
			}
		}
		_ = manager.Close()
	}()

	manager.mu.Lock()
	retiring := manager.roles["retiring"]
	retiring.enabled = true
	retiring.process = &fakeProcess{done: make(chan error, 1)}
	manager.managedSelectedRoles["retiring"] = true
	keep := manager.roles["keep"]
	keep.enabled = true
	keep.process = &fakeProcess{done: make(chan error, 1)}
	manager.mu.Unlock()
	for _, name := range []string{"retiring", "keep"} {
		if err := manager.product.SetRoleDesired(context.Background(), name, true); err != nil {
			t.Fatalf("seed desired role %q: %v", name, err)
		}
	}
	manager.mu.Lock()
	desired := manager.desiredStateLocked()
	store := manager.desiredStore
	manager.mu.Unlock()
	if store == nil {
		t.Fatal("managed retirement fixture has no desired-state store")
	}
	if err := store.Save(context.Background(), desired); err != nil {
		t.Fatalf("persist desired roles: %v", err)
	}
	manager.policyMu.Lock()
	proofErr := manager.publishDesiredDefaultPolicyProofLocked(context.Background())
	manager.policyMu.Unlock()
	if proofErr != nil {
		t.Fatalf("prove the seeded managed desired/default state: %v", proofErr)
	}
	manager.selectedRoutes.SetRouteAuthorityReady()
	for _, profile := range []struct {
		name  string
		roles []string
	}{
		{name: "work", roles: []string{"keep", "retiring"}},
		{name: "safe", roles: []string{"keep"}},
	} {
		result := manager.Handle(context.Background(), Request{
			Version: 2, Method: "CreateProfile", Profile: profile.name, Roles: profile.roles,
		})
		if !result.OK {
			t.Fatalf("CreateProfile(%s): %s", profile.name, result.Error)
		}
	}
	manager.policyMu.Lock()
	proofErr = manager.publishDesiredDefaultPolicyProofLocked(context.Background())
	manager.policyMu.Unlock()
	if proofErr != nil {
		t.Fatalf("re-prove desired/default policy after profile setup: %v", proofErr)
	}
	if err := manager.SetActiveProfile("work"); err != nil {
		t.Fatalf("select the active profile containing both roles: %v", err)
	}

	type removalResult struct {
		message string
		err     error
	}
	removeResult := make(chan removalResult, 1)
	removeDone = make(chan struct{})
	go func() {
		defer close(removeDone)
		message, err := manager.RemoveTunnelCtx(context.Background(), "retiring")
		removeResult <- removalResult{message: message, err: err}
	}()
	select {
	case <-driver.started:
	case <-time.After(5 * time.Second):
		t.Fatal("retirement did not reach the resource-release barrier")
	}

	record, err := readManagedRoleLifecycle(fixture.stateDir)
	if err != nil {
		t.Fatalf("read retirement at resource-release barrier: %v", err)
	}
	retirement, found := findManagedRoleRetirement(record, "retiring")
	if !found || retirement.OperationID == "" || retirement.Phase != managedRoleRetiring {
		t.Fatalf("barrier retirement = %+v, found=%v", retirement, found)
	}
	// Refresh the fixture's desired/default proof after the expected desired=false
	// retirement commit so the admission assertions reach the tombstone fence,
	// not an unrelated stale-proof blocker.
	manager.policyMu.Lock()
	proofErr = manager.publishDesiredDefaultPolicyProofLocked(context.Background())
	manager.policyMu.Unlock()
	if proofErr != nil {
		t.Fatalf("re-prove desired/default policy at retirement barrier: %v", proofErr)
	}
	before, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("load desired state at barrier: %v", err)
	}
	if before.ActiveProfile != "work" || before.Roles["keep"] != true || before.Roles["retiring"] != false {
		t.Fatalf("desired state at barrier = %+v", before)
	}
	manager.mu.Lock()
	retiringEnabledBefore := manager.roles["retiring"].enabled
	retiringProcessBefore := manager.roles["retiring"].process
	keepEnabledBefore := manager.roles["keep"].enabled
	keepProcessBefore := manager.roles["keep"].process
	manager.mu.Unlock()

	if err := manager.ConnectAll(context.Background()); err == nil || !strings.Contains(err.Error(), "pending removal") {
		t.Fatalf("ConnectAll error = %v, want pending-removal rejection", err)
	}
	if err := manager.SetActiveProfile("default"); err == nil || !strings.Contains(err.Error(), "pending removal") {
		t.Fatalf("SetActiveProfile(default) error = %v, want pending-removal rejection", err)
	}
	afterRejects, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("load desired state after rejected admissions: %v", err)
	}
	if afterRejects.ActiveProfile != before.ActiveProfile || len(afterRejects.Roles) != len(before.Roles) {
		t.Fatalf("desired state changed after rejected admission: before=%+v after=%+v", before, afterRejects)
	}
	for name, desired := range before.Roles {
		if afterRejects.Roles[name] != desired {
			t.Fatalf("desired role %q changed after rejected admission: before=%v after=%v", name, desired, afterRejects.Roles[name])
		}
	}
	manager.mu.Lock()
	retiringEnabledAfter := manager.roles["retiring"].enabled
	retiringProcessAfter := manager.roles["retiring"].process
	keepEnabledAfter := manager.roles["keep"].enabled
	keepProcessAfter := manager.roles["keep"].process
	manager.mu.Unlock()
	if retiringEnabledAfter != retiringEnabledBefore || retiringProcessAfter != retiringProcessBefore ||
		keepEnabledAfter != keepEnabledBefore || keepProcessAfter != keepProcessBefore {
		t.Fatalf("rejected admission changed role state: retiring=(%v,%p)->(%v,%p) keep=(%v,%p)->(%v,%p)",
			retiringEnabledBefore, retiringProcessBefore, retiringEnabledAfter, retiringProcessAfter,
			keepEnabledBefore, keepProcessBefore, keepEnabledAfter, keepProcessAfter)
	}
	if !slices.Equal(driver.releasedRole, []string{"retiring"}) {
		t.Fatalf("release roles while barrier held = %v, want only retiring", driver.releasedRole)
	}
	if current, ok := findManagedRoleRetirement(record, "retiring"); !ok || current.OperationID != retirement.OperationID {
		t.Fatalf("retirement identity changed after rejected admissions: %+v", current)
	}

	if err := manager.SetActiveProfile("safe"); err != nil {
		t.Fatalf("switch to profile excluding retiring role: %v", err)
	}
	safeDesired, err := store.Load(context.Background())
	if err != nil {
		t.Fatalf("load desired state after safe profile switch: %v", err)
	}
	if safeDesired.ActiveProfile != "safe" || safeDesired.Roles["keep"] != true || safeDesired.Roles["retiring"] != false {
		t.Fatalf("desired state after safe profile switch = %+v", safeDesired)
	}
	manager.mu.Lock()
	activeProfile := manager.activeProfile
	manager.mu.Unlock()
	if activeProfile != "safe" {
		t.Fatalf("active profile after allowed switch = %q, want safe", activeProfile)
	}
	record, err = readManagedRoleLifecycle(fixture.stateDir)
	if err != nil {
		t.Fatalf("read retirement after safe profile switch: %v", err)
	}
	if current, ok := findManagedRoleRetirement(record, "retiring"); !ok || current.OperationID != retirement.OperationID {
		t.Fatalf("safe profile switch changed retirement identity: %+v", current)
	}

	releaseBarrier()
	select {
	case result := <-removeResult:
		if result.err != nil || result.message != "removed retiring" {
			t.Fatalf("original removal result = (%q, %v)", result.message, result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("retirement did not finish after releasing the barrier")
	}
	if !slices.Equal(driver.releasedRole, []string{"retiring"}) {
		t.Fatalf("resource release roles = %v, want only retiring", driver.releasedRole)
	}
	manager.mu.Lock()
	_, retiringLoaded := manager.roles["retiring"]
	_, keepLoaded := manager.roles["keep"]
	activeProfile = manager.activeProfile
	manager.mu.Unlock()
	if retiringLoaded || !keepLoaded || activeProfile != "safe" {
		t.Fatalf("roles/profile after retirement: retiring=%v keep=%v profile=%q", retiringLoaded, keepLoaded, activeProfile)
	}
	if err := manager.ConnectAll(context.Background()); err != nil {
		t.Fatalf("ConnectAll after retirement with the remaining role: %v", err)
	}
}
