package control

import (
	"context"
	"crypto/sha256"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/platform"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

type startupAllOffSnapshotRouteManager struct {
	platform.RouteManager
	snapshot map[netip.Prefix][]routing.SelectedKernelRow
}

func (m startupAllOffSnapshotRouteManager) SnapshotSelectedRoutes(context.Context) (map[netip.Prefix][]routing.SelectedKernelRow, error) {
	return m.snapshot, nil
}

func TestValidateStartupAllOffJournalAcceptsOnlyProvenAllOff(t *testing.T) {
	const owner = "fra-amnwg"
	const activationID = "0123456789abcdef0123456789abcdef"
	const modeGeneration = 3
	desired := PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default",
		Roles: map[string]bool{owner: false},
	}

	if revision, err := validateStartupAllOffJournal(ProfileSwitchJournal{}, false, desired, owner, activationID, modeGeneration); err != nil || revision != 0 {
		t.Fatalf("no-journal all-off proof = (%d, %v), want (0, nil)", revision, err)
	}

	journal := ProfileSwitchJournal{
		Operation: ProfileSwitchOperation, Intent: ProfileSwitchIntentDisconnectAll,
		Schema: ProfileSwitchJournalSchema, Phase: ProfileSwitchBypassInProgress,
		ID: "0123456789abcdef0123456789abcdef", FromDefault: owner,
		ToDefault: config.BypassDirect, ConfiguredDefault: owner, TargetDesired: desired,
		BypassHandover: &BypassHandoverJournal{
			SourceRole: owner, TargetKind: routing.HandoverTargetDirect,
			ActivationID: activationID, ModeGeneration: modeGeneration,
			PermitRevision: 7, Outcome: BypassHandoverOutcomeDrainedAllOff,
		},
	}
	if revision, err := validateStartupAllOffJournal(journal, true, desired, owner, activationID, modeGeneration); err != nil || revision != 7 {
		t.Fatalf("journaled all-off proof = (%d, %v), want (7, nil)", revision, err)
	}

	liveDesired := clonePersistedDesiredState(desired)
	liveDesired.Roles[owner] = true
	if _, err := validateStartupAllOffJournal(ProfileSwitchJournal{}, false, liveDesired, owner, activationID, modeGeneration); err == nil {
		t.Fatal("accepted an all-off permit with a live desired role")
	}

	pending := journal
	pending.BypassHandover = &BypassHandoverJournal{
		SourceRole: owner, TargetKind: routing.HandoverTargetDirect,
		ActivationID: activationID, ModeGeneration: modeGeneration,
		PermitRevision: 7,
	}
	if _, err := validateStartupAllOffJournal(pending, true, desired, owner, activationID, modeGeneration); err == nil {
		t.Fatal("accepted a journal whose bypass drain has no durable completion outcome")
	}
}

func TestDirectOwnerConnectRoleRecoverySideRequiresExactDesiredSnapshot(t *testing.T) {
	journal := newProfileSwitchTestJournal(t, ProfileSwitchBypassInProgress)
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentConnectRole
	journal.FromProfile, journal.ToProfile = "work", "work"
	journal.FromDefault, journal.ToDefault = config.BypassDirect, "fra-amnwg"
	journal.ConfiguredDefault = "fra-amnwg"
	journal.PreviousDesired = profileSwitchTestDesired("work", map[string]bool{"fra-amnwg": false})
	journal.TargetDesired = profileSwitchTestDesired("work", map[string]bool{"fra-amnwg": true})

	if got, target, err := directOwnerConnectRoleTargetMode(journal, journal.TargetDesired); err != nil || !target || got != "fra-amnwg" {
		t.Fatalf("target-side resolution = (%q, %t, %v), want (%q, true, nil)", got, target, err, "fra-amnwg")
	}
	if got, target, err := directOwnerConnectRoleTargetMode(journal, journal.PreviousDesired); err != nil || target || got != config.BypassDirect {
		t.Fatalf("previous-side resolution = (%q, %t, %v), want (%q, false, nil)", got, target, err, config.BypassDirect)
	}
	ambiguous := journal.TargetDesired
	ambiguous.Roles["fra-amnwg"] = false
	ambiguous.Roles["other"] = true
	if _, _, err := directOwnerConnectRoleTargetMode(journal, ambiguous); err == nil {
		t.Fatal("accepted durable desired state that matches neither journal side")
	}
	invalid := journal
	invalid.BypassHandover = &BypassHandoverJournal{}
	if _, _, err := directOwnerConnectRoleTargetMode(invalid, journal.TargetDesired); err == nil {
		t.Fatal("accepted a fabricated bypass-handover proof")
	}
}

