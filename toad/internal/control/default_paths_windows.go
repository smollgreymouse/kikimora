//go:build windows

package control

import (
	"os"
	"path/filepath"
)

// 09G-W3.1: the platform-exact defaults of the live role lifecycle roots on
// Windows. Shared logic must never embed Unix paths.

func windowsProgramDataBase() string {
	if base := os.Getenv("ProgramData"); base != "" {
		return base
	}
	return `C:\ProgramData`
}

// defaultRoleStateRoot is the mutable per-role state root below the packaged
// data root.
func defaultRoleStateRoot() string {
	return filepath.Join(windowsProgramDataBase(), "Kikimora", "state", "toads")
}

// defaultSecretsDir is the core-owned per-role secret directory.
func defaultSecretsDir() string {
	return filepath.Join(windowsProgramDataBase(), "Kikimora", "secrets")
}
