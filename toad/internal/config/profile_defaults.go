package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

// 09G-W4.1: the durable per-profile default-route preference. This is
// profile metadata — the operator's staged "when this profile is active, its
// default traffic goes here" choice. bypass.conf retains the configured owner;
// all-off is a runtime-only direct policy rendered without the synthetic
// catch-all, so a stopped role can remain the dormant configured owner.

const ProfileDefaultsSchema = 1

type ProfileDefaults struct {
	Schema   int               `json:"schema"`
	Profiles map[string]string `json:"profiles"`
}

// ProfileDefaultsPath is where the preference file lives: next to the
// profile registry, not inside the generated Leshy state.
func ProfileDefaultsPath(configDir string) string {
	return filepath.Join(configDir, "profile-defaults.json")
}

// ReadProfileDefaults loads the preference file. A missing file is an empty
// map with nil error; malformed JSON, a wrong schema, an invalid profile key
// or an invalid mode is a hard error.
func ReadProfileDefaults(configDir string) (ProfileDefaults, error) {
	data, err := os.ReadFile(ProfileDefaultsPath(configDir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ProfileDefaults{Schema: ProfileDefaultsSchema, Profiles: map[string]string{}}, nil
		}
		return ProfileDefaults{}, fmt.Errorf("read profile defaults: %w", err)
	}
	var value ProfileDefaults
	if err := json.Unmarshal(data, &value); err != nil {
		return ProfileDefaults{}, fmt.Errorf("decode profile defaults: %w", err)
	}
	if value.Schema != ProfileDefaultsSchema {
		return ProfileDefaults{}, fmt.Errorf("unsupported profile-defaults schema %d", value.Schema)
	}
	if value.Profiles == nil {
		value.Profiles = map[string]string{}
	}
	for profile, mode := range value.Profiles {
		if !ValidateInstanceName(profile) {
			return ProfileDefaults{}, fmt.Errorf("invalid profile name %q in profile defaults", profile)
		}
		if err := ValidateProfileDefaultMode(mode); err != nil {
			return ProfileDefaults{}, fmt.Errorf("profile %q: %w", profile, err)
		}
	}
	return value, nil
}

// ValidateProfileDefaultMode reports whether mode is "direct" or a valid
// role name.
func ValidateProfileDefaultMode(mode string) error {
	if mode == BypassDirect {
		return nil
	}
	if !ValidateInstanceName(mode) {
		return fmt.Errorf("invalid default-route mode %q", mode)
	}
	return nil
}

// WriteProfileDefaults persists the preference map durably with 0600.
func WriteProfileDefaults(configDir string, value ProfileDefaults) error {
	value.Schema = ProfileDefaultsSchema
	if value.Profiles == nil {
		value.Profiles = map[string]string{}
	}
	for profile, mode := range value.Profiles {
		if !ValidateInstanceName(profile) {
			return fmt.Errorf("invalid profile name %q in profile defaults", profile)
		}
		if err := ValidateProfileDefaultMode(mode); err != nil {
			return fmt.Errorf("profile %q: %w", profile, err)
		}
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("encode profile defaults: %w", err)
	}
	data = append(data, '\n')
	return fsutil.WriteAtomicFile(ProfileDefaultsPath(configDir), data, 0o600)
}

// RemoveProfileDefault drops one profile's entry from the persisted map
// (profile remove, 09G-W4.6).
func RemoveProfileDefault(configDir, profile string) error {
	value, err := ReadProfileDefaults(configDir)
	if err != nil {
		return err
	}
	if _, exists := value.Profiles[profile]; !exists {
		return nil
	}
	delete(value.Profiles, profile)
	return WriteProfileDefaults(configDir, value)
}
