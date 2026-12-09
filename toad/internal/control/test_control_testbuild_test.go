//go:build kikimora_test_failpoints

package control

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

// r3TriggerFixture builds the managed-role fixture the trigger must drive:
// a marker-managed, enabled role with a live process and a recording
// recovery driver installed as the production driver.
func r3TriggerFixture(t *testing.T, dir string) (*Manager, *managedSequenceDriver) {
	t.Helper()
	manager, err := NewManager([]string{writeConfig(t, dir, "primary", "openconnect")}, &fakeLauncher{}, "")
	if err != nil {
		t.Fatal(err)
	}
	manager.monitorCancel()
	activateManagedRoleForTest(manager, "primary")
	manager.selectedRoutes.SetRoutes(newSelectedRoutesFake())
	manager.selectedRoutes.SetRouteAuthorityReady()
	manager.mu.Lock()
	if r, ok := manager.roles["primary"]; ok {
		r.enabled = true
		r.process = &fakeProcess{done: make(chan error, 1)}
		manager.roles["primary"] = r
	}
	manager.mu.Unlock()
	if err := manager.product.SetRoleDesired(context.Background(), "primary", true); err != nil {
		t.Fatal(err)
	}
	manager.applyUnderlayChange(netstate.Change{
		Snapshot: netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}},
		Reason:   netstate.ChangeInitial,
	})
	drift := toadctl.Snapshot{
		Generation: 10, Revision: 2, State: "degraded", RouteReady: false,
		InterfaceName: "kkprimary", IfIndex: 7, MTU: 1380,
		Addresses: []string{"10.0.0.1/24"},
		Capabilities: toadctl.Capabilities{
			Validate:                   true,
			RestartTransportKeepingTUN: true,
		},
	}
	if live, accepted := manager.observeToadSnapshotForProcess("primary", manager.roles["primary"].process, drift); !live || !accepted {
		t.Fatalf("drift snapshot rejected: live=%v accepted=%v", live, accepted)
	}
	if !manager.product.SetRecovery("primary", core.RecoveryState{}, core.RoleRecovering, "fixture route-target loss") {
		t.Fatal("the role must enter recovering")
	}
	driver := &managedSequenceDriver{manager: manager}
	manager.SetRecoveryDriver(driver)
	return manager, driver
}

