package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

func newProfileCompositionManager(t *testing.T, roles ...string) (*Manager, string, FileDesiredStateStore) {
	t.Helper()
	dir := t.TempDir()
	paths := make([]string, 0, len(roles))
	for _, role := range roles {
		paths = append(paths, writeConfig(t, dir, role, "openconnect"))
	}
	manager := hermeticLifecycleManager(t, dir, paths)
	stateDir := filepath.Join(dir, "state")
	manager.SetStateDir(stateDir)
	store := FileDesiredStateStore{Path: filepath.Join(stateDir, "desired.json")}
	return manager, dir, store
}

func declareWorkProfile(t *testing.T, manager *Manager) {
	t.Helper()
	if _, err := manager.CreateProfile("work", nil); err != nil {
		t.Fatalf("CreateProfile(work): %v", err)
	}
}

func seedProfileDesired(t *testing.T, manager *Manager, store FileDesiredStateStore, profile string, roles map[string]bool) {
	t.Helper()
	manager.mu.Lock()
	manager.activeProfile = profile
	for name, role := range manager.roles {
		role.enabled = roles[name]
		_ = manager.product.SetRoleDesired(context.Background(), name, role.enabled)
	}
	manager.mu.Unlock()
	if err := store.Save(context.Background(), PersistedDesiredState{
		Schema:        DesiredStateSchema,
		ActiveProfile: profile,
		Roles:         roles,
	}); err != nil {
		t.Fatalf("seed desired state: %v", err)
	}
	manager.SetDesiredStateStore(store)
}

func profileHasRole(manager *Manager, profile, role string) bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return slices.Contains(manager.profileToRoles[profile], role)
}

func profileRoleEnabled(manager *Manager, role string) bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.roles[role].enabled
}

func profileEpoch(manager *Manager) uint64 {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.profileSwitchEpoch
}

func profileSnapshotRole(t *testing.T, snapshot Snapshot, name string) RoleSnapshot {
	t.Helper()
	for _, role := range snapshot.Roles {
		if role.ID == name {
			return role
		}
	}
	t.Fatalf("snapshot does not contain role %q: %+v", name, snapshot.Roles)
	return RoleSnapshot{}
}

func TestCreateProfileCommitWriteFailureResolution(t *testing.T) {
	tests := []struct {
		name             string
		mutate           func(string) error
		wantSuccess      bool
		wantQuarantine   bool
		wantMemoryCommit bool
		wantDiskCommit   bool
	}{
		{
			name: "prepared is rolled back",
			mutate: func(string) error {
				return errors.New("injected commit write failure")
			},
		},
		{
			name: "confirmed committed phase completes",
			mutate: func(stateDir string) error {
				if err := config.MarkProfileCompositionCommitted(stateDir); err != nil {
					return err
				}
				return errors.New("injected post-write failure")
			},
			wantSuccess:      true,
			wantMemoryCommit: true,
			wantDiskCommit:   true,
		},
		{
			name: "missing journal quarantines",
			mutate: func(stateDir string) error {
				if err := os.Remove(config.ProfileCompositionUndoPath(stateDir)); err != nil {
					return err
				}
				return errors.New("injected lost journal")
			},
			wantQuarantine: true,
			wantDiskCommit: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			manager, dir, _ := newProfileCompositionManager(t)
			manager.mu.Lock()
			manager.activeProfile = "work"
			manager.mu.Unlock()
			manager.profileCompositionCommitHook = tc.mutate

			added, err := manager.CreateProfile("work", nil)
			if (err == nil) != tc.wantSuccess {
				t.Fatalf("CreateProfile error = %v, want success=%v", err, tc.wantSuccess)
			}
			if tc.wantSuccess && added != 1 {
				t.Fatalf("CreateProfile added = %d, want 1", added)
			}
			if got := slices.Contains(manager.Profiles(), "work"); got != tc.wantMemoryCommit {
				t.Fatalf("memory contains work = %v, want %v", got, tc.wantMemoryCommit)
			}
			manager.mu.Lock()
			quarantine := manager.policyAuthorityError
			needsRestart := manager.profileCompositionNeedsRestart
			manager.mu.Unlock()
			if (quarantine != "") != tc.wantQuarantine || needsRestart != tc.wantQuarantine {
				t.Fatalf("quarantine=%q needsRestart=%v, want quarantine=%v", quarantine, needsRestart, tc.wantQuarantine)
			}
			if got := strings.Contains(quarantine, "profile composition commit outcome is unproved"); got != tc.wantQuarantine {
				t.Fatalf("quarantine reason %q does not match expected unresolved outcome", quarantine)
			}

			registryPath := filepath.Join(dir, "profiles.list")
			registry, readErr := os.ReadFile(registryPath)
			if tc.wantDiskCommit {
				if readErr != nil || !strings.Contains(string(registry), "work") {
					t.Fatalf("committed registry = %q, read error = %v", registry, readErr)
				}
			} else if !os.IsNotExist(readErr) {
				t.Fatalf("prepared transaction left a registry behind: %q, %v", registry, readErr)
			}

			undo, undoErr := config.ReadProfileCompositionUndo(filepath.Join(dir, "state"))
			if undoErr != nil {
				t.Fatal(undoErr)
			}
			if !tc.wantQuarantine && undo != nil {
				t.Fatalf("resolved transaction left journal %#v", undo)
			}
			if tc.wantQuarantine && undo != nil {
				t.Fatalf("unresolved transaction unexpectedly retained a journal: %#v", undo)
			}
			if tc.wantQuarantine {
				if _, err := manager.CreateProfile("later", nil); err == nil {
					t.Fatal("profile writes remained available after unresolved commit")
				}
			}
		})
	}
}