func TestDirectOwnerConnectAllRecoveryRequiresExactProfileTarget(t *testing.T) {
	manager := newProfileTestManager(t, &fakeLauncher{}, "one", "two")
	manager.mu.Lock()
	if manager.profileToRoles == nil {
		manager.profileToRoles = make(map[string][]string)
	}
	if manager.profileDefaults == nil {
		manager.profileDefaults = make(map[string]string)
	}
	manager.profileToRoles["work"] = []string{"one", "two"}
	manager.profileDefaults["work"] = "two"
	manager.mu.Unlock()
	target := manager.targetDesired("work")
	journal := newProfileSwitchTestJournal(t, ProfileSwitchBypassInProgress)
	journal.Operation = ProfileSwitchOperation
	journal.Intent = ProfileSwitchIntentConnectAll
	journal.FromProfile, journal.ToProfile = "work", "work"
	journal.FromDefault, journal.ToDefault = config.BypassDirect, "two"
	journal.ConfiguredDefault = "two"
	journal.PreviousDesired = profileSwitchTestDesired("work", map[string]bool{"one": false, "two": false})
	journal.TargetDesired = target

	if !isDirectOwnerConnectRoleJournal(journal) {
		t.Fatal("rejected a structurally valid all-off to ConnectAll journal")
	}
	if got, targetSide, err := directOwnerConnectRoleTargetMode(journal, journal.TargetDesired); err != nil || !targetSide || got != "two" {
		t.Fatalf("ConnectAll target-side resolution = (%q, %t, %v), want (two, true, nil)", got, targetSide, err)
	}
	if !manager.directOwnerConnectAllTargetMatches(journal) {
		t.Fatal("rejected the exact ConnectAll role membership and saved owner")
	}

	manager.mu.Lock()
	manager.profileToRoles["work"] = []string{"two"}
	manager.mu.Unlock()
	if manager.directOwnerConnectAllTargetMatches(journal) {
		t.Fatal("accepted a journal target after profile membership dropped a role")
	}

	manager.mu.Lock()
	manager.profileToRoles["work"] = []string{"one", "two"}
	manager.profileDefaults["work"] = "one"
	manager.mu.Unlock()
	if manager.directOwnerConnectAllTargetMatches(journal) {
		t.Fatal("accepted a journal target after the saved default owner changed")
	}

	roleJournal := journal
	roleJournal.Intent = ProfileSwitchIntentConnectRole
	if isDirectOwnerConnectRoleJournal(roleJournal) {
		t.Fatal("accepted a ConnectRole target that enables a sibling role")
	}
}

