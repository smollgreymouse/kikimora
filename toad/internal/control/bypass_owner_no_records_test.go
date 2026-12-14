package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// ownerChangeLeshy stands in for the Leshy unit during a default-route change
// that owns no bypass record. Every reload asks the real startup gate, as
// the ExecStartPre helper does, and only a ready gate restarts the unit.
type ownerChangeLeshy struct {
	manager   *Manager
	binary    string
	restarted bool
	calls     int
	refusals  int
	kinds     []string
	refuse    int
}

func (l *ownerChangeLeshy) reload(context.Context) error {
	l.calls++
	ready, err := l.manager.authorizeLeshyStartup("22222222222222222222222222222222", "77")
	if err != nil {
		return err
	}
	if !ready {
		l.refusals++
		return errors.New("systemctl restart leshy.service: signal: killed")
	}
	l.kinds = append(l.kinds, leshyReloadPermitKindName(l.manager.currentLeshyReloadPermitKind()))
	if l.calls <= l.refuse {
		return errors.New("the restart did not complete")
	}
	l.restarted = true
	return nil
}

func (l *ownerChangeLeshy) ReadServiceIdentity() (StartupLeshyServiceIdentity, error) {
	identity := StartupLeshyServiceIdentity{
		Type: "exec", ControlGroup: "/system.slice/leshy.service", ActiveState: "active",
		BinaryPath: l.binary, ConfigPath: l.manager.leshyConfigPath,
		ExecStartArgs: []string{l.binary, l.manager.leshyConfigPath},
		InvocationID:  "11111111111111111111111111111111", MainPID: 4242,
	}
	if l.restarted {
		identity.InvocationID = "22222222222222222222222222222222"
	}
	return identity, nil
}

func (l *ownerChangeLeshy) ReadUnitJob() (id, jobType string, active bool, err error) {
	return "", "", false, nil
}

func (l *ownerChangeLeshy) ReadProcessIdentity(pid int) (StartupLeshyProcessIdentity, error) {
	return StartupLeshyProcessIdentity{
		PID: pid, StartTimeTicks: 9876, Cgroup: "0::/system.slice/leshy.service\n",
	}, nil
}

// managedOwnerWithoutRecords returns a live managed core whose owner role is
// managed but owns no bypass record, with the gate-asking Leshy installed.
func managedOwnerWithoutRecords(t *testing.T) (*Manager, *ownerChangeLeshy) {
	t.Helper()
	manager, _ := managedBypassManager(t)
	connectBypassRoles(t, manager, "one")
	if err := manager.SetBypassMode("one"); err != nil {
		t.Fatalf("SetBypassMode(one): %v", err)
	}
	if got := manager.selectedRoutes.RegistrySnapshot("one"); len(got) != 0 {
		t.Fatalf("the fixture already owns bypass records: %#v", got)
	}
	// A live managed core: the activation fence applies and the durable
	// journal directory exists, as in the packaged install.
	stateDir := filepath.Join(t.TempDir(), "state")
	manager.SetStateDir(stateDir)
	manager.mu.Lock()
	manager.managedSocket = "/run/kikimora/managed-test.sock"
	manager.managedActivationID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	manager.modeGeneration = 1
	manager.startupReady = true
	manager.mu.Unlock()
	dir := t.TempDir()
	binary := filepath.Join(dir, "leshy-test-binary")
	if err := os.WriteFile(binary, []byte("leshy test binary identity\n"), 0o700); err != nil {
		t.Fatalf("write fake Leshy binary: %v", err)
	}
	leshy := &ownerChangeLeshy{manager: manager, binary: binary}
	manager.SetLeshyReloadHook(leshy.reload)
	manager.SetStartupLeshyObserver(leshy)
	return manager, leshy
}

func assertOwnerChangeClean(t *testing.T, manager *Manager, wantOwner string) {
	t.Helper()
	if got := config.ReadBypassMode(manager.bypassConfigPath); got != wantOwner {
		t.Fatalf("durable bypass mode = %q, want %q", got, wantOwner)
	}
	manager.mu.Lock()
	fenced := manager.bypassTransition.Active
	quarantine := manager.policyAuthorityError
	blockers := len(manager.bypassHandoverBlockers)
	manager.mu.Unlock()
	if fenced || quarantine != "" || blockers != 0 {
		t.Fatalf("the change left authority pending: fence=%v quarantine=%q blockers=%d",
			fenced, quarantine, blockers)
	}
}

