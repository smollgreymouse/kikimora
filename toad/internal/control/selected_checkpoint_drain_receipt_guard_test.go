package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

type drainReceiptCheckpointFixture struct {
	manager  *Manager
	stateDir string
	path     string
	journal  ProfileSwitchJournal
	bytes    []byte
}

func newDrainReceiptCheckpointFixture(t *testing.T) drainReceiptCheckpointFixture {
	t.Helper()
	manager, _, stateDir := deferredManager(t)
	stageAuthKey(t, stateDir)
	activationID := strings.Repeat("a", 32)
	if err := WriteCommittedModeGeneration(stateDir, 1); err != nil {
		t.Fatalf("write committed generation: %v", err)
	}
	writeMarkerFile(t, manager.managedMarkerPath(), managedModeMarker{
		Schema: managedModeMarkerSchema, Socket: "/run/kikimora/core.sock", CoreVersion: "test",
		ManagedZones: []string{"primary"}, ActivationID: activationID, ModeGeneration: 1,
	})
	checkpointDir, ok := manager.selectedRoutes.stateDir("primary")
	if !ok || checkpointDir == "" {
		t.Fatal("primary role has no checkpoint directory")
	}
	if err := os.MkdirAll(checkpointDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkpoint := routing.SelectedRoutesCheckpoint{
		Schema: routing.SelectedRoutesCheckpointSchema, Role: "primary", RouteGeneration: 90,
		ActivationID: activationID, ModeGeneration: 1, Entries: []routing.SelectedRoute{},
		Platform: routing.RuntimeCheckpointPlatform(),
	}
	path := filepath.Join(checkpointDir, "selected-routes.json")
	if err := routing.WriteSelectedRoutesCheckpoint(path, checkpoint); err != nil {
		t.Fatalf("write initial checkpoint: %v", err)
	}
	checkpointBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(checkpointBytes)
	journal := newBypassDrainReceiptJournal(t)
	journal.FromDefault = "primary"
	journal.ConfiguredDefault = "primary"
	journal.PreviousDesired.Roles = map[string]bool{"primary": true}
	journal.TargetDesired.Roles = map[string]bool{"primary": false}
	journal.StopRequest.ActivationID = activationID
	journal.StopRequest.ModeGeneration = 1
	journal.BypassHandover.SourceRole = "primary"
	journal.BypassHandover.SourceZone = "primary"
	journal.BypassHandover.ActivationID = activationID
	journal.DrainReceipt.Hold.SourceRole = "primary"
	journal.DrainReceipt.Hold.SourceZone = "primary"
	journal.DrainReceipt.Hold.ActivationID = activationID
	journal.DrainReceipt.Hold.ModeGeneration = 1
	journal.DrainReceipt.CheckpointWitnesses = []BypassDrainCheckpointWitness{{
		Role: "primary", SHA256: hex.EncodeToString(digest[:]),
	}}
	if err := WriteProfileSwitchJournal(stateDir, journal); err != nil {
		t.Fatalf("write drain receipt journal: %v", err)
	}
	manager.selectedRoutes.SetRoutes(newSelectedRoutesFake())
	return drainReceiptCheckpointFixture{
		manager: manager, stateDir: stateDir, path: path, journal: journal, bytes: checkpointBytes,
	}
}

func TestStartupManagedAuthorityKeepsDrainReceiptCheckpointImmutable(t *testing.T) {
	fixture := newDrainReceiptCheckpointFixture(t)
	state, err := fixture.manager.StartupManagedAuthority(fixture.stateDir)
	if err != nil {
		t.Fatalf("startup managed authority: %v", err)
	}
	fixture.manager.selectedRoutes.mu.Lock()
	routeGeneration := fixture.manager.selectedRoutes.roleState("primary").routeGeneration
	fixture.manager.selectedRoutes.mu.Unlock()
	if !state.Managed || routeGeneration != 91 {
		t.Fatalf("startup state=%#v route generation=%d; want managed generation 91", state, routeGeneration)
	}
	assertCheckpointBytes(t, fixture.path, fixture.bytes)

	if err := fixture.manager.selectedRoutes.writeCheckpoint("primary", 91); err == nil {
		t.Fatal("a generation-changing checkpoint write passed while the drain receipt was active")
	}
	assertCheckpointBytes(t, fixture.path, fixture.bytes)
	if err := fixture.manager.selectedRoutes.writeCheckpoint("primary", 90); err != nil {
		t.Fatalf("an identical checkpoint write should be a no-op: %v", err)
	}
	assertCheckpointBytes(t, fixture.path, fixture.bytes)
	fixture.manager.mu.Lock()
	previousTransition := fixture.manager.bypassTransition
	fixture.manager.bypassTransition = bypassTransition{
		Active: true, From: "primary", To: config.BypassDirect,
		OperationID: fixture.journal.ID, ActivationID: fixture.journal.DrainReceipt.Hold.ActivationID,
	}
	fixture.manager.mu.Unlock()
	if err := fixture.manager.selectedRoutes.ParkAndWithdrawBypass(context.Background(), "primary"); err != nil {
		t.Fatalf("empty restored bypass inventory should not manufacture a checkpoint generation: %v", err)
	}
	fixture.manager.mu.Lock()
	fixture.manager.bypassTransition = previousTransition
	fixture.manager.mu.Unlock()
	assertCheckpointBytes(t, fixture.path, fixture.bytes)

	// A second startup pass must reconstruct the guard from the same durable
	// receipt and leave the witnessed bytes untouched.
	if _, err := fixture.manager.StartupManagedAuthority(fixture.stateDir); err != nil {
		t.Fatalf("repeat startup managed authority: %v", err)
	}
	assertCheckpointBytes(t, fixture.path, fixture.bytes)

	previous := *fixture.journal.DrainReceipt
	successor := fixture.journal
	successor.ID, err = NewProfileSwitchID()
	if err != nil {
		t.Fatal(err)
	}
	successor.BypassHandover = nil
	request := *fixture.journal.StopRequest
	request.SwitchID = successor.ID
	successor.StopRequest = &request
	next := previous
	next.Hold.OperationID = successor.ID
	successor.DrainReceipt = &next
	if err := WriteProfileSwitchJournal(fixture.stateDir, successor); err != nil {
		t.Fatalf("persist successor receipt journal: %v", err)
	}
	if err := fixture.manager.selectedRoutes.rebindBypassDrainCheckpointGuard(previous, next); err != nil {
		t.Fatalf("rebind checkpoint guard to successor: %v", err)
	}
	if err := fixture.manager.selectedRoutes.rebindBypassDrainReceiptHold(context.Background(), previous, next); err != nil {
		t.Fatalf("rebind route hold to successor: %v", err)
	}
	if err := fixture.manager.selectedRoutes.writeCheckpoint("primary", 91); err == nil {
		t.Fatal("checkpoint write passed after receipt guard rebind")
	}
	assertCheckpointBytes(t, fixture.path, fixture.bytes)

	if err := RemoveProfileSwitchJournal(fixture.stateDir); err != nil {
		t.Fatalf("consume durable receipt journal: %v", err)
	}
	if err := fixture.manager.selectedRoutes.releaseBypassDrainReceiptHold(context.Background(), next); err != nil {
		t.Fatalf("release consumed route hold: %v", err)
	}
	if err := fixture.manager.selectedRoutes.releaseBypassDrainCheckpointGuard(next); err != nil {
		t.Fatalf("release consumed checkpoint guard: %v", err)
	}
	if err := fixture.manager.selectedRoutes.writeCheckpoint("primary", 91); err != nil {
		t.Fatalf("ordinary checkpoint writes should resume after receipt consumption: %v", err)
	}
	var checkpoint routing.SelectedRoutesCheckpoint
	if err := json.Unmarshal(mustReadFile(t, fixture.path), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint.RouteGeneration != 91 {
		t.Fatalf("checkpoint generation after receipt consumption = %d, want 91", checkpoint.RouteGeneration)
	}
}

func TestStartupManagedAuthorityRejectsChangedOrMissingReceiptCheckpoint(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(t *testing.T, path string)
	}{
		{
			name: "changed bytes",
			change: func(t *testing.T, path string) {
				data := mustReadFile(t, path)
				var checkpoint routing.SelectedRoutesCheckpoint
				if err := json.Unmarshal(data, &checkpoint); err != nil {
					t.Fatal(err)
				}
				checkpoint.RouteGeneration++
				if err := routing.WriteSelectedRoutesCheckpoint(path, checkpoint); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "missing file",
			change: func(t *testing.T, path string) {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newDrainReceiptCheckpointFixture(t)
			test.change(t, fixture.path)
			before, readErr := os.ReadFile(fixture.path)
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatal(readErr)
			}
			beforeMissing := os.IsNotExist(readErr)
			if _, err := fixture.manager.StartupManagedAuthority(fixture.stateDir); err == nil {
				t.Fatal("startup accepted an absent or changed checkpoint witness")
			}
			if fixture.manager.selectedRoutes.authorityReady.Load() {
				t.Fatal("route authority opened after checkpoint witness validation failed")
			}
			after, readErr := os.ReadFile(fixture.path)
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatal(readErr)
			}
			afterMissing := os.IsNotExist(readErr)
			if string(after) != string(before) || afterMissing != beforeMissing {
				t.Fatal("failed startup rewrote the changed checkpoint witness")
			}
		})
	}
}

func assertCheckpointBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got := mustReadFile(t, path)
	if string(got) != string(want) {
		t.Fatalf("checkpoint bytes changed: got SHA-256 %x, want %x", sha256.Sum256(got), sha256.Sum256(want))
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