// waitRecordedStep polls until the recorded driver reached the wanted step,
// proving the asynchronous production worker actually ran.
func waitRecordedStep(t *testing.T, driver *managedSequenceDriver, wanted core.RecoveryStep) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, step := range driver.recordedSteps() {
			if step == wanted {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the production recovery worker never reached %s: %v", wanted, driver.recordedSteps())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestTestTriggerManagedRecoveryReachesProductionRecovery drives the tagged
// method through Manager.Handle and proves it schedules the real production
// recovery worker (R3 §5.4): the recorded driver enters the managed sequence.
func TestTestTriggerManagedRecoveryReachesProductionRecovery(t *testing.T) {
	dir := shortSocketDir(t)
	manager, driver := r3TriggerFixture(t, dir)
	defer manager.Close()

	response := manager.Handle(context.Background(), Request{
		Version: APIVersion,
		Method:  "TestTriggerManagedRecovery",
		Role:    "primary",
	})
	if !response.OK {
		t.Fatalf("the tagged trigger must schedule: %#v", response.APIError)
	}
	// The request returned OK; the worker is asynchronous. The proof is the
	// real managed sequence running through the production engine.
	waitRecordedStep(t, driver, core.RecoveryFreezeSelected)
	waitRecordedStep(t, driver, core.RecoveryUnfreezeSelected)
	steps := driver.recordedSteps()
	indexOf := func(step core.RecoveryStep) int {
		for i, s := range steps {
			if s == step {
				return i
			}
		}
		return -1
	}
	if p, w, wd := indexOf(core.RecoveryPark), indexOf(core.RecoveryWithdrawSelected), indexOf(core.RecoveryWithdraw); !(p < w && w < wd) {
		t.Fatalf("park < withdraw-selected < withdraw violated: %v", steps)
	}
}

// TestTestTriggerManagedRecoverySchedulingFailures pins the deterministic
// failure contract: a missing role and a role whose prerequisites prevent
// scheduling both fail through the same command-error formatting.
func TestTestTriggerManagedRecoverySchedulingFailures(t *testing.T) {
	dir := shortSocketDir(t)
	manager, _ := r3TriggerFixture(t, dir)
	defer manager.Close()

	noRole := manager.Handle(context.Background(), Request{
		Version: APIVersion,
		Method:  "TestTriggerManagedRecovery",
	})
	if noRole.OK || noRole.Error == "" {
		t.Fatalf("the trigger without a role must fail: %#v", noRole)
	}
	// Break the scheduling prerequisites: no live process.
	manager.mu.Lock()
	if r, ok := manager.roles["primary"]; ok {
		r.process = nil
		manager.roles["primary"] = r
	}
	manager.mu.Unlock()
	unscheduled := manager.Handle(context.Background(), Request{
		Version: APIVersion,
		Method:  "TestTriggerManagedRecovery",
		Role:    "primary",
	})
	if unscheduled.OK {
		t.Fatalf("an unschedulable role must fail: %#v", unscheduled)
	}
	if unscheduled.Error != "managed recovery was not scheduled for role \"primary\"" {
		t.Fatalf("error = %q, want the deterministic not-scheduled error", unscheduled.Error)
	}
}

// TestTestTriggerManagedRecoveryProcessLevel is the R3 §5.4 process proof:
// a real tagged core serves the AF_UNIX control API in a child process, the
// parent issues the trigger through the socket, and the withdraw-selected
// barrier marker proves the request entered the REAL recovery sequence
// (Freeze+Observe+Park+WithdrawSelected complete, Withdraw not started) —
// not a mere OK response.
func TestTestTriggerManagedRecoveryProcessLevel(t *testing.T) {
	base := t.TempDir()
	barrierDir := filepath.Join(base, "barrier")
	if err := os.MkdirAll(barrierDir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(base, "core.sock")

	cmd := exec.Command(os.Args[0], "-test.run", "^TestR3TaggedCoreChildHelper$", "-test.timeout", "120s")
	cmd.Env = append(os.Environ(),
		"KK_R3_STATE="+base,
		"KK_R3_SOCKET="+socket,
		"KK_RECOVERY_BARRIER_STEP=withdraw-selected",
		"KK_RECOVERY_BARRIER_ROLE=primary",
		"KK_RECOVERY_BARRIER_DIR="+barrierDir,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	// The child signals readiness by the socket existing.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the tagged core child never bound the control socket")
		}
		time.Sleep(20 * time.Millisecond)
	}

	response, err := Call(socket, Request{
		Version: APIVersion,
		Method:  "TestTriggerManagedRecovery",
		Role:    "primary",
	})
	if err != nil {
		t.Fatalf("the trigger request through the real socket: %v", err)
	}
	if !response.OK {
		t.Fatalf("the tagged core rejected the trigger: %#v", response.APIError)
	}

	// The barrier marker is the physical proof the production recovery
	// worker ran the managed sequence through Engine.Recover past
	// WithdrawSelected.
	waiting := filepath.Join(barrierDir, "primary.withdraw-selected.waiting")
	waitDeadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(waiting); err == nil {
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("the withdraw-selected .waiting marker never appeared; the trigger did not reach the real recovery")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Prove the core is actually in recovery WHILE the barrier holds: the
	// packet's explicit check is a Recovering snapshot captured during the
	// outage, not only the durable marker plus a later convergence.
	deadline = time.Now().Add(30 * time.Second)
	var held *Snapshot
	for {
		snap, err := fetchSnapshot(socket)
		if err == nil {
			held = snap
			for _, role := range snap.Roles {
				if role.ID == "primary" && role.State == string(core.RoleRecovering) {
					held = nil
					break
				}
			}
		}
		if held == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the role never reported Recovering while the barrier held; last snapshot: %+v", held)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Release and let the child converge: the final snapshot must report the
	// role ready again after the recovery completed.
	if err := os.WriteFile(filepath.Join(barrierDir, "primary.withdraw-selected.continue"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(30 * time.Second)
	var snapshot *Snapshot
	for {
		snap, err := fetchSnapshot(socket)
		if err == nil {
			snapshot = snap
			for _, role := range snapshot.Roles {
				if role.ID == "primary" && role.State == string(core.RoleReady) {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the role never returned to ready after the released recovery: %+v", snapshot)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestR3TaggedCoreChildHelper runs the real tagged serve loop as a child
// process (never matched by the parent's -test.run). The parent kills the
// process when the proof is complete.
func TestR3TaggedCoreChildHelper(t *testing.T) {
	base := os.Getenv("KK_R3_STATE")
	socket := os.Getenv("KK_R3_SOCKET")
	if base == "" || socket == "" {
		t.Skip("child-only helper")
	}
	manager, _ := r3TriggerFixture(t, base)
	defer manager.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = ServeWithReady(ctx, socket, manager, func() {})
}

// fetchSnapshot dials the real control socket and returns the snapshot.
func fetchSnapshot(socket string) (*Snapshot, error) {
	response, err := Call(socket, Request{Version: APIVersion, Method: "Snapshot"})
	if err != nil {
		return nil, err
	}
	return response.Snapshot, nil
}

func TestTestCaptureSelectedRouteSnapshotWritesLiveState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KK_TEST_SELECTED_ROUTE_DIAGNOSTICS_DIR", dir)
	manager, _ := r3TriggerFixture(t, dir)
	defer manager.Close()

	response := manager.Handle(context.Background(), Request{
		Version: APIVersion,
		Method:  testControlSelectedRouteSnapshotMethod,
		Role:    "primary",
		Profile: "row12-unfreeze-selected",
	})
	if !response.OK {
		t.Fatalf("the tagged snapshot request failed: %s", response.Error)
	}

	data, err := os.ReadFile(filepath.Join(dir, "row12-unfreeze-selected.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot testSelectedRouteSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatalf("decode selected-route snapshot: %v", err)
	}
	if snapshot.Role != "primary" {
		t.Fatalf("snapshot role = %q, want primary", snapshot.Role)
	}
	if snapshot.RouteGenerationBefore != snapshot.RouteGenerationAfter {
		t.Fatalf("route generation changed during snapshot: %d -> %d", snapshot.RouteGenerationBefore, snapshot.RouteGenerationAfter)
	}
}