func TestValidateStartupAllOffJournalAcceptsReceiptOnlySuccessor(t *testing.T) {
	const owner = "fra-amnwg"
	const activationID = "0123456789abcdef0123456789abcdef"
	const successorID = "11111111111111111111111111111111"
	const predecessorID = "22222222222222222222222222222222"
	const stopID = "33333333333333333333333333333333"
	const modeGeneration = 3
	desired := PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default",
		Roles: map[string]bool{owner: false},
	}
	journal := ProfileSwitchJournal{
		Operation: ProfileSwitchOperation, Intent: ProfileSwitchIntentDisconnectAll,
		Schema: ProfileSwitchJournalSchema, Phase: ProfileSwitchBypassInProgress,
		ID: successorID, FromDefault: owner, ToDefault: config.BypassDirect,
		ConfiguredDefault: owner, TargetDesired: desired,
		StopRequest: &ProfileSwitchStopRequest{
			ID: stopID, SwitchID: successorID, ActivationID: activationID,
			ModeGeneration: modeGeneration, Intent: "all_off",
		},
		DrainReceipt: &BypassDrainReceipt{
			Version: 1,
			Hold: routing.SelectedRouteHandoverHold{
				OperationID: successorID, OriginOperationID: predecessorID, StopRequestID: stopID,
				Revision: 8, ActivationID: activationID, ModeGeneration: modeGeneration,
				SourceRole: owner, TargetKind: routing.HandoverTargetDirect,
			},
			CheckpointWitnesses: []BypassDrainCheckpointWitness{{Role: owner, SHA256: "checkpoint-witness"}},
		},
	}

	revision, err := validateStartupAllOffJournal(journal, true, desired, owner, activationID, modeGeneration)
	if err != nil || revision != 8 {
		t.Fatalf("receipt-only successor proof = (%d, %v), want (8, nil)", revision, err)
	}

	for name, mutate := range map[string]func(*ProfileSwitchJournal){
		"hold-not-rebound-to-successor": func(value *ProfileSwitchJournal) {
			value.DrainReceipt.Hold.OperationID = predecessorID
		},
		"stop-request-not-linked-to-successor": func(value *ProfileSwitchJournal) {
			value.StopRequest.SwitchID = predecessorID
		},
		"hold-not-linked-to-stop-request": func(value *ProfileSwitchJournal) {
			value.DrainReceipt.Hold.StopRequestID = predecessorID
		},
		"activation-mismatch": func(value *ProfileSwitchJournal) {
			value.DrainReceipt.Hold.ActivationID = predecessorID
		},
	} {
		t.Run(name, func(t *testing.T) {
			invalid := journal
			request := *journal.StopRequest
			invalid.StopRequest = &request
			receipt := *journal.DrainReceipt
			receipt.Hold.Entries = append([]routing.SelectedRouteHandoverHoldEntry(nil), journal.DrainReceipt.Hold.Entries...)
			invalid.DrainReceipt = &receipt
			mutate(&invalid)
			if _, err := validateStartupAllOffJournal(invalid, true, desired, owner, activationID, modeGeneration); err == nil {
				t.Fatal("accepted an all-off receipt whose successor binding changed")
			}
		})
	}
}

func TestLeshyAllOffReloadCompositionTransitionRequiresExactReceiptOwner(t *testing.T) {
	const owner = "fra-amnwg"
	const activationID = "0123456789abcdef0123456789abcdef"
	const successorID = "11111111111111111111111111111111"
	const predecessorID = "22222222222222222222222222222222"
	const stopID = "33333333333333333333333333333333"
	const unrelatedID = "44444444444444444444444444444444"
	const modeGeneration = 3
	desired := PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default",
		Roles: map[string]bool{owner: false},
	}
	journal := ProfileSwitchJournal{
		Operation: ProfileSwitchOperation, Intent: ProfileSwitchIntentDisconnectAll,
		Schema: ProfileSwitchJournalSchema, Phase: ProfileSwitchBypassInProgress,
		ID: successorID, FromDefault: owner, ToDefault: config.BypassDirect,
		ConfiguredDefault: owner, TargetDesired: clonePersistedDesiredState(desired),
		StopRequest: &ProfileSwitchStopRequest{
			ID: stopID, SwitchID: successorID, ActivationID: activationID,
			ModeGeneration: modeGeneration, Intent: "all_off",
		},
		DrainReceipt: &BypassDrainReceipt{
			Version: 1,
			Hold: routing.SelectedRouteHandoverHold{
				OperationID: successorID, OriginOperationID: predecessorID, StopRequestID: stopID,
				Revision: 8, ActivationID: activationID, ModeGeneration: modeGeneration,
				SourceRole: owner, TargetKind: routing.HandoverTargetDirect,
			},
		},
	}
	transition := compositionTransition{
		Active: true, Kind: ProfileSwitchIntentDisconnectAll, ID: successorID,
		From: "default", To: "default", FromDefault: owner, ToDefault: config.BypassDirect,
		Intent: ProfileSwitchIntentDisconnectAll, TargetDesired: clonePersistedDesiredState(desired),
	}
	validate := func(current compositionTransition, needsRestart bool, currentJournal ProfileSwitchJournal, expectedActive bool, expectedID string) error {
		return validateLeshyAllOffCompositionTransition(
			current, needsRestart, currentJournal, true, desired, owner, activationID,
			modeGeneration, expectedActive, expectedID,
		)
	}
	if err := validate(transition, false, journal, true, successorID); err != nil {
		t.Fatalf("matching receipt-owned DisconnectAll transition rejected: %v", err)
	}
	if err := validate(compositionTransition{}, false, journal, false, ""); err != nil {
		t.Fatalf("no active composition transition rejected: %v", err)
	}

	reject := func(name string, current compositionTransition, needsRestart bool, currentJournal ProfileSwitchJournal, expectedActive bool, expectedID string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			if err := validate(current, needsRestart, currentJournal, expectedActive, expectedID); err == nil {
				t.Fatal("accepted an unrelated, changed, or ambiguous composition transition")
			}
		})
	}

	changed := transition
	changed.ID = unrelatedID
	reject("transition-token-changed", changed, false, journal, true, successorID)
	changed = transition
	changed.Kind = "profile-switch"
	reject("wrong-transition-kind", changed, false, journal, true, successorID)
	changed = transition
	changed.Intent = "profile-switch"
	reject("wrong-transition-intent", changed, false, journal, true, successorID)
	changed = transition
	changed.From = "other-profile"
	reject("wrong-profile", changed, false, journal, true, successorID)
	changed = transition
	changed.FromDefault = config.BypassDirect
	reject("wrong-source-owner", changed, false, journal, true, successorID)
	changed = transition
	changed.TargetDesired = PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default", Roles: map[string]bool{owner: true},
	}
	reject("target-intent-changed", changed, false, journal, true, successorID)
	reject("composition-rollback-needs-restart", transition, true, journal, true, successorID)
	reject("transition-appeared-after-permit", transition, false, journal, false, "")
	reject("transition-disappeared-after-permit", compositionTransition{}, false, journal, true, successorID)

	withoutReceipt := journal
	withoutReceipt.DrainReceipt = nil
	reject("receipt-removed", transition, false, withoutReceipt, true, successorID)
	changedJournal := journal
	changedJournal.DrainReceipt = &BypassDrainReceipt{
		Version: journal.DrainReceipt.Version,
		Hold:    journal.DrainReceipt.Hold,
	}
	changedJournal.DrainReceipt.Hold.ModeGeneration++
	reject("receipt-generation-changed", transition, false, changedJournal, true, successorID)
}

