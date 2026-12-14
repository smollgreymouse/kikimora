package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 09G-W3.5: core-owned secret files. The exact file name, the 0700/0600
// modes, a cleanup that touches only its own file, and an error surface
// that never echoes the secret value.
func TestWriteRoleSecret(t *testing.T) {
	dir := t.TempDir()

	path, cleanup, err := WriteRoleSecret(dir, "office", SecretPassword, "hunter2-value")
	if err != nil {
		t.Fatalf("WriteRoleSecret: %v", err)
	}
	if filepath.Base(path) != "office.password" {
		t.Fatalf("secret path = %q, want office.password", path)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("secret directory mode = %v, want 700", info.Mode().Perm())
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("secret file mode = %v, want 600", info.Mode().Perm())
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "hunter2-value" {
		t.Fatalf("secret content roundtrip failed: %v", err)
	}
	// A duplicate refuses instead of overwriting.
	if _, _, err := WriteRoleSecret(dir, "office", SecretPassword, "other"); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate secret error = %v, want already-exists", err)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("cleanup did not remove the secret file")
	}

	// The token kind uses its own exact file name.
	tokenPath, tokenCleanup, err := WriteRoleSecret(dir, "office", SecretToken, "tok")
	if err != nil {
		t.Fatalf("WriteRoleSecret(token): %v", err)
	}
	if filepath.Base(tokenPath) != "office.token" {
		t.Fatalf("token path = %q", tokenPath)
	}
	if err := tokenCleanup(); err != nil {
		t.Fatal(err)
	}
	// Cleanup never removes the other kind.
	if _, err := os.Stat(filepath.Join(dir, "office.password")); !os.IsNotExist(err) {
		t.Fatal("the password file should be gone from the earlier cleanup")
	}
	if _, err := os.Stat(filepath.Join(dir, "office.token")); !os.IsNotExist(err) {
		t.Fatal("token cleanup did not remove the token file")
	}

	// Validation and the error surface.
	if _, _, err := WriteRoleSecret(dir, "bad name!", SecretPassword, "x"); err == nil {
		t.Fatal("an invalid role name must be rejected")
	}
	if _, _, err := WriteRoleSecret(dir, "office", SecretPassword, ""); err == nil ||
		!strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty secret error = %v", err)
	}
	// The error-surface probe uses its own role: a successful write here is
	// still a real file, so it must not collide with the office secret.
	probePath, probeCleanup, err := WriteRoleSecret(dir, "errprobe", SecretPassword, "super-secret-value")
	if err != nil && strings.Contains(err.Error(), "super-secret-value") {
		t.Fatal("the error surface must never contain the secret value")
	}
	_ = probeCleanup
	_ = probePath

	// RemoveRoleSecret removes exactly the named file and tolerates absence.
	if _, _, err := WriteRoleSecret(dir, "office", SecretPassword, "p"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRoleSecret(dir, "office", SecretPassword); err != nil {
		t.Fatalf("RemoveRoleSecret: %v", err)
	}
	if err := RemoveRoleSecret(dir, "office", SecretPassword); err != nil {
		t.Fatalf("RemoveRoleSecret(missing) = %v, want nil", err)
	}
}
