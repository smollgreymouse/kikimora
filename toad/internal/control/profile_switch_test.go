package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W4.4 gates: the profile-switch journal is the durable record of one A->B
// change, and its recovery rules decide whether an interrupted switch rolls
// back to A or forward to B.

func profileSwitchTestDesired(profile string, roles map[string]bool) PersistedDesiredState {
	return PersistedDesiredState{
		Schema:        DesiredStateSchema,
		ActiveProfile: profile,
		Roles:         roles,
	}
}

func newProfileSwitchTestJournal(t *testing.T, phase ProfileSwitchPhase) ProfileSwitchJournal {
	t.Helper()
	id, err := NewProfileSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	return ProfileSwitchJournal{
		Schema:          ProfileSwitchJournalSchema,
		Phase:           phase,
		ID:              id,
		FromProfile:     "home",
		ToProfile:       "work",
		FromDefault:     "one",
		ToDefault:       "two",
		PreviousDesired: profileSwitchTestDesired("home", map[string]bool{"one": true, "two": false}),
		TargetDesired:   profileSwitchTestDesired("work", map[string]bool{"one": false, "two": true}),
	}
}

// writeProfileSwitchFixture lays out the composition the journal refers to:
// two roles, a declared "work" profile, and role "one" in "home".
func writeProfileSwitchFixture(t *testing.T) (configDir, stateDir, bypassPath string) {
	t.Helper()
	configDir = t.TempDir()
	stateDir = t.TempDir()
	bypassPath = filepath.Join(t.TempDir(), "bypass.conf")
	for name, profiles := range map[string]string{
		"one": "home\nwork\n",
		"two": "work\n",
	} {
		path := filepath.Join(configDir, name+".toml")
		body := "name = \"" + name + "\"\nprotocol = \"openconnect\"\ninterface = \"toad-" + name +
			"\"\nmtu = 1380\nstate_dir = \"" + filepath.Join(configDir, name) + "\"\nprofiles = ["
		first := true
		for _, profile := range strings.Fields(profiles) {
			if !first {
				body += ", "
			}
			body += "\"" + profile + "\""
			first = false
		}
		body += "]\n[openconnect]\ngateway = \"vpn.example.com\"\nusername = \"operator\"\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles.list"), []byte("work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return configDir, stateDir, bypassPath
}

func TestProfileSwitchJournalRoundTripsAndRejectsMalformedRecords(t *testing.T) {
	stateDir := t.TempDir()
	journal := newProfileSwitchTestJournal(t, ProfileSwitchPrepared)
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatal(err)
	}
	loaded, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("a written journal must be readable")
	}
	if loaded.ID != journal.ID || loaded.Phase != journal.Phase {
		t.Fatalf("loaded journal = %+v, want id %s phase %s", loaded, journal.ID, journal.Phase)
	}
	// The journal is profile policy, not developer data: 0600.
	info, err := os.Stat(ProfileSwitchJournalPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("journal mode = %o, want 600", perm)
	}

	// Every validation rule must fail closed rather than be interpreted.
	for name, mutate := range map[string]func(*ProfileSwitchJournal){
		"unknown phase":    func(j *ProfileSwitchJournal) { j.Phase = "halfway" },
		"short id":         func(j *ProfileSwitchJournal) { j.ID = "abc" },
		"uppercase id":     func(j *ProfileSwitchJournal) { j.ID = strings.ToUpper(j.ID) },
		"same profile":     func(j *ProfileSwitchJournal) { j.ToProfile = j.FromProfile },
		"bad from profile": func(j *ProfileSwitchJournal) { j.FromProfile = "bad name" },
		"bad mode":         func(j *ProfileSwitchJournal) { j.FromDefault = "not a role" },
		"empty roles":      func(j *ProfileSwitchJournal) { j.TargetDesired.Roles = nil },
		"wrong schema":     func(j *ProfileSwitchJournal) { j.PreviousDesired.Schema = 7 },
	} {
		broken := journal
		mutate(&broken)
		if err := WriteProfileSwitchJournal(t.TempDir(), broken); err == nil {
			t.Fatalf("%s: a malformed journal must be rejected", name)
		}
	}
}

