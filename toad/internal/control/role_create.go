package control

import (
	"fmt"
	"sort"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/profileimport"
)

// 09G-W3.4: the canonical import and the structured OpenConnect create
// form. The Go core is the only protocol import authority — the desktop
// never parses share profiles — and every product-owned value (state
// directory, interface, MTU, Leshy zone, membership) is overwritten here
// from the core's own policy, never trusted from the parsed text. No
// down-conversion through TunnelSpec happens on this path.

// FieldValidationError carries per-field validation verdicts (09G-W3.8).
// The keys are restricted to: name, profile, raw, gateway, username,
// auth_method, secret. The values are human sentences that never echo the
// raw input or the secret value.
type FieldValidationError struct {
	Fields map[string]string
}

func (e *FieldValidationError) Error() string {
	keys := make([]string, 0, len(e.Fields))
	for key := range e.Fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+": "+e.Fields[key])
	}
	return strings.Join(parts, "; ")
}

// fieldError builds one FieldValidationError with the given key.
func fieldError(key, message string) error {
	return &FieldValidationError{Fields: map[string]string{key: message}}
}

// buildImportedConfig turns one canonical import request into a full,
// validated tunnel configuration. The request must carry an explicit valid
// name and a target profile that exists; membership defaults to nil for
// "default" (the always-on profile) and to exactly the named profile
// otherwise. VLESS imports that carry no address receive one from the
// core-owned allocator; native AWG/Amnezia addresses are preserved as the
// provider published them.
func (m *Manager) buildImportedConfig(req ImportTunnelRequest) (*config.Config, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || !config.ValidateInstanceName(name) {
		return nil, fieldError("name", "a valid tunnel name is required (latin letters, digits, dot, dash, underscore)")
	}
	profile := strings.TrimSpace(req.Profile)
	if profile == "" {
		return nil, fieldError("profile", "a target profile is required")
	}
	known := false
	for _, existing := range m.Profiles() {
		if existing == profile {
			known = true
			break
		}
	}
	if !known {
		return nil, fieldError("profile", fmt.Sprintf("profile %q does not exist", profile))
	}

	cfg, err := profileimport.Parse(req.Raw, profileimport.Options{
		Name:      name,
		Interface: config.TunnelInterface(name),
		MTU:       1380,
		StateDir:  m.roleStateDirectory(name),
	})
	if err != nil {
		return nil, fieldError("raw", err.Error())
	}
	// The product-owned values win over anything the share text suggested.
	cfg.Name = name
	cfg.Interface = config.TunnelInterface(name)
	cfg.MTU = 1380
	cfg.StateDir = m.roleStateDirectory(name)
	// A role is its tunnel plus exactly one Leshy list named after the role.
	cfg.LeshyZone = name
	if profile == "default" {
		cfg.Profiles = nil
	} else {
		cfg.Profiles = []string{profile}
	}
	if cfg.Protocol == config.ProtocolVLESSReality {
		// A VLESS link never carries a real managed-interface address: the
		// importer's own fallback (10.255.0.2/30) is replaced with the
		// core-owned allocator's first free 10.9.0.n/32 so two imported
		// links cannot collide.
		cfg.Address = []string{config.AssignTunnelAddress(m.configDir)}
	}
	// Native AWG/Amnezia addresses from step 5 are the importer's own
	// output and stay untouched.
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("the imported configuration is invalid: %w", err)
	}
	return cfg, nil
}

// buildOpenConnectConfig turns one structured create form into a full,
// validated tunnel configuration plus the cleanup of the core-owned secret
// file it wrote. A password populates PasswordFile only, a token populates
// TokenSecretFile only; the caller must invoke the cleanup exactly when the
// create transaction rolls back after the secret was written.
func (m *Manager) buildOpenConnectConfig(req OpenConnectTunnelRequest) (*config.Config, func() error, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || !config.ValidateInstanceName(name) {
		return nil, nil, fieldError("name", "a valid tunnel name is required (latin letters, digits, dot, dash, underscore)")
	}
	profile := strings.TrimSpace(req.Profile)
	if profile == "" {
		return nil, nil, fieldError("profile", "a target profile is required")
	}
	known := false
	for _, existing := range m.Profiles() {
		if existing == profile {
			known = true
			break
		}
	}
	if !known {
		return nil, nil, fieldError("profile", fmt.Sprintf("profile %q does not exist", profile))
	}
	gateway := strings.TrimSpace(req.Gateway)
	if gateway == "" {
		return nil, nil, fieldError("gateway", "a gateway is required")
	}
	username := strings.TrimSpace(req.Username)
	if username == "" {
		return nil, nil, fieldError("username", "a username is required")
	}
	if req.Secret == "" {
		return nil, nil, fieldError("secret", "a secret is required")
	}
	var kind config.SecretKind
	switch strings.TrimSpace(req.AuthMethod) {
	case "password":
		kind = config.SecretPassword
	case "token":
		kind = config.SecretToken
	default:
		return nil, nil, fieldError("auth_method", "auth_method must be password or token")
	}

	secretPath, cleanup, err := config.WriteRoleSecret(
		m.secretsDirectory(), name, kind, req.Secret)
	if err != nil {
		return nil, nil, err
	}
	oc := &config.OpenConnectConfig{
		Gateway:   gateway,
		Username:  username,
		AuthGroup: strings.TrimSpace(req.AuthGroup),
	}
	switch kind {
	case config.SecretPassword:
		oc.PasswordFile = secretPath
	case config.SecretToken:
		// A token secret requires the totp token mode (config.Validate).
		oc.TokenMode = "totp"
		oc.TokenSecretFile = secretPath
	}
	cfg := &config.Config{
		Name:        name,
		Protocol:    config.ProtocolOpenConnect,
		OpenConnect: oc,
		Address:     []string{config.AssignTunnelAddress(m.configDir)},
		Interface:   config.TunnelInterface(name),
		MTU:         1380,
		StateDir:    m.roleStateDirectory(name),
		LeshyZone:   name,
	}
	if profile == "default" {
		cfg.Profiles = nil
	} else {
		cfg.Profiles = []string{profile}
	}
	if err := cfg.Validate(); err != nil {
		_ = cleanup()
		return nil, nil, fmt.Errorf("the OpenConnect configuration is invalid: %w", err)
	}
	return cfg, cleanup, nil
}