func TestRebindStartupDrainReceiptTransitionRequiresLinkedIdentity(t *testing.T) {
	const owner = "fra-amnwg"
	const activationID = "0123456789abcdef0123456789abcdef"
	const successorID = "11111111111111111111111111111111"
	const predecessorID = "22222222222222222222222222222222"
	const unrelatedID = "44444444444444444444444444444444"
	const stopID = "33333333333333333333333333333333"
	const modeGeneration = 3
	desired := PersistedDesiredState{
		Schema: DesiredStateSchema, ActiveProfile: "default",
		Roles: map[string]bool{owner: false},
	}
	journal := ProfileSwitchJournal{
		Operation: ProfileSwitchOperation, Intent: ProfileSwitchIntentDisconnectAll,
		Schema: ProfileSwitchJournalSchema, Phase: ProfileSwitchBypassInProgress,
		ID: successorID, FromDefault: owner, ToDefault: config.BypassDirect,
		ConfiguredDefault: owner, TargetDesired: desired,
		StopRequest: &ProfileSwitchStopRequest{
			ID: stopID, SwitchID: successorID, ActivationID: activationID,
			ModeGeneration: modeGeneration, Intent: "all_off",
		},
		DrainReceipt: &BypassDrainReceipt{
			Version: 1,
			Hold: routing.SelectedRouteHandoverHold{
				OperationID: successorID, OriginOperationID: predecessorID, StopRequestID: stopID,
				Revision: 8, ActivationID: activationID, ModeGeneration: modeGeneration,
				SourceRole: owner, TargetKind: routing.HandoverTargetDirect,
			},
		},
	}
	manager := &Manager{
		changed: make(chan struct{}), managedActivationID: activationID, modeGeneration: modeGeneration,
		bypassTransition: bypassTransition{
			Active: true, From: owner, To: config.BypassDirect,
			OperationID: predecessorID, ActivationID: activationID,
		},
	}
	if err := manager.rebindStartupDrainReceiptTransition(journal, owner, activationID, modeGeneration); err != nil {
		t.Fatalf("checked predecessor receipt handoff: %v", err)
	}
	expected := bypassTransition{
		Active: true, From: owner, To: config.BypassDirect,
		OperationID: successorID, ActivationID: activationID,
	}
	if manager.bypassTransition != expected {
		t.Fatalf("rebound transition = %#v, want %#v", manager.bypassTransition, expected)
	}

	unrelated := &Manager{
		changed: make(chan struct{}), managedActivationID: activationID, modeGeneration: modeGeneration,
		bypassTransition: bypassTransition{
			Active: true, From: owner, To: config.BypassDirect,
			OperationID: unrelatedID, ActivationID: activationID,
		},
	}
	if err := unrelated.rebindStartupDrainReceiptTransition(journal, owner, activationID, modeGeneration); err == nil {
		t.Fatal("accepted an unrelated live transition identity")
	}
	if unrelated.bypassTransition.OperationID != unrelatedID {
		t.Fatalf("unrelated transition was changed to %q", unrelated.bypassTransition.OperationID)
	}
}