func TestMarkProfileSwitchPhaseIgnoresStaleID(t *testing.T) {
	stateDir := t.TempDir()
	journal := newProfileSwitchTestJournal(t, ProfileSwitchPrepared)
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatal(err)
	}
	if err := MarkProfileSwitchPhase(stateDir, strings.Repeat("0", 32), ProfileSwitchBypassCommitted); err != nil {
		t.Fatalf("a stale id must be a no-op, got %v", err)
	}
	loaded, _, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Phase != ProfileSwitchPrepared {
		t.Fatalf("a stale phase mark changed the journal to %q", loaded.Phase)
	}
	if err := MarkProfileSwitchPhase(stateDir, journal.ID, ProfileSwitchBypassInProgress); err != nil {
		t.Fatal(err)
	}
	loaded, _, err = ReadProfileSwitchJournal(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Phase != ProfileSwitchBypassInProgress {
		t.Fatalf("phase = %q, want bypass_in_progress", loaded.Phase)
	}
}

// TestProfileSwitchRecoveryRollsBackPreparedPhase: a crash in the prepared
// phase restores PreviousDesired even when the target intent was already
// persisted (the contract allows that prewrite).
func TestProfileSwitchRecoveryRollsBackPreparedPhase(t *testing.T) {
	configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
	journal := newProfileSwitchTestJournal(t, ProfileSwitchPrepared)
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	// The target intent is already durable, as phase C may write it first.
	if err := store.Save(context.Background(), journal.TargetDesired); err != nil {
		t.Fatal(err)
	}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatal(err)
	}
	if err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if restored.ActiveProfile != "home" || restored.Roles["two"] {
		t.Fatalf("prepared-phase recovery = %+v, want the previous composition", restored)
	}
	if _, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || exists {
		t.Fatalf("the consumed journal must be gone (exists=%v err=%v)", exists, err)
	}
}

// TestProfileSwitchRecoveryBypassInProgressFollowsStrictOwner pins the only
// decision the in-progress phase is allowed to make.
func TestProfileSwitchRecoveryBypassInProgressFollowsStrictOwner(t *testing.T) {
	for _, tc := range []struct {
		name         string
		strictOwner  string
		wantProfile  string
		wantRoleTwo  bool
		wantStartErr bool
	}{
		{name: "old owner rolls back", strictOwner: "one", wantProfile: "home", wantRoleTwo: false},
		{name: "new owner rolls forward", strictOwner: "two", wantProfile: "work", wantRoleTwo: true},
		{name: "neither owner fails closed", strictOwner: config.BypassDirect, wantStartErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
			if err := config.WriteBypassMode(bypassPath, tc.strictOwner); err != nil {
				t.Fatal(err)
			}
			journal := newProfileSwitchTestJournal(t, ProfileSwitchBypassInProgress)
			store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
			if err := store.Save(context.Background(), journal.TargetDesired); err != nil {
				t.Fatal(err)
			}
			if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
				t.Fatal(err)
			}
			err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store)
			if tc.wantStartErr {
				if err == nil {
					t.Fatal("an owner that is neither side of the switch must fail startup closed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			restored, loadErr := store.Load(context.Background())
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if restored.ActiveProfile != tc.wantProfile {
				t.Fatalf("recovered profile = %q, want %q", restored.ActiveProfile, tc.wantProfile)
			}
			if restored.Roles["two"] != tc.wantRoleTwo {
				t.Fatalf("recovered role two = %v, want %v", restored.Roles["two"], tc.wantRoleTwo)
			}
		})
	}
}

