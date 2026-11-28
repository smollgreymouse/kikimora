package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

// 09G-W3.5: core-owned per-role secret files. OpenConnect credentials never
// travel through TOML from the desktop: the core writes them into its own
// secret directory and the role configuration only carries the path.

// SecretKind selects the file the secret lands in.
type SecretKind string

const (
	SecretPassword SecretKind = "password"
	SecretToken    SecretKind = "token"
)

// RoleSecretPath derives the exact file WriteRoleSecret writes for one role and
// kind (09G-W5.7). The edit path needs the same path W3 creation used so it can
// snapshot the previous image and restore it on rollback. It returns an error
// for an invalid role name or kind rather than guessing a path.
func RoleSecretPath(dir, role string, kind SecretKind) (string, error) {
	if !ValidateInstanceName(role) {
		return "", fmt.Errorf("invalid role name %q", role)
	}
	switch kind {
	case SecretPassword:
		return filepath.Join(dir, role+".password"), nil
	case SecretToken:
		return filepath.Join(dir, role+".token"), nil
	default:
		return "", fmt.Errorf("unknown secret kind %q", kind)
	}
}

// WriteRoleSecret persists one role secret durably and returns its path with
// a cleanup closure. Rules: a valid role name, a nonempty value, a 0700
// directory, an exact <role>.password / <role>.token file name, a 0600
// durable atomic write, and an error surface that never contains the secret
// value. The cleanup removes only the exact file this call created, so a
// rolled-back create never takes a pre-existing secret with it.
func WriteRoleSecret(dir, role string, kind SecretKind, value string) (path string, cleanup func() error, err error) {
	if !ValidateInstanceName(role) {
		return "", nil, fmt.Errorf("invalid role name %q", role)
	}
	if value == "" {
		return "", nil, fmt.Errorf("secret value is empty")
	}
	var filename string
	switch kind {
	case SecretPassword:
		filename = role + ".password"
	case SecretToken:
		filename = role + ".token"
	default:
		return "", nil, fmt.Errorf("unknown secret kind %q", kind)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create the secret directory: %w", err)
	}
	// MkdirAll applies the process umask; the contract is an exact 0700
	// regardless of it.
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("tighten the secret directory: %w", err)
	}
	path = filepath.Join(dir, filename)
	if _, err := os.Stat(path); err == nil {
		return "", nil, fmt.Errorf("secret %q already exists", filename)
	} else if !os.IsNotExist(err) {
		return "", nil, fmt.Errorf("inspect %s: %w", path, err)
	}
	if err := fsutil.WriteAtomicFile(path, []byte(value), 0o600); err != nil {
		return "", nil, fmt.Errorf("write the secret file: %w", err)
	}
	if data, readErr := os.ReadFile(path); readErr != nil || string(data) != value {
		_ = fsutil.RemoveDurable(path)
		return "", nil, fmt.Errorf("verify the secret file: %w", readErr)
	}
	return path, func() error { return fsutil.RemoveDurable(path) }, nil
}

// RemoveRoleSecret deletes exactly one core-owned secret file. A missing
// file is not an error: the remove transaction's ancillary cleanup may run
// for a role that never carried this kind.
func RemoveRoleSecret(dir, role string, kind SecretKind) error {
	var filename string
	switch kind {
	case SecretPassword:
		filename = role + ".password"
	case SecretToken:
		filename = role + ".token"
	default:
		return fmt.Errorf("unknown secret kind %q", kind)
	}
	if !ValidateInstanceName(role) {
		return fmt.Errorf("invalid role name %q", role)
	}
	path := filepath.Join(dir, filename)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return nil
}