// A managed owner whose bypass registry is empty has no protected prefix to
// hand over, so no durable handover journal is written. The transition fence
// still closes route admission, so the Leshy startup gate answers the ordinary
// reload with "permit-absent" until systemd gives up; the rollback fails the
// same way and the policy authority stays quarantined until the next core
// start (R8A, row 11 after a disconnect, 2026-12-11).
func TestBypassOwnerWithoutRecordsChangesDefaultThroughItsOwnPermit(t *testing.T) {
	manager, leshy := managedOwnerWithoutRecords(t)

	if err := manager.SetBypassMode(config.BypassDirect); err != nil {
		t.Fatalf("SetBypassMode(direct) with no bypass record: %v", err)
	}
	if leshy.calls != 1 || leshy.refusals != 0 {
		t.Fatalf("Leshy reloads = %d with %d gate refusals, want 1 and 0", leshy.calls, leshy.refusals)
	}
	if len(leshy.kinds) != 1 || leshy.kinds[0] != "bypass-owner-without-records" {
		t.Fatalf("gate permits consumed = %v, want one bypass-owner-without-records", leshy.kinds)
	}
	assertOwnerChangeClean(t, manager, config.BypassDirect)
}

func TestBypassOwnerWithoutRecordsFixtureReloadStaysFenced(t *testing.T) {
	manager, _ := managedOwnerWithoutRecords(t)
	manager.SetStartupLeshyObserver(nil)

	calls := 0
	observedFence := false
	manager.reloadHook = func(context.Context) error {
		calls++
		snapshot := manager.Snapshot()
		observedFence = snapshot.ManagedMode && !snapshot.RouteAuthorityReady
		return nil
	}

	if err := manager.SetBypassMode(config.BypassDirect); err != nil {
		t.Fatalf("SetBypassMode(direct) with fixture Leshy: %v", err)
	}
	if calls != 1 || !observedFence {
		t.Fatalf("fixture reload calls=%d observed transition fence=%v, want one reload under the closed fence", calls, observedFence)
	}
	assertOwnerChangeClean(t, manager, config.BypassDirect)
}

// The rollback of the same change reloads Leshy a second time. It used to
// fall back to the ordinary reload, which the gate refused for the same
// reason, so a failed change left the authority quarantined.
func TestBypassOwnerWithoutRecordsRollbackReloadsThroughItsOwnPermit(t *testing.T) {
	manager, leshy := managedOwnerWithoutRecords(t)
	leshy.refuse = 1

	if err := manager.SetBypassMode(config.BypassDirect); err == nil {
		t.Fatal("SetBypassMode(direct) succeeded although its first reload did not complete")
	}
	if leshy.calls != 2 {
		t.Fatalf("Leshy reloads = %d, want a forward and a rollback reload", leshy.calls)
	}
	// The refused forward reload consumed its permit; the rollback prepared
	// and consumed a second one of the same kind.
	if len(leshy.kinds) != 2 || leshy.kinds[0] != "bypass-owner-without-records" || leshy.kinds[1] != "bypass-owner-without-records" {
		t.Fatalf("gate permits consumed = %v, want a forward and a rollback bypass-owner-without-records", leshy.kinds)
	}
	assertOwnerChangeClean(t, manager, "one")
}

// The preference of the active profile moves while the effective owner is
// already direct: there is no previous owner, so the change is no handover
// and never writes a journal. The fence is armed all the same, and the
// ordinary reload of this most ordinary change was refused by the gate
// exactly like the handover one (R8A, row 11 after a disconnect).
func TestProfileDefaultFromNoOwnerChangesThroughItsOwnPermit(t *testing.T) {
	manager, leshy := managedOwnerWithoutRecords(t)
	manager.configDir = t.TempDir()
	// An all-off runtime policy leaves the preference on the role while the
	// effective owner is direct.
	if err := manager.setEffectiveBypassModeForProfilePolicyLocked(context.Background(), "default", config.BypassDirect); err != nil {
		t.Fatalf("runtime-only direct policy: %v", err)
	}
	// The all-off policy is published and proven, as a completed
	// DisconnectAll leaves it.
	manager.mu.Lock()
	manager.desiredDefaultPolicyRequired = true
	manager.desiredDefaultPolicyProven = true
	manager.desiredDefaultPolicyProofState = manager.desiredDefaultPolicyProofStateLocked()
	manager.mu.Unlock()
	leshy.restarted = false
	leshy.calls = 0
	leshy.refusals = 0
	leshy.kinds = nil

	if err := manager.SetProfileDefault(context.Background(), "default", config.BypassDirect); err != nil {
		t.Fatalf("SetProfileDefault(direct) with no previous owner: %v", err)
	}
	if leshy.calls != 1 || leshy.refusals != 0 {
		t.Fatalf("Leshy reloads = %d with %d gate refusals, want 1 and 0", leshy.calls, leshy.refusals)
	}
	if len(leshy.kinds) != 1 || leshy.kinds[0] != "bypass-owner-without-records" {
		t.Fatalf("gate permits consumed = %v, want one bypass-owner-without-records", leshy.kinds)
	}
	assertOwnerChangeClean(t, manager, config.BypassDirect)
}