// TestProfileSwitchRecoveryCommittedPhasesRollForward: once the handover is
// committed the switch is final; recovery never rolls traffic back to A.
func TestProfileSwitchRecoveryCommittedPhasesRollForward(t *testing.T) {
	for _, phase := range []ProfileSwitchPhase{ProfileSwitchBypassCommitted, ProfileSwitchDesiredCommitted} {
		t.Run(string(phase), func(t *testing.T) {
			configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
			if err := config.WriteBypassMode(bypassPath, "two"); err != nil {
				t.Fatal(err)
			}
			journal := newProfileSwitchTestJournal(t, phase)
			store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
			// A crash may leave the previous intent on disk; recovery must
			// overwrite it with the target.
			if err := store.Save(context.Background(), journal.PreviousDesired); err != nil {
				t.Fatal(err)
			}
			if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
				t.Fatal(err)
			}
			if err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store); err != nil {
				t.Fatal(err)
			}
			restored, err := store.Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if restored.ActiveProfile != "work" || !restored.Roles["two"] {
				t.Fatalf("committed-phase recovery = %+v, want the target composition", restored)
			}
		})
	}
}

// TestProfileSwitchRecoveryRejectsImpossibleIdentity: a journal naming roles
// or profiles that are not on disk is a hard startup error.
func TestProfileSwitchRecoveryRejectsImpossibleIdentity(t *testing.T) {
	for name, mutate := range map[string]func(*ProfileSwitchJournal){
		"missing target profile": func(j *ProfileSwitchJournal) { j.ToProfile = "ghost" },
		"role outside profile":   func(j *ProfileSwitchJournal) { j.ToDefault = "one" },
	} {
		t.Run(name, func(t *testing.T) {
			configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
			journal := newProfileSwitchTestJournal(t, ProfileSwitchBypassInProgress)
			mutate(&journal)
			store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
			if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
				t.Fatal(err)
			}
			if err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store); err == nil {
				t.Fatal("an impossible journal identity must fail startup")
			}
		})
	}
}

// TestProfileSwitchStagesAndRollsBackUnreadyTarget: the switch stages the
// target default, waits for it to become healthy, and — when it never does —
// rolls the whole thing back to the previous composition with the journal
// consumed. This is the phase-A/B rollback path of 09G-W4.4 against the real
// manager (a wire-level "target becomes healthy" assertion belongs to the
// Layer-C real-core suites, where a fake Toad can answer Validate).
func TestProfileSwitchStagesAndRollsBackUnreadyTarget(t *testing.T) {
	manager := newProfileTestManager(t, &fakeLauncher{}, "one", "two")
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
	// The production window is 30s; the hermetic manager never validates a
	// Toad, so the test shortens it to prove the bounded-failure path fast.
	manager.profileSwitchDeadline = 150 * time.Millisecond
	createWorkProfile(t, manager, "two")

	if err := manager.SetProfileDefault(context.Background(), "work", "two"); err != nil {
		t.Fatalf("SetProfileDefault(work, two): %v", err)
	}
	// The target cannot reach the healthy state in this hermetic environment,
	// so the switch must fail closed — and leave A exactly as it was.
	err := manager.SetActiveProfile("work")
	if err == nil {
		t.Fatal("a target that never becomes ready must fail the switch")
	}
	if !strings.Contains(err.Error(), "not ready") && !strings.Contains(err.Error(), "warm-ready") {
		t.Fatalf("unexpected switch error: %v", err)
	}

	snapshot := manager.Snapshot()
	if snapshot.ActiveProfile != "default" {
		t.Fatalf("active profile = %q after the failed switch, want default", snapshot.ActiveProfile)
	}
	if got := manager.BypassMode(); got != config.BypassDirect {
		t.Fatalf("effective default = %q after the failed switch, want direct", got)
	}
	if got := manager.ProfileDefault("work"); got != "two" {
		t.Fatalf("the inactive profile preference must survive the failed switch, got %q", got)
	}
	if snapshot.CompositionTransition.Active {
		t.Fatal("a failed switch must release the composition transition")
	}
	if _, exists, journalErr := ReadProfileSwitchJournal(manager.stateDir); journalErr != nil || exists {
		t.Fatalf("the rolled-back journal must be gone (exists=%v err=%v)", exists, journalErr)
	}
	if enabled, hasProcess := roleFlags(manager, "two"); enabled || hasProcess {
		t.Fatal("the failed warmup left the target desired or running")
	}
	// The durable intent is still the previous profile: a restart must not
	// resurrect the failed target.
	desired, loadErr := FileDesiredStateStore{Path: filepath.Join(manager.stateDir, "desired.json")}.Load(context.Background())
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if desired.ActiveProfile != "default" {
		t.Fatalf("durable desired profile = %q after the rollback, want default", desired.ActiveProfile)
	}
	if desired.Roles["two"] {
		t.Fatal("the durable desired state kept the failed target enabled")
	}
}

