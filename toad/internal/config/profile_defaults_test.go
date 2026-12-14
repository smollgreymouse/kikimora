package config

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

// 09G-W4.1: the durable profile-default preference store. Missing file is
// empty; malformed content is a hard error; writes are 0600 and validated.
func TestProfileDefaultsStore(t *testing.T) {
	dir := t.TempDir()

	// Missing file -> empty map, nil error.
	value, err := ReadProfileDefaults(dir)
	if err != nil {
		t.Fatalf("read missing defaults: %v", err)
	}
	if len(value.Profiles) != 0 {
		t.Fatalf("missing file must read empty, got %v", value.Profiles)
	}

	// A valid write persists 0600 and roundtrips.
	value.Profiles = map[string]string{"home": "awg-home", "work": BypassDirect}
	if err := WriteProfileDefaults(dir, value); err != nil {
		t.Fatalf("write: %v", err)
	}
	info, err := os.Stat(ProfileDefaultsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("profile-defaults mode = %o, want 600", perm)
	}
	loaded, err := ReadProfileDefaults(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Profiles["home"] != "awg-home" || loaded.Profiles["work"] != BypassDirect {
		t.Fatalf("roundtrip mismatch: %v", loaded.Profiles)
	}

	// Malformed JSON is a hard error.
	if err := os.WriteFile(ProfileDefaultsPath(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProfileDefaults(dir); err == nil {
		t.Fatal("malformed JSON must be a hard error")
	}
	// A wrong schema is a hard error.
	if err := os.WriteFile(ProfileDefaultsPath(dir), []byte(`{"schema":9,"profiles":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProfileDefaults(dir); err == nil ||
		!strings.Contains(err.Error(), "schema") {
		t.Fatalf("schema error = %v", err)
	}
	// An invalid profile key or mode is a hard error.
	if err := os.WriteFile(ProfileDefaultsPath(dir),
		[]byte(`{"schema":1,"profiles":{"bad name!":"direct"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProfileDefaults(dir); err == nil {
		t.Fatal("an invalid profile key must be a hard error")
	}
	if err := os.WriteFile(ProfileDefaultsPath(dir),
		[]byte(`{"schema":1,"profiles":{"home":"bad mode!"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProfileDefaults(dir); err == nil {
		t.Fatal("an invalid mode must be a hard error")
	}

	// RemoveProfileDefault drops exactly one entry.
	if err := WriteProfileDefaults(dir, ProfileDefaults{Profiles: map[string]string{
		"home": "awg-home", "work": BypassDirect,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := RemoveProfileDefault(dir, "home"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	loaded, err = ReadProfileDefaults(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := loaded.Profiles["home"]; exists {
		t.Fatal("home survived the remove")
	}
	if loaded.Profiles["work"] != BypassDirect {
		t.Fatal("work must survive the remove")
	}
	// Removing an absent entry is a no-op.
	if err := RemoveProfileDefault(dir, "ghost"); err != nil {
		t.Fatalf("remove(absent) = %v", err)
	}
}
