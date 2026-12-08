package config

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

const (
	profileCompositionCrashBoundaryEnv = "KIKIMORA_PROFILE_COMPOSITION_CRASH_BOUNDARY"
	profileCompositionCrashConfigEnv   = "KIKIMORA_PROFILE_COMPOSITION_CONFIG_DIR"
	profileCompositionCrashStateEnv    = "KIKIMORA_PROFILE_COMPOSITION_STATE_DIR"
)

func TestMarkProfileCompositionCommittedRequiresJournal(t *testing.T) {
	if err := MarkProfileCompositionCommitted(t.TempDir()); err == nil {
		t.Fatal("a missing undo journal must not be treated as a committed transaction")
	}
}

func TestRecoverProfileCompositionUndoRejectsUnknownSchema2Phase(t *testing.T) {
	stateDir := t.TempDir()
	undo := ProfileCompositionUndo{Schema: ProfileCompositionUndoSchema, Phase: "commit_pending"}
	data, err := json.Marshal(undo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ProfileCompositionUndoPath(stateDir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverProfileCompositionUndo(stateDir, t.TempDir()); err == nil {
		t.Fatal("an unknown commit phase must fail closed")
	}
}

func TestRecoverProfileCompositionUndoKeepsSchema1RollbackCompatibility(t *testing.T) {
	stateDir := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(configDir, "one.toml")
	if err := os.WriteFile(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	undo := ProfileCompositionUndo{
		Schema: 1,
		Files: []ProfileUndoFile{{
			Kind: "role", Name: "one", Existed: true, Mode: 0o600, Data: []byte("old"),
		}},
	}
	data, err := json.Marshal(undo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ProfileCompositionUndoPath(stateDir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverProfileCompositionUndo(stateDir, configDir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old" {
		t.Fatalf("schema-1 recovery restored %q, want old", got)
	}
	if _, err := os.Stat(ProfileCompositionUndoPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("schema-1 journal remains after proven rollback: %v", err)
	}
}

type profileCompositionFileImage struct {
	data []byte
	mode os.FileMode
}

func TestProfileCompositionCrashBoundaryHelper(t *testing.T) {
	boundaryText := os.Getenv(profileCompositionCrashBoundaryEnv)
	if boundaryText == "" {
		return
	}
	boundary, err := strconv.Atoi(boundaryText)
	if err != nil {
		t.Fatalf("parse crash boundary %q: %v", boundaryText, err)
	}
	configDir := os.Getenv(profileCompositionCrashConfigEnv)
	stateDir := os.Getenv(profileCompositionCrashStateEnv)
	if configDir == "" || stateDir == "" {
		t.Fatal("crash helper requires config and state directories")
	}

	tx, err := PrepareProfileComposition(configDir, profileCompositionCrashPlan())
	if err != nil {
		t.Fatalf("prepare profile composition: %v", err)
	}
	undo := ProfileCompositionUndo{Schema: ProfileCompositionUndoSchema}
	for _, image := range tx.Snapshots() {
		undo.Files = append(undo.Files, ProfileUndoFile{
			Kind: "role", Name: image.Role, Existed: image.Existed,
			Mode: uint32(image.Mode.Perm()), Data: image.Data,
		})
	}
	if image := tx.Registry(); image != nil {
		undo.Files = append(undo.Files, ProfileUndoFile{
			Kind: "registry", Existed: image.Existed,
			Mode: uint32(image.Mode.Perm()), Data: image.Data,
		})
	}
	if image := tx.Defaults(); image != nil {
		undo.Files = append(undo.Files, ProfileUndoFile{
			Kind: "defaults", Existed: image.Existed,
			Mode: uint32(image.Mode.Perm()), Data: image.Data,
		})
	}
	desiredPath := filepath.Join(stateDir, "desired.json")
	desiredBefore, err := os.ReadFile(desiredPath)
	if err != nil {
		t.Fatal(err)
	}
	undo.Files = append(undo.Files, ProfileUndoFile{
		Kind: "desired", Name: "desired.json", Existed: true, Mode: 0o600, Data: desiredBefore,
	})
	if err := WriteProfileCompositionUndo(stateDir, undo); err != nil {
		t.Fatalf("write prepared journal: %v", err)
	}

	if boundary <= 4 {
		writePaths := profileCompositionCrashWritePaths(configDir)
		expectedPath := writePaths[boundary-1]
		tx.afterFileWrite = func(path string) {
			if path == expectedPath {
				os.Exit(73)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit profile composition: %v", err)
	}
	if err := fsutil.WriteAtomicFile(desiredPath, profileCompositionDesiredAfter, 0o600); err != nil {
		t.Fatalf("write target desired state: %v", err)
	}
	if boundary == 5 {
		os.Exit(73)
	}
	if err := MarkProfileCompositionCommitted(stateDir); err != nil {
		t.Fatalf("mark profile composition committed: %v", err)
	}
	if boundary == 6 {
		os.Exit(73)
	}
	os.Exit(74)
}

func TestProfileCompositionUndoCrashRecoveryAtEveryWriteBoundary(t *testing.T) {
	for boundary := 1; boundary <= 6; boundary++ {
		t.Run(strconv.Itoa(boundary), func(t *testing.T) {
			configDir := filepath.Join(t.TempDir(), "configs")
			stateDir := filepath.Join(filepath.Dir(configDir), "state")
			if err := os.MkdirAll(configDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			seedTunnel(t, configDir, "alpha", "default")
			seedTunnel(t, configDir, "beta", "default")
			if err := os.WriteFile(declaredProfilesPath(configDir), []byte("default\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := WriteProfileDefaults(configDir, ProfileDefaults{Profiles: map[string]string{"default": "alpha"}}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stateDir, "desired.json"), profileCompositionDesiredBefore, 0o600); err != nil {
				t.Fatal(err)
			}

			paths := []string{
				filepath.Join(configDir, "alpha.toml"),
				filepath.Join(configDir, "beta.toml"),
				declaredProfilesPath(configDir),
				ProfileDefaultsPath(configDir),
				filepath.Join(stateDir, "desired.json"),
			}
			originals := make(map[string]profileCompositionFileImage, len(paths))
			for _, path := range paths {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				originals[path] = profileCompositionFileImage{data: data, mode: info.Mode().Perm()}
			}

			cmd := exec.Command(os.Args[0], "-test.run=^TestProfileCompositionCrashBoundaryHelper$")
			cmd.Env = append(os.Environ(),
				profileCompositionCrashBoundaryEnv+"="+strconv.Itoa(boundary),
				profileCompositionCrashConfigEnv+"="+configDir,
				profileCompositionCrashStateEnv+"="+stateDir,
			)
			output, err := cmd.CombinedOutput()
			exitErr, ok := err.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != 73 {
				t.Fatalf("crash helper boundary %d: error=%v output=%s", boundary, err, output)
			}

			if err := RecoverProfileCompositionUndo(stateDir, configDir); err != nil {
				t.Fatalf("recover after boundary %d: %v", boundary, err)
			}
			if boundary <= 5 {
				assertProfileCompositionFiles(t, originals)
			} else {
				assertProfileCompositionCommitted(t, configDir, stateDir)
			}
			if undo, err := ReadProfileCompositionUndo(stateDir); err != nil || undo != nil {
				t.Fatalf("journal after recovery = %#v, %v", undo, err)
			}
			if err := RecoverProfileCompositionUndo(stateDir, configDir); err != nil {
				t.Fatalf("idempotent recovery after boundary %d: %v", boundary, err)
			}
			if boundary <= 5 {
				assertProfileCompositionFiles(t, originals)
			} else {
				assertProfileCompositionCommitted(t, configDir, stateDir)
			}
		})
	}
}

func profileCompositionCrashPlan() ProfileCompositionPlan {
	declared := []string{"default", "work"}
	defaults := map[string]string{"default": "beta", "work": "beta"}
	return ProfileCompositionPlan{
		Memberships: []ProfileMembership{
			{Role: "alpha", Profiles: []string{"default", "work"}},
			{Role: "beta", Profiles: []string{"default", "work"}},
		},
		DeclaredProfiles: &declared,
		ProfileDefaults:  &defaults,
	}
}

func profileCompositionCrashWritePaths(configDir string) []string {
	return []string{
		filepath.Join(configDir, "alpha.toml"),
		filepath.Join(configDir, "beta.toml"),
		declaredProfilesPath(configDir),
		ProfileDefaultsPath(configDir),
	}
}

func assertProfileCompositionFiles(t *testing.T, want map[string]profileCompositionFileImage) {
	t.Helper()
	for path, expected := range want {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read restored %s: %v", filepath.Base(path), err)
		}
		if !bytes.Equal(got, expected.data) {
			t.Fatalf("%s was not restored byte-exactly: got %q want %q", filepath.Base(path), got, expected.data)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != expected.mode {
			t.Fatalf("%s mode = %04o, want %04o", filepath.Base(path), info.Mode().Perm(), expected.mode)
		}
	}
}

func assertProfileCompositionCommitted(t *testing.T, configDir, stateDir string) {
	t.Helper()
	for _, role := range []string{"alpha", "beta"} {
		cfg, err := Load(filepath.Join(configDir, role+".toml"))
		if err != nil {
			t.Fatalf("load committed role %s: %v", role, err)
		}
		if !reflect.DeepEqual(cfg.Profiles, []string{"default", "work"}) {
			t.Fatalf("committed role %s profiles = %v", role, cfg.Profiles)
		}
	}
	registry, err := os.ReadFile(declaredProfilesPath(configDir))
	if err != nil || string(registry) != "default\nwork\n" {
		t.Fatalf("committed profile registry = %q, %v", registry, err)
	}
	defaults, err := ReadProfileDefaults(configDir)
	if err != nil || !reflect.DeepEqual(defaults.Profiles, map[string]string{"default": "beta", "work": "beta"}) {
		t.Fatalf("committed profile defaults = %#v, %v", defaults.Profiles, err)
	}
	desired, err := os.ReadFile(filepath.Join(stateDir, "desired.json"))
	if err != nil || !bytes.Equal(desired, profileCompositionDesiredAfter) {
		t.Fatalf("committed desired state = %q, %v", desired, err)
	}
}

var (
	profileCompositionDesiredBefore = []byte(`{"schema":2,"active_profile":"default","roles":{"alpha":true,"beta":false}}`)
	profileCompositionDesiredAfter  = []byte(`{"schema":2,"active_profile":"work","roles":{"alpha":false,"beta":true}}`)
)