func TestVerifyNoSelectedCatchAllRowsRejectsRouteAndPark(t *testing.T) {
	if err := verifyNoSelectedCatchAllRows(nil); err != nil {
		t.Fatalf("empty selected-route snapshot: %v", err)
	}
	prefix := netip.MustParsePrefix("0.0.0.0/0")
	for _, kind := range []routing.SelectedKernelRowKind{routing.SelectedKernelRoute, routing.SelectedKernelPark} {
		snapshot := map[netip.Prefix][]routing.SelectedKernelRow{
			prefix: {{Kind: kind, Description: "test row", MayBeSelectedWriter: true}},
		}
		if err := verifyNoSelectedCatchAllRows(snapshot); err == nil {
			t.Fatalf("accepted selected catch-all %s row", kind)
		}
	}
	if err := verifyNoSelectedCatchAllRows(map[netip.Prefix][]routing.SelectedKernelRow{
		prefix: {{Kind: routing.SelectedKernelRoute, Route: routing.SelectedRouteIdentity{Protocol: 16}, Description: "system DHCP default"}},
	}); err != nil {
		t.Fatalf("ordinary DHCP default must not block all-off proof: %v", err)
	}
}

func TestVerifyNoUnaccountedSelectedRowsPreservesOnlyExactNonBypassOwnership(t *testing.T) {
	prefix := netip.MustParsePrefix("203.0.113.42/32")
	identity := routing.SelectedRouteIdentity{Table: 254, IfIndex: 2, Protocol: 4, Metric: 1}
	entry := routing.SelectedRoute{
		Role: "alpha", Zone: "primary", Prefix: prefix,
		State: routing.SelectedActive, Desired: identity, Owned: &identity,
	}
	row := routing.SelectedKernelRow{
		Kind: routing.SelectedKernelRoute, Route: identity, Description: "exact selected route",
		MayBeSelectedWriter: true,
	}
	if err := verifyNoUnaccountedSelectedRows(map[netip.Prefix][]routing.SelectedKernelRow{prefix: {row}}, []routing.SelectedRoute{entry}); err != nil {
		t.Fatalf("exact non-bypass route should remain: %v", err)
	}

	parkPrefix := netip.MustParsePrefix("198.51.100.8/32")
	parkIdentity := routing.SelectedParkIdentity{
		Kind: routing.SelectedParkUnreachable, Table: 254, Protocol: 4,
		Metric: routing.ManagedParkMetric, Scope: routing.ScopeUniverse,
	}
	park := routing.SelectedPark{State: routing.SelectedParkActive, Desired: parkIdentity, Owned: &parkIdentity}
	parkEntry := routing.SelectedRoute{Role: "alpha", Zone: "primary", Prefix: parkPrefix, Park: &park}
	parkRow := routing.SelectedKernelRow{
		Kind: routing.SelectedKernelPark, Park: parkIdentity, Description: "exact managed park",
		MayBeSelectedWriter: true,
	}
	if err := verifyNoUnaccountedSelectedRows(map[netip.Prefix][]routing.SelectedKernelRow{parkPrefix: {parkRow}}, []routing.SelectedRoute{parkEntry}); err != nil {
		t.Fatalf("exact non-bypass park should remain: %v", err)
	}

	if err := verifyNoUnaccountedSelectedRows(map[netip.Prefix][]routing.SelectedKernelRow{prefix: {row}}, nil); err == nil {
		t.Fatal("accepted an unaccounted selected-writer host route")
	}
	bypass := entry
	bypass.Zone = config.BypassList
	if err := verifyNoUnaccountedSelectedRows(map[netip.Prefix][]routing.SelectedKernelRow{prefix: {row}}, []routing.SelectedRoute{bypass}); err == nil {
		t.Fatal("accepted a selected row matching bypass ownership")
	}
	defaultPrefix := netip.MustParsePrefix("0.0.0.0/0")
	if err := verifyNoUnaccountedSelectedRows(map[netip.Prefix][]routing.SelectedKernelRow{defaultPrefix: {row}}, []routing.SelectedRoute{entry}); err == nil {
		t.Fatal("accepted an ambiguous static catch-all even though it matched a checkpoint")
	}
}