func TestSetTunnelProfilesPreparedCommitFailureRestoresDesiredAndMemory(t *testing.T) {
	manager, dir, store := newProfileCompositionManager(t, "one")
	declareWorkProfile(t, manager)
	seedProfileDesired(t, manager, store, "work", map[string]bool{"one": false})
	original, err := os.ReadFile(filepath.Join(dir, "one.toml"))
	if err != nil {
		t.Fatal(err)
	}
	epoch := profileEpoch(manager)
	commitHookCalls := 0
	commitHookPhase := config.ProfileCompositionUndoPhase("")
	manager.profileCompositionCommitHook = func(stateDir string) error {
		commitHookCalls++
		undo, undoErr := config.ReadProfileCompositionUndo(stateDir)
		if undoErr != nil {
			t.Errorf("read prepared journal in commit hook: %v", undoErr)
		} else if undo == nil {
			t.Error("commit hook ran without a prepared journal")
		} else {
			commitHookPhase = undo.Phase
		}
		if profileHasRole(manager, "work", "one") || profileRoleEnabled(manager, "one") {
			t.Error("new in-memory composition was visible before the commit marker")
		}
		desired, err := store.Load(context.Background())
		if err != nil {
			t.Errorf("read staged desired state: %v", err)
		} else if !desired.Roles["one"] {
			t.Errorf("desired state at commit boundary = %#v, want target role enabled", desired.Roles)
		}
		return errors.New("injected prepared-phase commit failure")
	}

	response := manager.Handle(context.Background(), Request{
		Version: 3, Method: "SetTunnelProfiles", Role: "one", Profiles: []string{"default", "work"},
	})
	if response.OK || response.APIError == nil || response.APIError.Code != "command_failed" {
		t.Fatalf("SetTunnelProfiles response after prepared-phase commit failure = %+v", response)
	}
	if commitHookCalls != 1 || commitHookPhase != config.ProfileUndoPrepared || !strings.Contains(response.Error, "injected prepared-phase commit failure") {
		t.Fatalf("prepared failure did not reach the injected marker exactly once: calls=%d phase=%q error=%q", commitHookCalls, commitHookPhase, response.Error)
	}
	if response.Snapshot != nil {
		t.Fatalf("failed SetTunnelProfiles published a runtime snapshot: %+v", response.Snapshot)
	}
	if profileHasRole(manager, "work", "one") || profileRoleEnabled(manager, "one") {
		t.Fatal("failed SetTunnelProfiles published the new composition")
	}
	if got := profileEpoch(manager); got != epoch {
		t.Fatalf("profile epoch = %d, want unchanged %d", got, epoch)
	}
	after, err := os.ReadFile(filepath.Join(dir, "one.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatal("prepared-phase failure did not restore the exact original role TOML")
	}
	desired, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if desired.Roles["one"] {
		t.Fatalf("prepared-phase failure did not restore desired state: %#v", desired.Roles)
	}
	if undo, err := config.ReadProfileCompositionUndo(filepath.Join(dir, "state")); err != nil || undo != nil {
		t.Fatalf("prepared journal after proven rollback = %#v, %v", undo, err)
	}
	manager.mu.Lock()
	quarantine := manager.policyAuthorityError
	manager.mu.Unlock()
	if quarantine != "" {
		t.Fatalf("proven rollback quarantined policy authority: %q", quarantine)
	}
	snapshot := manager.Snapshot()
	if role := profileSnapshotRole(t, snapshot, "one"); slices.Contains(role.Profiles, "work") || role.DesiredEnabled {
		t.Fatalf("prepared rollback left candidate state in runtime snapshot: %+v", role)
	}
	manager.mu.Lock()
	processStarted := manager.roles["one"].process != nil
	manager.mu.Unlock()
	if processStarted {
		t.Fatal("prepared rollback scheduled profile settlement")
	}
}

func TestSetTunnelProfilesActiveRemovalCommitFailureRestoresDesiredAndMemory(t *testing.T) {
	manager, dir, store := newProfileCompositionManager(t, "one")
	declareWorkProfile(t, manager)
	if _, err := manager.SetTunnelProfiles("one", []string{"default", "work"}); err != nil {
		t.Fatalf("seed active-profile membership: %v", err)
	}
	seedProfileDesired(t, manager, store, "work", map[string]bool{"one": true})
	original, err := os.ReadFile(filepath.Join(dir, "one.toml"))
	if err != nil {
		t.Fatal(err)
	}
	epoch := profileEpoch(manager)
	commitHookCalls := 0
	commitHookPhase := config.ProfileCompositionUndoPhase("")
	manager.profileCompositionCommitHook = func(stateDir string) error {
		commitHookCalls++
		undo, undoErr := config.ReadProfileCompositionUndo(stateDir)
		if undoErr != nil {
			t.Errorf("read prepared journal in commit hook: %v", undoErr)
		} else if undo == nil {
			t.Error("commit hook ran without a prepared journal")
		} else {
			commitHookPhase = undo.Phase
		}
		if !profileHasRole(manager, "work", "one") || !profileRoleEnabled(manager, "one") {
			t.Error("new in-memory composition was visible before the commit marker")
		}
		desired, err := store.Load(context.Background())
		if err != nil {
			t.Errorf("read staged desired state: %v", err)
		} else if desired.Roles["one"] {
			t.Errorf("desired state at commit boundary = %#v, want target role disabled", desired.Roles)
		}
		return errors.New("injected prepared-phase commit failure")
	}

	if _, err := manager.SetTunnelProfiles("one", []string{"default"}); err == nil {
		t.Fatal("SetTunnelProfiles succeeded after a prepared-phase commit failure")
	} else if !strings.Contains(err.Error(), "injected prepared-phase commit failure") {
		t.Fatalf("SetTunnelProfiles failure = %v, want the injected marker failure", err)
	}
	if commitHookCalls != 1 || commitHookPhase != config.ProfileUndoPrepared {
		t.Fatalf("prepared failure did not reach the marker exactly once: calls=%d phase=%q", commitHookCalls, commitHookPhase)
	}
	if !profileHasRole(manager, "work", "one") || !profileRoleEnabled(manager, "one") {
		t.Fatal("failed SetTunnelProfiles published the removal from the active profile")
	}
	if got := profileEpoch(manager); got != epoch {
		t.Fatalf("profile epoch = %d, want unchanged %d", got, epoch)
	}
	after, err := os.ReadFile(filepath.Join(dir, "one.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatal("prepared-phase failure did not restore the exact original role TOML")
	}
	desired, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !desired.Roles["one"] {
		t.Fatalf("prepared-phase failure did not restore desired state: %#v", desired.Roles)
	}
	if undo, err := config.ReadProfileCompositionUndo(filepath.Join(dir, "state")); err != nil || undo != nil {
		t.Fatalf("prepared journal after proven rollback = %#v, %v", undo, err)
	}
	manager.mu.Lock()
	quarantine := manager.policyAuthorityError
	manager.mu.Unlock()
	if quarantine != "" {
		t.Fatalf("proven rollback quarantined policy authority: %q", quarantine)
	}
}

func TestSetTunnelProfilesPublishesOnlyAfterCommittedMarker(t *testing.T) {
	manager, dir, store := newProfileCompositionManager(t, "one")
	declareWorkProfile(t, manager)
	if _, err := manager.SetTunnelProfiles("one", []string{"default", "work"}); err != nil {
		t.Fatalf("seed active-profile membership: %v", err)
	}
	seedProfileDesired(t, manager, store, "work", map[string]bool{"one": true})
	if err := manager.ConnectRole(context.Background(), "one"); err != nil {
		t.Fatalf("start role before active-profile removal: %v", err)
	}
	waitRoleState(t, manager, "one", true, true)

	manager.mu.Lock()
	process := manager.roles["one"].process
	manager.mu.Unlock()
	if process == nil {
		t.Fatal("role process is absent before the membership transaction")
	}
	epoch := profileEpoch(manager)
	commitHookCalls := 0
	commitHookPhase := config.ProfileCompositionUndoPhase("")
	manager.profileCompositionCommitHook = func(stateDir string) error {
		commitHookCalls++
		undo, undoErr := config.ReadProfileCompositionUndo(stateDir)
		if undoErr != nil {
			t.Errorf("read prepared journal in commit hook: %v", undoErr)
		} else if undo == nil {
			t.Error("commit hook ran without a prepared journal")
		} else {
			commitHookPhase = undo.Phase
		}
		loaded, err := config.Load(filepath.Join(dir, "one.toml"))
		if err != nil {
			t.Errorf("read staged role TOML: %v", err)
		} else if slices.Contains(loaded.Profiles, "work") {
			t.Errorf("role TOML at commit boundary still contains work: %v", loaded.Profiles)
		}
		desired, err := store.Load(context.Background())
		if err != nil {
			t.Errorf("read staged desired state: %v", err)
		} else if desired.Roles["one"] {
			t.Errorf("desired state at commit boundary = %#v, want one disabled", desired.Roles)
		}
		if !profileHasRole(manager, "work", "one") || !profileRoleEnabled(manager, "one") {
			t.Error("SetTunnelProfiles published memory before its committed marker")
		}
		if role := profileSnapshotRole(t, manager.Snapshot(), "one"); !slices.Contains(role.Profiles, "work") || !role.DesiredEnabled {
			t.Errorf("runtime snapshot exposed candidate composition before marker: %+v", role)
		}
		manager.mu.Lock()
		stillRunning := manager.roles["one"].process == process
		manager.mu.Unlock()
		if !stillRunning {
			t.Error("profile settlement started before the committed marker")
		}
		if got := profileEpoch(manager); got != epoch {
			t.Errorf("profile epoch at commit boundary = %d, want unchanged %d", got, epoch)
		}
		return config.MarkProfileCompositionCommitted(stateDir)
	}

	response := manager.Handle(context.Background(), Request{
		Version: 3, Method: "SetTunnelProfiles", Role: "one", Profiles: []string{"default"},
	})
	if !response.OK || response.Snapshot == nil {
		t.Fatalf("SetTunnelProfiles after committed marker: response=%+v", response)
	}
	if commitHookCalls != 1 || commitHookPhase != config.ProfileUndoPrepared {
		t.Fatalf("SetTunnelProfiles did not reach the prepared marker exactly once: calls=%d phase=%q", commitHookCalls, commitHookPhase)
	}
	if role := profileSnapshotRole(t, *response.Snapshot, "one"); slices.Contains(role.Profiles, "work") || role.DesiredEnabled {
		t.Fatalf("API snapshot did not publish committed role intent: %+v", role)
	}
	if got := profileEpoch(manager); got != epoch+1 {
		t.Fatalf("profile epoch = %d, want %d", got, epoch+1)
	}
	desired, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if desired.Roles["one"] {
		t.Fatalf("committed desired state = %#v, want one disabled", desired.Roles)
	}
	waitRoleState(t, manager, "one", false, false)
	if role := profileSnapshotRole(t, manager.Snapshot(), "one"); slices.Contains(role.Profiles, "work") || role.DesiredEnabled {
		t.Fatalf("settled runtime snapshot lost committed role intent: %+v", role)
	}
	if undo, err := config.ReadProfileCompositionUndo(manager.stateDir); err != nil || undo != nil {
		t.Fatalf("committed journal after cleanup = %#v, %v", undo, err)
	}
}

func TestSetTunnelProfilesInactiveMoveLeavesDesiredAndProcessUnchanged(t *testing.T) {
	manager, dir, store := newProfileCompositionManager(t, "one")
	declareWorkProfile(t, manager)
	if _, err := manager.CreateProfile("travel", nil); err != nil {
		t.Fatalf("CreateProfile(travel): %v", err)
	}
	if _, err := manager.SetTunnelProfiles("one", []string{"default", "work"}); err != nil {
		t.Fatalf("seed inactive membership: %v", err)
	}
	seedProfileDesired(t, manager, store, "default", map[string]bool{"one": false})
	if err := manager.ConnectRole(context.Background(), "one"); err != nil {
		t.Fatalf("start role in active profile: %v", err)
	}
	waitRoleState(t, manager, "one", true, true)

	beforeDesired, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	process := manager.roles["one"].process
	manager.mu.Unlock()
	epoch := profileEpoch(manager)
	if process == nil {
		t.Fatal("role process is absent before the inactive membership edit")
	}
	markerCalls, cleanupCalls := 0, 0
	manager.profileCompositionCommitHook = func(string) error {
		markerCalls++
		return errors.New("inactive membership move must not commit a journal")
	}
	manager.profileCompositionCleanupHook = func(string) error {
		cleanupCalls++
		return errors.New("inactive membership move must not clean up a journal")
	}
	// An existing directory at the exact journal path makes any attempted
	// atomic journal replacement fail on both Unix and Windows. The inactive
	// one-file path must never touch this cross-directory journal.
	journalPath := config.ProfileCompositionUndoPath(manager.stateDir)
	if err := os.Mkdir(journalPath, 0o700); err != nil {
		t.Fatalf("install no-journal sentinel: %v", err)
	}
	defer os.Remove(journalPath)

	response := manager.Handle(context.Background(), Request{
		Version: 3, Method: "SetTunnelProfiles", Role: "one", Profiles: []string{"default", "travel"},
	})
	if !response.OK || response.Snapshot == nil {
		t.Fatalf("SetTunnelProfiles inactive move: response=%+v", response)
	}
	if markerCalls != 0 || cleanupCalls != 0 {
		t.Fatalf("inactive move used composition journal hooks: marker=%d cleanup=%d", markerCalls, cleanupCalls)
	}
	role := profileSnapshotRole(t, *response.Snapshot, "one")
	if !slices.Equal(role.Profiles, []string{"default", "travel"}) || !role.DesiredEnabled {
		t.Fatalf("API snapshot after inactive move = %+v", role)
	}
	afterDesired, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterDesired) != string(beforeDesired) {
		t.Fatalf("inactive move changed desired.json: before=%s after=%s", beforeDesired, afterDesired)
	}
	loaded, err := config.Load(filepath.Join(dir, "one.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(loaded.Profiles, []string{"default", "travel"}) {
		t.Fatalf("role TOML membership = %v, want [default travel]", loaded.Profiles)
	}
	manager.mu.Lock()
	processUnchanged := manager.roles["one"].process == process
	manager.mu.Unlock()
	if !processUnchanged {
		t.Fatal("inactive membership move restarted or stopped the active role")
	}
	if got := profileEpoch(manager); got != epoch {
		t.Fatalf("profile settlement epoch = %d, want unchanged %d", got, epoch)
	}
	waitRoleState(t, manager, "one", true, true)
	journalInfo, err := os.Stat(journalPath)
	if err != nil || !journalInfo.IsDir() {
		t.Fatalf("inactive move changed the no-journal sentinel: info=%v err=%v", journalInfo, err)
	}
}

func TestSetProfileRolesPublishesOnlyAfterCommittedMarker(t *testing.T) {
	manager, _, store := newProfileCompositionManager(t, "one")
	declareWorkProfile(t, manager)
	seedProfileDesired(t, manager, store, "work", map[string]bool{"one": false})
	epoch := profileEpoch(manager)
	commitHookCalls := 0
	commitHookPhase := config.ProfileCompositionUndoPhase("")
	manager.profileCompositionCommitHook = func(stateDir string) error {
		commitHookCalls++
		undo, undoErr := config.ReadProfileCompositionUndo(stateDir)
		if undoErr != nil {
			t.Errorf("read prepared journal in commit hook: %v", undoErr)
		} else if undo == nil {
			t.Error("commit hook ran without a prepared journal")
		} else {
			commitHookPhase = undo.Phase
		}
		if profileHasRole(manager, "work", "one") || profileRoleEnabled(manager, "one") {
			t.Error("SetProfileRoles published memory before its committed marker")
		}
		if role := profileSnapshotRole(t, manager.Snapshot(), "one"); slices.Contains(role.Profiles, "work") || role.DesiredEnabled {
			t.Errorf("runtime snapshot exposed candidate composition before marker: %+v", role)
		}
		manager.mu.Lock()
		started := manager.roles["one"].process != nil
		manager.mu.Unlock()
		if started {
			t.Error("profile settlement started before the committed marker")
		}
		desired, err := store.Load(context.Background())
		if err != nil {
			t.Errorf("read staged desired state: %v", err)
		} else if !desired.Roles["one"] {
			t.Errorf("desired state at marker = %#v, want the target role enabled", desired.Roles)
		}
		if err := config.MarkProfileCompositionCommitted(stateDir); err != nil {
			return err
		}
		return errors.New("injected post-commit write error")
	}

	response := manager.Handle(context.Background(), Request{
		Version: 3, Method: "SetProfileRoles", Profile: "work", Roles: []string{"one"},
	})
	if !response.OK || response.Snapshot == nil {
		t.Fatalf("SetProfileRoles after confirmed committed marker: response=%+v", response)
	}
	if commitHookCalls != 1 || commitHookPhase != config.ProfileUndoPrepared {
		t.Fatalf("SetProfileRoles did not reach the prepared marker exactly once: calls=%d phase=%q", commitHookCalls, commitHookPhase)
	}
	if !profileHasRole(manager, "work", "one") || !profileRoleEnabled(manager, "one") {
		t.Fatal("confirmed commit was not published in memory")
	}
	if got := profileEpoch(manager); got != epoch+1 {
		t.Fatalf("profile epoch = %d, want %d", got, epoch+1)
	}
	desired, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !desired.Roles["one"] {
		t.Fatalf("committed desired state = %#v, want one enabled", desired.Roles)
	}
	if !slices.Contains(response.Snapshot.Profiles, "work") {
		t.Fatalf("API snapshot profiles = %v, want work", response.Snapshot.Profiles)
	}
	if role := profileSnapshotRole(t, *response.Snapshot, "one"); !slices.Contains(role.Profiles, "work") || !role.DesiredEnabled {
		t.Fatalf("API snapshot did not publish committed role intent: %+v", role)
	}
	waitRoleState(t, manager, "one", true, true)
	if role := profileSnapshotRole(t, manager.Snapshot(), "one"); !slices.Contains(role.Profiles, "work") || !role.DesiredEnabled {
		t.Fatalf("settled runtime snapshot lost committed role intent: %+v", role)
	}
	if undo, err := config.ReadProfileCompositionUndo(filepath.Join(manager.stateDir, "")); err != nil || undo != nil {
		t.Fatalf("committed journal after cleanup = %#v, %v", undo, err)
	}
}

func TestUnresolvedProfileCommitOutcomeQuarantinesWithoutPublishingOrSettling(t *testing.T) {
	manager, dir, store := newProfileCompositionManager(t, "one")
	declareWorkProfile(t, manager)
	seedProfileDesired(t, manager, store, "work", map[string]bool{"one": false})
	epoch := profileEpoch(manager)
	commitHookCalls := 0
	manager.profileCompositionCommitHook = func(stateDir string) error {
		commitHookCalls++
		if err := os.WriteFile(config.ProfileCompositionUndoPath(stateDir), []byte("{"), 0o600); err != nil {
			return err
		}
		return errors.New("injected marker error with unreadable durable outcome")
	}

	response := manager.Handle(context.Background(), Request{
		Version: 3, Method: "SetProfileRoles", Profile: "work", Roles: []string{"one"},
	})
	if response.OK || response.APIError == nil || response.APIError.Code != "command_failed" {
		t.Fatalf("unresolved composition response = %+v, want command failure", response)
	}
	if commitHookCalls != 1 || !strings.Contains(response.Error, "injected marker error with unreadable durable outcome") {
		t.Fatalf("unresolved case did not reach the injected marker exactly once: calls=%d error=%q", commitHookCalls, response.Error)
	}
	if response.Snapshot != nil {
		t.Fatalf("failed API response published a runtime snapshot: %+v", response.Snapshot)
	}

	role, err := config.Load(filepath.Join(dir, "one.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(role.Profiles, "work") {
		t.Fatalf("unresolved disk image does not show the attempted composition: %v", role.Profiles)
	}
	desired, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !desired.Roles["one"] {
		t.Fatalf("unresolved durable desired state = %#v, want the attempted state retained", desired.Roles)
	}
	if undo, err := config.ReadProfileCompositionUndo(manager.stateDir); err == nil || undo != nil {
		t.Fatalf("unreadable journal outcome = %#v, %v; want read error", undo, err)
	}

	if profileHasRole(manager, "work", "one") || profileRoleEnabled(manager, "one") {
		t.Fatal("unresolved disk transaction was published in Manager memory")
	}
	if got := profileEpoch(manager); got != epoch {
		t.Fatalf("settlement epoch advanced for unresolved transaction: %d -> %d", epoch, got)
	}
	snapshot := manager.Snapshot()
	if role := profileSnapshotRole(t, snapshot, "one"); slices.Contains(role.Profiles, "work") || role.DesiredEnabled {
		t.Fatalf("quarantined runtime snapshot exposed unresolved disk state: %+v", role)
	}
	if snapshot.RouteAuthorityError == "" || !strings.Contains(snapshot.RouteAuthorityError, "commit outcome is unproved") {
		t.Fatalf("unresolved outcome did not quarantine route authority: %+v", snapshot)
	}
	if snapshot.RouteAuthorityReady {
		t.Fatalf("unresolved outcome left route authority ready: %+v", snapshot)
	}
	manager.mu.Lock()
	processStarted := manager.roles["one"].process != nil
	needsRestart := manager.profileCompositionNeedsRestart
	manager.mu.Unlock()
	if processStarted || !needsRestart {
		t.Fatalf("unresolved outcome started settlement or missed restart fence: process=%v needsRestart=%v", processStarted, needsRestart)
	}
	mutationErr := manager.SetActiveProfile("default")
	if mutationErr == nil || !strings.Contains(mutationErr.Error(), "while policy authority is blocked:") || !strings.Contains(mutationErr.Error(), snapshot.RouteAuthorityError) {
		t.Fatalf("profile switch was not rejected by the profile-composition authority blocker: err=%v blocker=%q", mutationErr, snapshot.RouteAuthorityError)
	}
}

func TestProfileCompositionRollbackFailureQuarantinesAndRetainsPreparedJournal(t *testing.T) {
	manager, dir, store := newProfileCompositionManager(t, "one")
	declareWorkProfile(t, manager)
	seedProfileDesired(t, manager, store, "work", map[string]bool{"one": false})
	epoch := profileEpoch(manager)
	rolePath := filepath.Join(dir, "one.toml")
	commitHookCalls := 0
	manager.profileCompositionCommitHook = func(string) error {
		commitHookCalls++
		if err := os.Remove(rolePath); err != nil {
			return err
		}
		if err := os.Mkdir(rolePath, 0o700); err != nil {
			return err
		}
		return errors.New("injected prepared-marker write failure")
	}

	response := manager.Handle(context.Background(), Request{
		Version: 3, Method: "SetProfileRoles", Profile: "work", Roles: []string{"one"},
	})
	if response.OK || response.APIError == nil || response.APIError.Code != "command_failed" {
		t.Fatalf("rollback-failure API response = %+v, want command failure", response)
	}
	if commitHookCalls != 1 || !strings.Contains(response.Error, "injected prepared-marker write failure") {
		t.Fatalf("rollback-failure case did not reach the injected marker exactly once: calls=%d error=%q", commitHookCalls, response.Error)
	}
	if response.Snapshot != nil {
		t.Fatalf("rollback-failure response published a runtime snapshot: %+v", response.Snapshot)
	}
	undo, err := config.ReadProfileCompositionUndo(manager.stateDir)
	if err != nil || undo == nil || undo.Phase != config.ProfileUndoPrepared {
		t.Fatalf("rollback failure journal = %#v, %v; want retained prepared record", undo, err)
	}
	if profileHasRole(manager, "work", "one") || profileRoleEnabled(manager, "one") {
		t.Fatal("rollback failure published the candidate in Manager memory")
	}
	if got := profileEpoch(manager); got != epoch {
		t.Fatalf("settlement epoch advanced after rollback failure: %d -> %d", epoch, got)
	}
	snapshot := manager.Snapshot()
	if role := profileSnapshotRole(t, snapshot, "one"); slices.Contains(role.Profiles, "work") || role.DesiredEnabled {
		t.Fatalf("rollback failure published candidate state in runtime snapshot: %+v", role)
	}
	if snapshot.RouteAuthorityError == "" || !strings.Contains(snapshot.RouteAuthorityError, "rollback is unproved") {
		t.Fatalf("rollback failure did not quarantine route authority: %+v", snapshot)
	}
	if snapshot.RouteAuthorityReady {
		t.Fatalf("rollback failure left route authority ready: %+v", snapshot)
	}
	manager.mu.Lock()
	processStarted := manager.roles["one"].process != nil
	needsRestart := manager.profileCompositionNeedsRestart
	manager.mu.Unlock()
	if processStarted || !needsRestart {
		t.Fatalf("rollback failure started settlement or missed restart fence: process=%v needsRestart=%v", processStarted, needsRestart)
	}
	mutationErr := manager.SetActiveProfile("default")
	if mutationErr == nil || !strings.Contains(mutationErr.Error(), "while policy authority is blocked:") || !strings.Contains(mutationErr.Error(), snapshot.RouteAuthorityError) {
		t.Fatalf("profile switch was not rejected by the rollback authority blocker: err=%v blocker=%q", mutationErr, snapshot.RouteAuthorityError)
	}
}

func TestCommittedProfileJournalCleanupFailureDoesNotFailTransaction(t *testing.T) {
	manager, dir, _ := newProfileCompositionManager(t)
	cleanupHookCalls := 0
	manager.profileCompositionCleanupHook = func(string) error {
		cleanupHookCalls++
		return errors.New("injected cleanup failure")
	}

	response := manager.Handle(context.Background(), Request{Version: 3, Method: "CreateProfile", Profile: "work"})
	if !response.OK || response.Snapshot == nil {
		t.Fatalf("CreateProfile API response = %+v, want success with snapshot", response)
	}
	if cleanupHookCalls != 1 {
		t.Fatalf("committed cleanup was not injected exactly once: calls=%d", cleanupHookCalls)
	}
	if !slices.Contains(manager.Profiles(), "work") {
		t.Fatal("committed profile was not published")
	}
	if !slices.Contains(response.Snapshot.Profiles, "work") || response.Snapshot.ProfileDefaults["work"] != config.BypassDirect {
		t.Fatalf("cleanup failure API snapshot = %+v, want committed work profile and direct preference", response.Snapshot)
	}
	undo, err := config.ReadProfileCompositionUndo(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if undo == nil || undo.Phase != config.ProfileUndoCommitted {
		t.Fatalf("cleanup failure journal = %#v, want committed record for startup retry", undo)
	}
	manager.mu.Lock()
	quarantine := manager.policyAuthorityError
	manager.mu.Unlock()
	if quarantine != "" {
		t.Fatalf("committed cleanup failure quarantined policy authority: %q", quarantine)
	}

	// This is the startup recovery step that retries removal of a committed
	// journal before the restarted Manager loads the committed composition.
	if err := config.RecoverProfileCompositionUndo(filepath.Join(dir, "state"), dir); err != nil {
		t.Fatalf("startup retry of committed journal cleanup: %v", err)
	}
	if undo, err := config.ReadProfileCompositionUndo(filepath.Join(dir, "state")); err != nil || undo != nil {
		t.Fatalf("journal after startup cleanup retry = %#v, %v", undo, err)
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.toml"))
	if err != nil {
		t.Fatal(err)
	}
	restarted := hermeticLifecycleManager(t, dir, paths)
	restartedSnapshot := restarted.Snapshot()
	if !slices.Contains(restartedSnapshot.Profiles, "work") || restartedSnapshot.ProfileDefaults["work"] != config.BypassDirect {
		t.Fatalf("restart lost committed profile after cleanup retry: %+v", restartedSnapshot)
	}
}
