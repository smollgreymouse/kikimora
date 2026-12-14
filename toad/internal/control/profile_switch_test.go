package control

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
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
			"\"\nmtu = 1380\nstate_dir = " + tomlString(filepath.Join(configDir, name)) + "\nprofiles = ["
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
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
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

func newBypassDrainReceiptJournal(t *testing.T) ProfileSwitchJournal {
	t.Helper()
	journal := newProfileSwitchTestJournal(t, ProfileSwitchPrepared)
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentDisconnectAll
	journal.FromProfile = "home"
	journal.ToProfile = "home"
	journal.FromDefault = "one"
	journal.ToDefault = config.BypassDirect
	journal.ConfiguredDefault = "one"
	journal.PreviousDesired = profileSwitchTestDesired("home", map[string]bool{"one": true})
	journal.TargetDesired = profileSwitchTestDesired("home", map[string]bool{"one": false})
	journal.StopRequest = &ProfileSwitchStopRequest{
		ID: strings.Repeat("b", 32), SwitchID: journal.ID,
		ActivationID: "activation", ModeGeneration: 1, Intent: "all_off",
	}
	prefix := netip.MustParsePrefix("203.0.113.11/32")
	source := routing.SelectedRouteIdentity{
		Table: routing.ManagedSelectedRouteTable, IfIndex: 4, Protocol: 4, Metric: 0, Scope: routing.ScopeLink,
	}
	park := routing.SelectedParkIdentity{
		Kind: routing.SelectedParkUnreachable, Table: routing.ManagedSelectedRouteTable,
		Protocol: 4, Metric: routing.ManagedParkMetric,
	}
	journal.BypassHandover = &BypassHandoverJournal{
		SourceRole: "one", TargetKind: routing.HandoverTargetDirect,
		ActivationID: "activation", ModeGeneration: 1, Zone: config.BypassList,
		SourceZone: "one", PermitRevision: 1, Outcome: BypassHandoverOutcomeDrainedAllOff,
		Entries: []BypassHandoverJournalEntry{{
			Prefix: prefix, Source: routing.SelectedDNS, SourceIdentity: source, ExpectedPark: park,
		}},
	}
	journal.DrainReceipt = &BypassDrainReceipt{
		Version: 1,
		Hold: routing.SelectedRouteHandoverHold{
			OperationID: journal.ID, OriginOperationID: journal.ID, StopRequestID: journal.StopRequest.ID,
			Revision: 2, ActivationID: "activation", ModeGeneration: 1,
			Zone: config.BypassList, SourceZone: "one", SourceRole: "one",
			TargetKind: routing.HandoverTargetDirect,
			Entries: []routing.SelectedRouteHandoverHoldEntry{{
				Prefix: prefix, Source: routing.SelectedDNS, SourceIdentity: source,
				ParkIdentity: park,
			}},
		},
		CheckpointWitnesses: []BypassDrainCheckpointWitness{{Role: "one", SHA256: strings.Repeat("a", 64)}},
	}
	return journal
}

func TestRebindBypassDrainReceiptHoldUsesCurrentPredecessor(t *testing.T) {
	journal := newBypassDrainReceiptJournal(t)
	previous := *journal.DrainReceipt
	previous.Hold.OperationID = strings.Repeat("c", 32)
	next := previous
	next.Hold.OperationID = strings.Repeat("d", 32)
	routes := newSelectedRoutesFake()
	manager := &SelectedRouteManager{routes: routes}

	if err := manager.rebindBypassDrainReceiptHold(context.Background(), previous, next); err != nil {
		t.Fatalf("rebind the hold from its current predecessor: %v", err)
	}

	routes.mu.Lock()
	got := routes.lastHoldPrevious
	routes.mu.Unlock()
	if got == nil || got.OperationID != previous.Hold.OperationID || got.OperationID == previous.Hold.OriginOperationID {
		t.Fatalf("rebind predecessor = %#v; want current receipt operation %q, distinct from origin %q", got, previous.Hold.OperationID, previous.Hold.OriginOperationID)
	}
}