func TestEnsureStartupAllOffCheckpointInventoryEstablishesCleanBaseline(t *testing.T) {
	root := t.TempDir()
	const activationID = "0123456789abcdef0123456789abcdef"
	stateDir := func(role string) (string, bool) { return filepath.Join(root, role), true }
	dhcpDefault := netip.MustParsePrefix("0.0.0.0/0")
	manager := &SelectedRouteManager{
		registry:       routing.NewMemorySelectedRegistry(),
		routesResolved: true,
		routes: startupAllOffSnapshotRouteManager{snapshot: map[netip.Prefix][]routing.SelectedKernelRow{
			dhcpDefault: {{
				Kind:        routing.SelectedKernelRoute,
				Route:       routing.SelectedRouteIdentity{Table: 254, IfIndex: 2, NextHop: "192.168.1.1", Protocol: 16, Metric: 100},
				Description: "system DHCP default",
			}},
		}},
		stateDir: stateDir,
		roles:    make(map[string]*selectedRoleState),
	}
	manager.SetActivationFence(func(string) (selectedActivationFence, bool) {
		return selectedActivationFence{ActivationID: activationID, ModeGeneration: 3}, true
	})
	if err := manager.ensureStartupAllOffCheckpointInventory(context.Background(), []string{"alpha", "beta"}, activationID, 3); err != nil {
		t.Fatalf("establish clean baseline while retaining DHCP default: %v", err)
	}
	for _, role := range []string{"alpha", "beta"} {
		checkpoint, err := routing.ReadSelectedRoutesCheckpoint(filepath.Join(root, role, "selected-routes.json"))
		if err != nil {
			t.Fatalf("read baseline checkpoint for %s: %v", role, err)
		}
		if checkpoint.ActivationID != activationID || checkpoint.ModeGeneration != 3 || checkpoint.Entries == nil || len(checkpoint.Entries) != 0 {
			t.Fatalf("baseline checkpoint for %s is incomplete: %#v", role, checkpoint)
		}
	}
}

func TestEnsureStartupAllOffCheckpointInventoryRejectsUnaccountedWriterRows(t *testing.T) {
	cases := map[string]struct {
		prefix netip.Prefix
		row    routing.SelectedKernelRow
	}{
		"static-default": {
			prefix: netip.MustParsePrefix("0.0.0.0/0"),
			row:    routing.SelectedKernelRow{Kind: routing.SelectedKernelRoute, Description: "static default", MayBeSelectedWriter: true},
		},
		"bypass-host-route": {
			prefix: netip.MustParsePrefix("203.0.113.8/32"),
			row:    routing.SelectedKernelRow{Kind: routing.SelectedKernelRoute, Description: "leftover bypass host route", MayBeSelectedWriter: true},
		},
		"orphan-park": {
			prefix: netip.MustParsePrefix("203.0.113.9/32"),
			row:    routing.SelectedKernelRow{Kind: routing.SelectedKernelPark, Description: "leftover managed park", MayBeSelectedWriter: true},
		},
	}
	for name, testCase := range cases {
		testCase := testCase
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			const activationID = "0123456789abcdef0123456789abcdef"
			manager := &SelectedRouteManager{
				registry: routing.NewMemorySelectedRegistry(), routesResolved: true,
				routes:   startupAllOffSnapshotRouteManager{snapshot: map[netip.Prefix][]routing.SelectedKernelRow{testCase.prefix: {testCase.row}}},
				stateDir: func(role string) (string, bool) { return filepath.Join(root, role), true },
				roles:    make(map[string]*selectedRoleState),
			}
			manager.SetActivationFence(func(string) (selectedActivationFence, bool) {
				return selectedActivationFence{ActivationID: activationID, ModeGeneration: 3}, true
			})
			if err := manager.ensureStartupAllOffCheckpointInventory(context.Background(), []string{"alpha"}, activationID, 3); err == nil {
				t.Fatal("accepted a baseline with an unaccounted selected-writer row")
			}
		})
	}
}

