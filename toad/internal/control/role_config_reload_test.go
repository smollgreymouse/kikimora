package control

import (
	"context"
	"errors"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/core"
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