// TestProfileSwitchRejectsConcurrentPolicyMutations: while the transition
// token is held, every other policy mutation is refused with zero mutation.
func TestProfileSwitchRejectsConcurrentPolicyMutations(t *testing.T) {
	manager := newProfileTestManager(t, &fakeLauncher{}, "one", "two")
	createWorkProfile(t, manager, "one", "two")

	manager.mu.Lock()
	id, err := manager.beginCompositionTransitionLocked("default", "work", "")
	manager.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		manager.mu.Lock()
		manager.clearCompositionTransitionLocked(id)
		manager.mu.Unlock()
	}()

	before := manager.Snapshot()
	if err := manager.SetProfileDefault(context.Background(), "work", "direct"); !isSwitchInProgress(err) {
		t.Fatalf("SetProfileDefault during a switch = %v, want the designed rejection", err)
	}
	if _, err := manager.CreateProfile("other", nil); !isSwitchInProgress(err) {
		t.Fatalf("CreateProfile during a switch = %v, want the designed rejection", err)
	}
	if err := manager.SetProfileRoles("work", []string{"one"}); !isSwitchInProgress(err) {
		t.Fatalf("SetProfileRoles during a switch = %v, want the designed rejection", err)
	}
	if _, err := manager.SetTunnelProfiles("two", []string{"default"}); !isSwitchInProgress(err) {
		t.Fatalf("SetTunnelProfiles during a switch = %v, want the designed rejection", err)
	}
	if err := manager.SetBypassMode("two"); !isSwitchInProgress(err) {
		t.Fatalf("SetBypassMode during a switch = %v, want the designed rejection", err)
	}
	if err := manager.DisconnectAll(); !isSwitchInProgress(err) {
		t.Fatalf("DisconnectAll during a switch = %v, want the designed rejection", err)
	}
	if err := manager.DisconnectRole("one"); !isSwitchInProgress(err) {
		t.Fatalf("DisconnectRole during a switch = %v, want the designed rejection", err)
	}
	// 09G-W4.4: the connect paths are policy transactions as well.
	if err := manager.ConnectRole(context.Background(), "one"); !isSwitchInProgress(err) {
		t.Fatalf("ConnectRole during a switch = %v, want the designed rejection", err)
	}
	if err := manager.ConnectAll(context.Background()); !isSwitchInProgress(err) {
		t.Fatalf("ConnectAll during a switch = %v, want the designed rejection", err)
	}
	after := manager.Snapshot()
	if after.ActiveProfile != before.ActiveProfile ||
		after.ProfileDefaults["work"] != before.ProfileDefaults["work"] ||
		after.Revision != before.Revision {
		t.Fatal("a rejected mutation changed the composition")
	}
}