func TestBypassDrainReceiptCarriesExactProofAcrossSuccessorJournal(t *testing.T) {
	journal := newBypassDrainReceiptJournal(t)
	if err := WriteProfileSwitchJournal(t.TempDir(), journal); err != nil {
		t.Fatalf("write origin drain receipt: %v", err)
	}

	successor := journal
	successor.ID, _ = NewProfileSwitchID()
	successor.BypassHandover = nil
	successor.StopRequest = &ProfileSwitchStopRequest{}
	*successor.StopRequest = *journal.StopRequest
	successor.StopRequest.SwitchID = successor.ID
	receipt := *journal.DrainReceipt
	receipt.Hold.OperationID = successor.ID
	successor.DrainReceipt = &receipt
	if err := WriteProfileSwitchJournal(t.TempDir(), successor); err != nil {
		t.Fatalf("write successor with the retained drain receipt: %v", err)
	}

	for name, mutate := range map[string]func(*ProfileSwitchJournal){
		"missing inventory witness": func(j *ProfileSwitchJournal) { j.DrainReceipt.CheckpointWitnesses = nil },
		"narrowed native keys":      func(j *ProfileSwitchJournal) { j.DrainReceipt.Hold.Entries = nil },
		"wrong stop identity":       func(j *ProfileSwitchJournal) { j.DrainReceipt.Hold.StopRequestID = strings.Repeat("c", 32) },
		"wrong owner id":            func(j *ProfileSwitchJournal) { j.DrainReceipt.Hold.OperationID = strings.Repeat("d", 32) },
	} {
		broken := successor
		copyReceipt := *successor.DrainReceipt
		copyReceipt.Hold.Entries = append([]routing.SelectedRouteHandoverHoldEntry(nil), successor.DrainReceipt.Hold.Entries...)
		copyReceipt.CheckpointWitnesses = append([]BypassDrainCheckpointWitness(nil), successor.DrainReceipt.CheckpointWitnesses...)
		broken.DrainReceipt = &copyReceipt
		mutate(&broken)
		if err := WriteProfileSwitchJournal(t.TempDir(), broken); err == nil {
			t.Errorf("%s: malformed drain receipt was accepted", name)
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

func TestRuntimeOnlyAggregateRecoveryUsesDurableDesiredIntent(t *testing.T) {
	configDir, _, bypassPath := writeProfileSwitchFixture(t)
	if err := config.WriteBypassMode(bypassPath, "two"); err != nil {
		t.Fatal(err)
	}
	previous := profileSwitchTestDesired("work", map[string]bool{"one": false, "two": true})
	target := profileSwitchTestDesired("work", map[string]bool{"one": false, "two": false})
	for _, test := range []struct {
		name    string
		persist PersistedDesiredState
		want    PersistedDesiredState
	}{
		{name: "before durable all-off commit", persist: previous, want: previous},
		{name: "after durable all-off commit", persist: target, want: target},
	} {
		t.Run(test.name, func(t *testing.T) {
			testStateDir := t.TempDir()
			store := FileDesiredStateStore{Path: filepath.Join(testStateDir, "desired.json")}
			if err := store.Save(context.Background(), test.persist); err != nil {
				t.Fatal(err)
			}
			id, err := NewProfileSwitchID()
			if err != nil {
				t.Fatal(err)
			}
			requestID, err := NewProfileSwitchID()
			if err != nil {
				t.Fatal(err)
			}
			journal := ProfileSwitchJournal{
				Schema:            ProfileSwitchJournalSchema,
				Operation:         ProfileSwitchOperation,
				Intent:            ProfileSwitchIntentDisconnectAll,
				Phase:             ProfileSwitchBypassInProgress,
				ID:                id,
				FromProfile:       "work",
				ToProfile:         "work",
				FromDefault:       "two",
				ToDefault:         config.BypassDirect,
				ConfiguredDefault: "two",
				PreviousDesired:   previous,
				TargetDesired:     target,
				StopRequest:       &ProfileSwitchStopRequest{ID: requestID, SwitchID: id, Intent: "all_off"},
			}
			if err := WriteProfileSwitchJournal(testStateDir, journal); err != nil {
				t.Fatal(err)
			}
			if err := RecoverProfileSwitchJournal(context.Background(), testStateDir, configDir, bypassPath, store); err != nil {
				t.Fatalf("recover: %v", err)
			}
			got, err := store.Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !persistedDesiredStatesEqual(got, test.want) {
				t.Fatalf("recovered desired state = %+v, want %+v", got, test.want)
			}
			configured, err := config.ReadBypassModeStrict(bypassPath)
			if err != nil {
				t.Fatal(err)
			}
			if configured != "two" {
				t.Fatalf("recovery changed configured bypass.conf: %q", configured)
			}
			if _, exists, err := ReadProfileSwitchJournal(testStateDir); err != nil || !exists {
				t.Fatalf("route-bearing disconnect journal was not preserved: exists=%v err=%v", exists, err)
			}
		})
	}
}

func TestDirectOwnerConnectRoleRecoveryKeepsJournalForScopedStartupProof(t *testing.T) {
	for _, targetSide := range []bool{true, false} {
		name := "previous-desired"
		if targetSide {
			name = "target-desired"
		}
		t.Run(name, func(t *testing.T) {
			configDir, stateDir, bypassPath := writeProfileSwitchFixture(t)
			if err := config.WriteProfileDefaults(configDir, config.ProfileDefaults{
				Profiles: map[string]string{"work": "two"},
			}); err != nil {
				t.Fatal(err)
			}
			if err := config.WriteBypassMode(bypassPath, "two"); err != nil {
				t.Fatal(err)
			}
			journal := newProfileSwitchTestJournal(t, ProfileSwitchBypassInProgress)
			journal.Operation = ProfileSwitchOperation
			journal.Intent = ProfileSwitchIntentConnectRole
			journal.FromProfile, journal.ToProfile = "work", "work"
			journal.FromDefault, journal.ToDefault = config.BypassDirect, "two"
			journal.ConfiguredDefault = "two"
			journal.PreviousDesired = profileSwitchTestDesired("work", map[string]bool{"one": false, "two": false})
			journal.TargetDesired = profileSwitchTestDesired("work", map[string]bool{"one": false, "two": true})
			if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
				t.Fatal(err)
			}
			store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
			wantDesired := journal.PreviousDesired
			if targetSide {
				wantDesired = journal.TargetDesired
			}
			if err := store.Save(context.Background(), wantDesired); err != nil {
				t.Fatal(err)
			}

			if err := RecoverProfileSwitchJournal(context.Background(), stateDir, configDir, bypassPath, store); err != nil {
				t.Fatal(err)
			}
			got, exists, err := ReadProfileSwitchJournal(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			if !exists || got.ID != journal.ID || got.BypassHandover != nil {
				t.Fatalf("recovery journal = (%+v, exists=%t), want original direct-to-owner journal %s retained without BypassHandover", got, exists, journal.ID)
			}
			if !persistedDesiredStatesEqual(wantDesired, func() PersistedDesiredState {
				loaded, loadErr := store.Load(context.Background())
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				return loaded
			}()) {
				t.Fatal("recovery changed the exact durable desired side")
			}
		})
	}
}

func TestDirectOwnerConnectRoleStartupRetainsJournalWhenFenceChanges(t *testing.T) {
	manager := newProfileTestManager(t, &fakeLauncher{}, "one", "two")
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	bypassPath := filepath.Join(root, "bypass.conf")
	if err := config.WriteBypassMode(bypassPath, "two"); err != nil {
		t.Fatal(err)
	}
	journal := newProfileSwitchTestJournal(t, ProfileSwitchBypassInProgress)
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentConnectRole
	journal.FromProfile, journal.ToProfile = "work", "work"
	journal.FromDefault, journal.ToDefault = config.BypassDirect, "two"
	journal.ConfiguredDefault = "two"
	journal.PreviousDesired = profileSwitchTestDesired("work", map[string]bool{"one": false, "two": false})
	journal.TargetDesired = profileSwitchTestDesired("work", map[string]bool{"one": false, "two": true})
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatal(err)
	}
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	if err := store.Save(context.Background(), journal.TargetDesired); err != nil {
		t.Fatal(err)
	}
	manager.stateDir = stateDir
	manager.bypassConfigPath = bypassPath
	manager.SetDesiredStateStore(store)
	const activationID = "0123456789abcdef0123456789abcdef"
	manager.mu.Lock()
	manager.startupConnectRoleJournalID = journal.ID
	manager.managedActivationID = activationID
	manager.configuredBypassOwner = "two"
	manager.bypassMode = "two"
	manager.bypassModeLoaded = true
	manager.compositionTransition = compositionTransition{
		Active: true, ID: journal.ID, Kind: journal.Intent, Intent: journal.Intent,
		From: journal.FromProfile, To: journal.ToProfile,
		FromDefault: journal.FromDefault, ToDefault: journal.ToDefault,
		PreviousDesired: clonePersistedDesiredState(journal.PreviousDesired),
		TargetDesired:   clonePersistedDesiredState(journal.TargetDesired),
	}
	manager.bypassTransition = bypassTransition{
		Active: true, To: journal.ToDefault, OperationID: journal.ID, ActivationID: activationID,
	}
	manager.mu.Unlock()
	manager.reloadHook = func(context.Context) error {
		manager.mu.Lock()
		manager.bypassTransition.To = config.BypassDirect
		manager.mu.Unlock()
		return nil
	}

	if _, err := manager.CompleteStartupDirectOwnerConnectRole(context.Background()); err == nil {
		t.Fatal("startup completion accepted a changed bypass fence")
	}
	if got, exists, err := ReadProfileSwitchJournal(stateDir); err != nil || !exists || got.ID != journal.ID {
		t.Fatalf("startup removed or changed the unproven journal: got=(%+v, exists=%t), err=%v", got, exists, err)
	}
}

func TestDirectOwnerConnectAllPromotionUsesOneFenceIdentity(t *testing.T) {
	journal := newProfileSwitchTestJournal(t, ProfileSwitchBypassCommitted)
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentConnectAll
	journal.FromProfile, journal.ToProfile = "work", "work"
	journal.FromDefault, journal.ToDefault = config.BypassDirect, "two"
	journal.ConfiguredDefault = "two"
	journal.PreviousDesired = profileSwitchTestDesired("work", map[string]bool{"one": false, "two": false})
	journal.TargetDesired = profileSwitchTestDesired("work", map[string]bool{"one": true, "two": true})
	composition := compositionTransition{
		Active: true, ID: journal.ID, Kind: journal.Intent, Intent: journal.Intent,
		From: journal.FromProfile, To: journal.ToProfile,
		FromDefault: journal.FromDefault, ToDefault: journal.ToDefault,
		PreviousDesired: clonePersistedDesiredState(journal.PreviousDesired),
		TargetDesired:   clonePersistedDesiredState(journal.TargetDesired),
	}

	manager := newProfileTestManager(t, &fakeLauncher{}, "one", "two")
	const activationID = "0123456789abcdef0123456789abcdef"
	manager.mu.Lock()
	manager.managedActivationID = activationID
	manager.beginBypassTransitionLocked("", journal.ToDefault)
	transition := manager.bypassTransition
	transitionEpoch := manager.bypassTransitionEpoch
	manager.mu.Unlock()

	if !directOwnerConnectRoleFenceMatches(journal, composition, transition, transitionEpoch, activationID, true, bypassTransitionIdentity{}) {
		t.Fatal("the first reload rejected the active fence created by beginBypassTransitionLocked")
	}
	identity := directOwnerConnectRoleFenceIdentity(transition, transitionEpoch)
	if !directOwnerConnectRoleFenceMatches(journal, composition, transition, transitionEpoch, activationID, true, identity) {
		t.Fatal("ConnectAll promotion rejected the same first-reload fence identity")
	}

	tests := []struct {
		name        string
		journal     ProfileSwitchJournal
		composition compositionTransition
		transition  bypassTransition
		epoch       uint64
		expected    bypassTransitionIdentity
	}{
		{name: "internal direct spelling", journal: journal, composition: composition, transition: func() bypassTransition { v := transition; v.From = config.BypassDirect; return v }(), epoch: transitionEpoch},
		{name: "foreign journal id", journal: journal, composition: func() compositionTransition { v := composition; v.ID = "ffffffffffffffffffffffffffffffff"; return v }(), transition: transition, epoch: transitionEpoch},
		{name: "foreign target", journal: journal, composition: composition, transition: func() bypassTransition { v := transition; v.To = "one"; return v }(), epoch: transitionEpoch},
		{name: "foreign source owner", journal: func() ProfileSwitchJournal { v := journal; v.FromDefault = "one"; return v }(), composition: composition, transition: transition, epoch: transitionEpoch},
		{name: "foreign transition token", journal: journal, composition: composition, transition: transition, epoch: transitionEpoch, expected: bypassTransitionIdentity{OperationID: transition.OperationID + "-other"}},
		{name: "foreign generation", journal: journal, composition: composition, transition: transition, epoch: transitionEpoch, expected: bypassTransitionIdentity{Epoch: transitionEpoch + 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if directOwnerConnectRoleFenceMatches(tt.journal, tt.composition, tt.transition, tt.epoch, activationID, true, tt.expected) {
				t.Fatal("accepted a fence that does not match the durable ConnectAll identity")
			}
		})
	}
}

func TestConnectAllPromotionPublicationIdentityBindsRuntimeGeneration(t *testing.T) {
	identity := connectAllPromotionPublicationIdentity{
		Role: "fra-amnwg", Zone: "fra-amnwg", Interface: "amneziawg2",
		PublicationGeneration: 19, ToadGeneration: 23,
	}
	runtime := core.RoleRuntime{
		ToadGeneration: identity.ToadGeneration,
		Publication: leshy.PublicationState{
			Published: true, Zone: identity.Zone, Interface: identity.Interface,
			Generation: identity.PublicationGeneration,
		},
	}
	if !connectAllPromotionPublicationMatches(identity.Role, runtime, identity) {
		t.Fatal("the exact prepared publication identity was rejected")
	}

	tests := []struct {
		name     string
		runtime  core.RoleRuntime
		identity connectAllPromotionPublicationIdentity
	}{
		{
			name: "changed Toad generation with same interface and publication generation",
			runtime: func() core.RoleRuntime {
				changed := runtime
				changed.ToadGeneration++
				return changed
			}(),
			identity: identity,
		},
		{
			name:    "changed publication generation",
			runtime: runtime,
			identity: func() connectAllPromotionPublicationIdentity {
				changed := identity
				changed.PublicationGeneration++
				return changed
			}(),
		},
		{
			name:    "changed interface",
			runtime: runtime,
			identity: func() connectAllPromotionPublicationIdentity {
				changed := identity
				changed.Interface = "other0"
				return changed
			}(),
		},
		{
			name: "withdrawn publication",
			runtime: func() core.RoleRuntime {
				changed := runtime
				changed.Publication.Published = false
				return changed
			}(),
			identity: identity,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if connectAllPromotionPublicationMatches(identity.Role, tt.runtime, tt.identity) {
				t.Fatal("accepted a changed prepared publication identity")
			}
		})
	}
}

func TestConnectAllPromotionConfigSnapshotMatchesRenderedRoutingLists(t *testing.T) {
	const role, zone = "two", "two"
	publicationDir := filepath.Join(t.TempDir(), "vpn")
	roleZones := map[string]string{role: zone}
	var populatedZones []config.LeshyZoneSpec
	var populatedConfig []byte

	for _, tc := range []struct {
		name         string
		list         *string
		wantRoleZone bool
	}{
		{name: "absent list"},
		{name: "empty list", list: func() *string { value := "# intentionally empty\n"; return &value }()},
		{name: "non-empty list", list: func() *string { value := "example.org\n"; return &value }(), wantRoleZone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routingDir := t.TempDir()
			if tc.list != nil {
				if err := config.WriteRoutingList(routingDir, role, *tc.list); err != nil {
					t.Fatal(err)
				}
			}
			zones, err := config.BuildLeshyZonesForRoles(routingDir, publicationDir, role, roleZones)
			if err != nil {
				t.Fatal(err)
			}
			generated, err := config.RenderLeshyConfig(config.LeshyServer{}, zones)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateConnectAllPromotionConfigSnapshot(generated, generated, zones, role, zone, publicationDir); err != nil {
				t.Fatalf("valid rendered snapshot rejected: %v", err)
			}
			roleZoneCount := 0
			for _, candidate := range zones {
				if candidate.Name == zone && len(candidate.Domains)+len(candidate.Patterns)+len(candidate.StaticRoutes) > 0 {
					roleZoneCount++
				}
			}
			if got := roleZoneCount == 1; got != tc.wantRoleZone {
				t.Fatalf("rendered role zone present = %v, want %v", got, tc.wantRoleZone)
			}
			if tc.wantRoleZone {
				populatedZones = zones
				populatedConfig = generated
			}
		})
	}

	if len(populatedZones) == 0 || len(populatedConfig) == 0 {
		t.Fatal("the non-empty routing-list case did not produce its target zone")
	}

	// An installed file that omits the role zone required by the current
	// non-empty list is stale even if its bypass target is otherwise correct.
	emptyDir := t.TempDir()
	emptyZones, err := config.BuildLeshyZonesForRoles(emptyDir, publicationDir, role, roleZones)
	if err != nil {
		t.Fatal(err)
	}
	staleConfig, err := config.RenderLeshyConfig(config.LeshyServer{}, emptyZones)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateConnectAllPromotionConfigSnapshot(staleConfig, populatedConfig, populatedZones, role, zone, publicationDir); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("stale render without the required role zone error = %v", err)
	}

	for _, tc := range []struct {
		name      string
		mutate    func([]config.LeshyZoneSpec) []config.LeshyZoneSpec
		wantError string
	}{
		{
			name: "missing bypass",
			mutate: func(zones []config.LeshyZoneSpec) []config.LeshyZoneSpec {
				out := make([]config.LeshyZoneSpec, 0, len(zones))
				for _, candidate := range zones {
					if candidate.Name != config.BypassList {
						out = append(out, candidate)
					}
				}
				return out
			},
			wantError: "contains 0 bypass zones",
		},
		{
			name: "duplicate bypass",
			mutate: func(zones []config.LeshyZoneSpec) []config.LeshyZoneSpec {
				out := append([]config.LeshyZoneSpec(nil), zones...)
				for _, candidate := range zones {
					if candidate.Name == config.BypassList {
						out = append(out, candidate)
						break
					}
				}
				return out
			},
			wantError: "contains 2 bypass zones",
		},
		{
			name: "wrong bypass target",
			mutate: func(zones []config.LeshyZoneSpec) []config.LeshyZoneSpec {
				out := append([]config.LeshyZoneSpec(nil), zones...)
				for i := range out {
					if out[i].Name == config.BypassList {
						out[i].RouteTarget = "/run/kikimora/leshy/vpn/foreign.dev"
					}
				}
				return out
			},
			wantError: "generated bypass zone targets",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zones := tc.mutate(populatedZones)
			generated, err := config.RenderLeshyConfig(config.LeshyServer{}, zones)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateConnectAllPromotionConfigSnapshot(generated, generated, zones, role, zone, publicationDir); err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("invalid render error = %v, want substring %q", err, tc.wantError)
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
	// DisconnectAll has R8B interruption semantics and is tested separately; it
	// is the one policy operation that supersedes this transition token.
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
