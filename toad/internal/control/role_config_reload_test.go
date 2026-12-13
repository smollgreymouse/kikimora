package control

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

type configReloadOrderingLauncher struct {
	old     *fakeProcess
	started bool
}

type configReloadFailingStopProcess struct{}

func (*configReloadFailingStopProcess) Wait() error { return nil }
func (*configReloadFailingStopProcess) Stop() error { return errors.New("stop failed") }

func (l *configReloadOrderingLauncher) Start(context.Context, string) (Process, error) {
	if !l.old.stopped {
		return nil, errors.New("old process still owns its tunnel at replacement start")
	}
	l.started = true
	return &fakeProcess{done: make(chan error, 1)}, nil
}

func TestConfigReloadStopsOldProcessBeforeReplacement(t *testing.T) {
	dir := t.TempDir()
	old := &fakeProcess{done: make(chan error, 1)}
	launcher := &configReloadOrderingLauncher{old: old}
	manager, err := NewManager([]string{writeConfig(t, dir, "one", "amneziawg2")}, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	manager.monitorCancel()
	defer manager.Close()
	manager.mu.Lock()
	manager.roles["one"].enabled = true
	manager.roles["one"].process = old
	manager.mu.Unlock()

	err = manager.replaceRoleProcessForConfigReload(context.Background(), "one")
	if !errors.Is(err, core.ErrToadRestartPending) {
		t.Fatalf("reload = %v; want replacement pending", err)
	}
	if !old.stopped || !launcher.started {
		t.Fatalf("old stopped=%v, replacement started=%v", old.stopped, launcher.started)
	}
}

func TestConfigReloadDoesNotStartAfterStopFailure(t *testing.T) {
	dir := t.TempDir()
	launcher := &fakeLauncher{}
	manager, err := NewManager([]string{writeConfig(t, dir, "one", "amneziawg2")}, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	manager.monitorCancel()
	defer manager.Close()
	manager.mu.Lock()
	manager.roles["one"].enabled = true
	old := &configReloadFailingStopProcess{}
	manager.roles["one"].process = old
	manager.mu.Unlock()

	if err := manager.replaceRoleProcessForConfigReload(context.Background(), "one"); err == nil {
		t.Fatal("reload succeeded despite an unproved old-process stop")
	}
	if len(launcher.started) != 0 {
		t.Fatal("replacement started after an unproved old-process stop")
	}
	manager.mu.Lock()
	retained := manager.roles["one"].process == old
	manager.roles["one"].process = nil // fixture cleanup: Stop is deliberately failing
	manager.mu.Unlock()
	if !retained {
		t.Fatal("an unproved old-process stop lost the process handle")
	}
}

func TestRoleConfigReloadHandsValidationToReplacementProcess(t *testing.T) {
	dir := shortSocketDir(t)
	socket := filepath.Join(dir, "toad.sock")
	manager, err := NewManager([]string{writeConfig(t, dir, "one", "openconnect")}, &fakeLauncher{}, "")
	if err != nil {
		t.Fatal(err)
	}
	manager.monitorCancel()
	defer manager.Close()

	manager.mu.Lock()
	manager.suspended = true
	manager.mu.Unlock()
	manager.applyUnderlayChange(netstate.Change{
		Snapshot: netstate.Snapshot{
			Epoch: 1,
			IPv4:  &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"},
		},
		Reason: netstate.ChangeInitial,
	})
	manager.mu.Lock()
	manager.suspended = false
	manager.mu.Unlock()

	oldProcess := &fakeProcess{done: make(chan error, 1)}
	manager.mu.Lock()
	role := manager.roles["one"]
	role.enabled = true
	role.process = oldProcess
	role.controlSocket = socket
	manager.roles["one"] = role
	manager.mu.Unlock()
	if err := manager.product.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	if !manager.product.BeginToadGeneration("one") {
		t.Fatal("could not begin the original Toad generation")
	}

	oldSnapshot := toadctl.Snapshot{
		Generation: 10, Revision: 1, State: "online", RouteReady: true,
		InterfaceName: "kkone", IfIndex: 7, MTU: 1380,
		Addresses: []string{"10.0.0.2/32"},
	}
	if live, accepted := manager.observeToadSnapshotForProcess("one", oldProcess, oldSnapshot); !live || !accepted {
		t.Fatalf("old ready snapshot rejected: live=%v accepted=%v", live, accepted)
	}
	token, ok := manager.product.BeginValidation("one")
	if !ok || !manager.product.CompleteValidation(token, toadctl.ValidationResult{Healthy: true, State: "ready"}) {
		t.Fatal("the old generation did not become Ready")
	}

	quiesced := oldSnapshot
	quiesced.Revision++
	quiesced.State = "quiesced"
	quiesced.Reason = "transport quiesced"
	if live, accepted := manager.observeToadSnapshotForProcess("one", oldProcess, quiesced); !live || !accepted {
		t.Fatalf("quiesced old snapshot rejected: live=%v accepted=%v", live, accepted)
	}
	manager.mu.Lock()
	updateToken, err := manager.beginRoleConfigUpdateLocked("one")
	manager.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		manager.mu.Lock()
		manager.finishRoleConfigUpdateLocked("one", updateToken)
		manager.mu.Unlock()
	}()

	handler := &blockingValidationHandler{
		started:  make(chan struct{}),
		release:  make(chan struct{}),
		snapshot: oldSnapshot,
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(handler.release) }) }
	defer release()
	serverCtx, cancelServer := context.WithCancel(context.Background())
	defer cancelServer()
	go func() {
		_ = (toadctl.Server{Socket: socket, Handler: handler}).Serve(serverCtx)
	}()
	waitForCondition(t, time.Second, 5*time.Millisecond, func() bool {
		conn, err := net.DialTimeout("unix", socket, 20*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})

	manager.scheduleValidation("one", oldProcess)
	select {
	case <-handler.started:
		t.Fatal("validation was sent to the old process while its config reload owned the handoff")
	case <-time.After(100 * time.Millisecond):
	}

	newProcess := &fakeProcess{done: make(chan error, 1)}
	manager.mu.Lock()
	role = manager.roles["one"]
	role.process = newProcess
	manager.roles["one"] = role
	manager.mu.Unlock()
	if !manager.product.BeginToadGeneration("one") {
		t.Fatal("could not begin the replacement Toad generation")
	}
	newSnapshot := oldSnapshot
	newSnapshot.Generation = 11
	newSnapshot.Revision = 1
	newSnapshot.State = "online"
	newSnapshot.Reason = "replacement ready"
	handler.snapshot = newSnapshot
	if live, accepted := manager.observeToadSnapshotForProcess("one", newProcess, newSnapshot); !live || !accepted {
		t.Fatalf("replacement ready snapshot rejected: live=%v accepted=%v", live, accepted)
	}
	manager.scheduleValidation("one", newProcess)
	select {
	case <-handler.started:
	case <-time.After(testWaitBudget):
		t.Fatal("replacement process did not enter validation")
	}
	release()
	waitForCondition(t, testWaitBudget, 5*time.Millisecond, func() bool {
		role, ok := manager.product.Role("one")
		return ok && role.State == core.RoleReady && role.ToadGeneration == 11
	})
	manager.mu.Lock()
	validationInFlight := manager.roles["one"].validationInFlight
	manager.mu.Unlock()
	if validationInFlight {
		t.Fatal("replacement validation owner remained in flight after completion")
	}
}
