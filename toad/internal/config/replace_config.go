package config

import (
	"bytes"
	"fmt"
	"os"

	"github.com/BurntSushi/toml"

	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

// 09G-W5.7: an edit replaces the role TOML durably and verifies the result
// before it becomes the running configuration. The path and its mode are the
// live ones, never a new file: a replacement that changed the mode would widen
// the credential surface of a config that carries keys.

// ReplaceTunnelConfig writes candidate to path through the shared durable
// primitive, preserving the existing file mode, and then re-reads the file with
// the real loader. A candidate that does not load back is an error, never a
// silently broken role at the next core start.
func ReplaceTunnelConfig(path string, candidate *Config) error {
	if candidate == nil {
		return fmt.Errorf("there is no configuration to write")
	}
	if err := candidate.Validate(); err != nil {
		return fmt.Errorf("refuse to write an invalid configuration: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o600
	}
	var buffer bytes.Buffer
	if err := toml.NewEncoder(&buffer).Encode(candidate); err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	if err := fsutil.WriteAtomicFile(path, buffer.Bytes(), mode); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	written, err := Load(path)
	if err != nil {
		return fmt.Errorf("%s is not usable after the write: %w", path, err)
	}
	// The identity fields must survive the encode/decode round trip exactly:
	// a silently normalized name or interface would break every later command
	// that addresses this role.
	if written.Name != candidate.Name || written.Interface != candidate.Interface {
		return fmt.Errorf("%s did not round-trip its identity (name %q/%q, interface %q/%q)",
			path, written.Name, candidate.Name, written.Interface, candidate.Interface)
	}
	return nil
}