// TestProfileSwitchStagingDecision: only a target that is NOT already part of
// the running composition is staged. An already-running shared role keeps its
// publication and is used as it is, so the switch does not tear down live
// traffic to re-prove it.
func TestProfileSwitchStagingDecision(t *testing.T) {
	manager := newProfileTestManager(t, &fakeLauncher{}, "one", "two")
	root := t.TempDir()
	manager.bypassConfigPath = filepath.Join(root, "bypass.conf")
	manager.leshyConfigPath = filepath.Join(root, "config.toml")
	manager.routingDir = filepath.Join(root, "domains")
	manager.reloadHook = func(context.Context) error { return nil }
	createWorkProfile(t, manager, "one", "two")

	manager.mu.Lock()
	staged, err := manager.stagedTargetRoleLocked(config.BypassDirect)
	manager.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if staged {
		t.Fatal("direct is never a staged role")
	}

	// A disabled role must be staged: the switch starts and validates it
	// before it can own traffic.
	if err := manager.ConnectRole(context.Background(), "one"); err != nil {
		t.Fatalf("ConnectRole(one): %v", err)
	}
	waitRoleState(t, manager, "one", true, true)
	manager.mu.Lock()
	staged, err = manager.stagedTargetRoleLocked("one")
	manager.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if staged {
		t.Fatal("an already-running role must not be staged again")
	}

	// An unknown role is a hard error, never a silent direct.
	manager.mu.Lock()
	_, err = manager.stagedTargetRoleLocked("ghost")
	manager.mu.Unlock()
	if err == nil {
		t.Fatal("an unknown role must be rejected")
	}
}

// TestProfileSwitchFailureKeepsPreviousProfile: a target that cannot start
// leaves A fully active and consumes the journal.
func TestProfileSwitchFailureKeepsPreviousProfile(t *testing.T) {
	launcher := &failingForRoleLauncher{role: "two"}
	manager := newProfileTestManager(t, launcher, "one", "two")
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
	createWorkProfile(t, manager, "two")
	connectBypassRoles(t, manager, "one")
	waitRoleState(t, manager, "one", true, true)

	if err := manager.SetProfileDefault(context.Background(), "work", "two"); err != nil {
		t.Fatalf("SetProfileDefault(work, two): %v", err)
	}
	if err := manager.SetActiveProfile("work"); err == nil {
		t.Fatal("a target default that cannot start must fail the switch")
	}
	if got := manager.Snapshot().ActiveProfile; got != "default" {
		t.Fatalf("active profile = %q after the failed switch, want default", got)
	}
	if got := manager.BypassMode(); got != config.BypassDirect {
		t.Fatalf("effective default = %q after the failed switch, want direct", got)
	}
	snapshot := manager.Snapshot()
	if snapshot.CompositionTransition.Active {
		t.Fatal("a failed switch must release the composition transition")
	}
	if _, exists, err := ReadProfileSwitchJournal(manager.stateDir); err != nil || exists {
		t.Fatalf("the rolled-back journal must be gone (exists=%v err=%v)", exists, err)
	}
	if enabled, _ := roleFlags(manager, "two"); enabled {
		t.Fatal("the failed warmup left the target desired")
	}
}

// failingForRoleLauncher starts every role except one, which fails. It proves
// the switch's phase-A/B rollback without a real Toad.
type failingForRoleLauncher struct {
	role string
}

func (l *failingForRoleLauncher) Start(_ context.Context, path string) (Process, error) {
	if strings.Contains(filepath.Base(path), l.role) {
		return nil, errors.New("the target default refuses to start")
	}
	return &blockingProcess{done: make(chan struct{})}, nil
}

// blockingProcess is a launcher process that stays alive until stopped.
type blockingProcess struct {
	done     chan struct{}
	stopOnce func()
}

func (p *blockingProcess) Wait() error { <-p.done; return nil }

func (p *blockingProcess) Stop() error {
	select {
	case <-p.done:
	default:
		close(p.done)
	}
	return nil
}

// TestProfileSwitchReadinessDeadlineIsBounded proves the switch cannot hang on
// a target that never becomes healthy.
func TestProfileSwitchReadinessDeadlineIsBounded(t *testing.T) {
	if profileSwitchReadinessDeadline <= 0 || profileSwitchReadinessDeadline > time.Minute {
		t.Fatalf("the readiness deadline = %s, want a bounded user-action window", profileSwitchReadinessDeadline)
	}
}