func TestBootstrapControlAPIRejectsMutationsUntilStartupReady(t *testing.T) {
	manager := &Manager{}
	manager.SetStartupBootstrapReadOnly(true)
	read := manager.Handle(context.Background(), Request{Version: APIVersion, Method: "Handshake"})
	if !read.OK {
		t.Fatalf("bootstrap handshake should remain available: %#v", read)
	}
	mutation := manager.Handle(context.Background(), Request{Version: APIVersion, Method: "ConnectAll"})
	if mutation.OK || mutation.APIError == nil || mutation.APIError.Code != "startup_in_progress" {
		t.Fatalf("bootstrap mutation was not rejected by the readiness gate: %#v", mutation)
	}
	manager.mu.Lock()
	readyBefore := manager.startupReady
	manager.mu.Unlock()
	if readyBefore {
		t.Fatal("bootstrap socket binding opened application readiness")
	}
	manager.MarkStartupReady()
	manager.mu.Lock()
	bootstrapReadOnly := manager.bootstrapReadOnly
	manager.mu.Unlock()
	if bootstrapReadOnly {
		t.Fatal("MarkStartupReady did not open the normal API surface")
	}
}

func TestStartupAllOffReloadJournalUsesExactHandoverProof(t *testing.T) {
	dhcpDefault := netip.MustParsePrefix("0.0.0.0/0")
	handoverPrefix := netip.MustParsePrefix("0.0.0.0/1")
	manager := &SelectedRouteManager{
		routesResolved: true,
		routes: startupAllOffSnapshotRouteManager{snapshot: map[netip.Prefix][]routing.SelectedKernelRow{
			dhcpDefault: {{
				Kind: routing.SelectedKernelRoute,
				Route: routing.SelectedRouteIdentity{
					Table: 254, IfIndex: 2, NextHop: "192.168.1.1", Protocol: 16, Metric: 100,
				},
				Description: "system DHCP default",
			}},
		}},
	}
	journal := ProfileSwitchJournal{BypassHandover: &BypassHandoverJournal{
		Entries: []BypassHandoverJournalEntry{{
			Prefix: handoverPrefix,
			SourceIdentity: routing.SelectedRouteIdentity{
				Table: 254, IfIndex: 3, Protocol: 4, Metric: 0,
			},
		}},
	}}

	if err := verifyStartupAllOffReloadRouteProof(context.Background(), manager, journal, true, nil, "", 0); err != nil {
		t.Fatalf("journaled proof rejected the unrelated DHCP default: %v", err)
	}
}

func TestStartupAllOffPermitRejectsChangedMarkerAndConfig(t *testing.T) {
	marker := managedModeMarker{
		Schema: 2, Socket: "/run/kikimora/core.sock", CoreVersion: "1.4.0",
		ManagedZones: []string{"fra-amnwg"}, ActivationID: "0123456789abcdef0123456789abcdef",
		ModeGeneration: 3,
	}
	var expectedSHA, changedSHA [sha256.Size]byte
	expectedSHA[0] = 1
	changedSHA[0] = 2
	if err := validateStartupAllOffMarker(marker, marker, expectedSHA, expectedSHA); err != nil {
		t.Fatalf("unchanged marker proof: %v", err)
	}
	changedMarker := marker
	changedMarker.ModeGeneration++
	if err := validateStartupAllOffMarker(marker, changedMarker, expectedSHA, expectedSHA); err == nil {
		t.Fatal("accepted a changed managed marker")
	}
	if err := validateStartupAllOffMarker(marker, marker, expectedSHA, changedSHA); err == nil {
		t.Fatal("accepted changed managed marker bytes")
	}
	if err := validateStartupAllOffConfig([]config.LeshyZone{{Name: "primary"}}, expectedSHA, expectedSHA); err != nil {
		t.Fatalf("unchanged direct config proof: %v", err)
	}
	if err := validateStartupAllOffConfig([]config.LeshyZone{{Name: "primary"}}, expectedSHA, changedSHA); err == nil {
		t.Fatal("accepted changed generated config bytes")
	}
	if err := validateStartupAllOffConfig([]config.LeshyZone{{Name: config.BypassList}}, expectedSHA, expectedSHA); err == nil {
		t.Fatal("accepted a generated config with the synthetic bypass catch-all")
	}
}
