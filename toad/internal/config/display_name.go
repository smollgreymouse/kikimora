package config

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 09G-W5.1: the stable technical identity of a role is Config.Name and never
// changes. What the operator renames is DisplayName, a label with no uniqueness
// requirement and no effect on any control/API address.

// maxDisplayNameRunes bounds the user-visible label. It is a presentation
// limit, not an identity limit.
const maxDisplayNameRunes = 80

// ValidateDisplayName rejects a label that could not be rendered honestly.
// An empty value is valid and means "use Name".
func ValidateDisplayName(value string) error {
	if value == "" {
		return nil
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("the display name must not start or end with whitespace")
	}
	if utf8.RuneCountInString(value) > maxDisplayNameRunes {
		return fmt.Errorf("the display name is longer than %d characters", maxDisplayNameRunes)
	}
	for _, r := range value {
		if r == '\n' || r == '\r' || r == '\t' {
			return fmt.Errorf("the display name must not contain line breaks or tabs")
		}
		if unicode.IsControl(r) {
			return fmt.Errorf("the display name must not contain control characters")
		}
	}
	return nil
}

// EffectiveDisplayName is what the UI shows: the label when it is set, and the
// technical id otherwise. It is never used to address a role.
func (c *Config) EffectiveDisplayName() string {
	if c == nil {
		return ""
	}
	if c.DisplayName != "" {
		return c.DisplayName
	}
	return c.Name
}

// Clone returns a deep copy of the configuration. It is a manual structural
// copy on purpose: TOML/JSON round-tripping would silently drop unexported
// fields and re-normalize values, so an edit candidate could differ from the
// live configuration in ways no validator ever saw (09G-W5.5).
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	out := *c
	out.Address = slices.Clone(c.Address)
	out.Profiles = slices.Clone(c.Profiles)
	if c.AWG2 != nil {
		awg := *c.AWG2
		awg.AllowedIPs = slices.Clone(c.AWG2.AllowedIPs)
		out.AWG2 = &awg
	}
	if c.VLESS != nil {
		vless := *c.VLESS
		if c.VLESS.XHTTP != nil {
			xhttp := *c.VLESS.XHTTP
			vless.XHTTP = &xhttp
		}
		out.VLESS = &vless
	}
	if c.OpenConnect != nil {
		openconnect := *c.OpenConnect
		out.OpenConnect = &openconnect
	}
	return &out
}
