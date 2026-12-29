package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

// TunnelSpec describes a tunnel an operator wants to add. Only the fields that belong to
// the selected protocol are used; the rest stay empty.
type TunnelSpec struct {
	Name     string   `json:"name"`
	Protocol string   `json:"protocol"`
	Profile  string   `json:"profile,omitempty"`
	Endpoint string   `json:"endpoint"`
	Address  []string `json:"address,omitempty"`

	// amneziawg2
	PrivateKey    string   `json:"private_key,omitempty"`
	PeerPublicKey string   `json:"peer_public_key,omitempty"`
	PresharedKey  string   `json:"preshared_key,omitempty"`
	AllowedIPs    []string `json:"allowed_ips,omitempty"`

	// vless-reality
	UUID       string `json:"uuid,omitempty"`
	ServerName string `json:"server_name,omitempty"`
	PublicKey  string `json:"public_key,omitempty"`
	ShortID    string `json:"short_id,omitempty"`
	Flow       string `json:"flow,omitempty"`

	// openconnect
	Gateway         string `json:"gateway,omitempty"`
	Username        string `json:"username,omitempty"`
	PasswordFile    string `json:"password_file,omitempty"`
	TokenSecretFile string `json:"token_secret_file,omitempty"`
	AuthGroup       string `json:"auth_group,omitempty"`
}

// CreateTunnel writes a new toad configuration into dir and returns its path. The written
// file is loaded back through Load, so an underspecified tunnel is rejected instead of
// leaving a broken config behind.
//
// 09G-W3.1: compatibility path only. The canonical desktop import constructs
// a full Config itself (control.buildImportedConfig/buildOpenConnectConfig)
// and persists it through WriteTunnelConfig; this helper keeps the legacy
// TunnelSpec normalization alive for the old CreateTunnel API tests.
func CreateTunnel(dir string, spec TunnelSpec) (string, error) {
	cfg, err := spec.toConfig()
	if err != nil {
		return "", err
	}
	// Legacy normalization: fields the loader insists on but an operator
	// should not have to repeat. The state directory sits next to toads/.
	cfg.Address = append([]string(nil), spec.Address...)
	if len(cfg.Address) == 0 {
		// A VLESS link never carries an address for the managed interface; hand
		// out the first free 10.9.0.x/32 so two pasted links cannot collide.
		cfg.Address = []string{AssignTunnelAddress(dir)}
	}
	cfg.Interface = TunnelInterface(cfg.Name)
	cfg.MTU = 1380
	cfg.StateDir = filepath.Join(filepath.Dir(dir), "state", cfg.Name)
	// A role is its tunnel plus exactly one Leshy list, and the list is named after the role.
	cfg.LeshyZone = cfg.Name

	return WriteTunnelConfig(dir, cfg)
}

// ToLiveConfig builds the fully normalized live configuration of one spec
// without persisting it (09G-W3.8): the compatibility CreateTunnel wire
// method runs the same live add transaction as the canonical imports, so it
// converts first and lets the transaction own the publication.
func (s TunnelSpec) ToLiveConfig(dir string) (*Config, error) {
	cfg, err := s.toConfig()
	if err != nil {
		return nil, err
	}
	cfg.Address = append([]string(nil), s.Address...)
	if len(cfg.Address) == 0 {
		cfg.Address = []string{AssignTunnelAddress(dir)}
	}
	cfg.Interface = TunnelInterface(cfg.Name)
	cfg.MTU = 1380
	cfg.StateDir = filepath.Join(filepath.Dir(dir), "state", cfg.Name)
	cfg.LeshyZone = cfg.Name
	return cfg, nil
}

// WriteTunnelConfig persists a fully constructed tunnel configuration
// durably and returns its path (09G-W3.1). This is the create
// linearization point of the live role lifecycle: when it returns nil
// error, the role TOML is committed on disk and a crash before the API
// answer still loads the role as a committed, desired=false member on
// restart.
//
// Contract: cfg must be non-nil and complete — the helper validates it,
// refuses an invalid instance name, refuses to overwrite an existing
// destination, encodes the full Config, writes it atomically with 0600,
// reads it back through Load, and durably removes the file when the
// verification fails. The helper never derives StateDir or any product
// path: the caller owns exactly those values.
func WriteTunnelConfig(dir string, cfg *Config) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("tunnel configuration is nil")
	}
	if err := cfg.Validate(); err != nil {
		return "", fmt.Errorf("tunnel %q is not valid: %w", cfg.Name, err)
	}
	if !instanceNameRE.MatchString(cfg.Name) {
		return "", fmt.Errorf("invalid tunnel name %q", cfg.Name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create toads directory: %w", err)
	}
	path := filepath.Join(dir, cfg.Name+".toml")
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("tunnel %q already exists", cfg.Name)
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("inspect %s: %w", path, err)
	}

	var buffer bytes.Buffer
	if err := toml.NewEncoder(&buffer).Encode(cfg); err != nil {
		return "", fmt.Errorf("encode tunnel %q: %w", cfg.Name, err)
	}
	// PC8A §1.7: a user-facing persisted tunnel is written durably, and a
	// verification failure durably removes the unusable file.
	if err := fsutil.WriteAtomicFile(path, buffer.Bytes(), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if _, err := Load(path); err != nil {
		_ = fsutil.RemoveDurable(path)
		return "", fmt.Errorf("tunnel %q is not usable: %w", cfg.Name, err)
	}
	return path, nil
}

func (s TunnelSpec) toConfig() (*Config, error) {
	name := strings.TrimSpace(s.Name)
	if !instanceNameRE.MatchString(name) {
		return nil, fmt.Errorf("invalid tunnel name %q", name)
	}
	protocol := Protocol(strings.TrimSpace(s.Protocol))
	cfg := &Config{Name: name, Protocol: protocol}
	if profile := strings.TrimSpace(s.Profile); profile != "" {
		if !instanceNameRE.MatchString(profile) {
			return nil, fmt.Errorf("invalid profile name %q", profile)
		}
		cfg.Profiles = []string{profile}
	}

	switch protocol {
	case ProtocolAWG2:
		endpoint := strings.TrimSpace(s.Endpoint)
		if endpoint == "" {
			return nil, fmt.Errorf("amneziawg2 tunnel needs an endpoint (host:port)")
		}
		if len(s.Address) == 0 {
			return nil, fmt.Errorf("amneziawg2 tunnel needs at least one address (for example 10.8.1.3/32)")
		}
		if strings.TrimSpace(s.PrivateKey) == "" || strings.TrimSpace(s.PeerPublicKey) == "" {
			return nil, fmt.Errorf("amneziawg2 tunnel needs private_key and peer_public_key")
		}
		allowed := s.AllowedIPs
		if len(allowed) == 0 {
			allowed = []string{"0.0.0.0/0"}
		}
		cfg.AWG2 = &AWG2Config{
			PrivateKey:    strings.TrimSpace(s.PrivateKey),
			PeerPublicKey: strings.TrimSpace(s.PeerPublicKey),
			PresharedKey:  strings.TrimSpace(s.PresharedKey),
			Endpoint:      endpoint,
			AllowedIPs:    allowed,
		}
	case ProtocolVLESSReality:
		if strings.TrimSpace(s.Endpoint) == "" {
			return nil, fmt.Errorf("vless-reality tunnel needs an endpoint (host:port)")
		}
		// The address is optional here: a pasted vless:// link never carries one,
		// and CreateTunnel assigns a free address from the 10.9.0.0/24 pool.
		if strings.TrimSpace(s.UUID) == "" || strings.TrimSpace(s.PublicKey) == "" ||
			strings.TrimSpace(s.ServerName) == "" {
			return nil, fmt.Errorf("vless-reality tunnel needs uuid, server_name and public_key")
		}
		cfg.VLESS = &VLESSRealityConfig{
			Endpoint:   strings.TrimSpace(s.Endpoint),
			UUID:       strings.TrimSpace(s.UUID),
			ServerName: strings.TrimSpace(s.ServerName),
			PublicKey:  strings.TrimSpace(s.PublicKey),
			ShortID:    strings.TrimSpace(s.ShortID),
			Flow:       strings.TrimSpace(s.Flow),
		}
	case ProtocolOpenConnect:
		gateway := strings.TrimSpace(s.Gateway)
		if gateway == "" {
			gateway = strings.TrimSpace(s.Endpoint)
		}
		if gateway == "" {
			return nil, fmt.Errorf("openconnect tunnel needs a gateway")
		}
		if strings.TrimSpace(s.Username) == "" {
			return nil, fmt.Errorf("openconnect tunnel needs a username")
		}
		// Never write a tunnel that cannot authenticate: the role would start, fail the
		// data phase and sit in Recovering, which is exactly the state this guards against.
		password := strings.TrimSpace(s.PasswordFile)
		token := strings.TrimSpace(s.TokenSecretFile)
		if password == "" && token == "" {
			return nil, fmt.Errorf("openconnect tunnel needs password_file or token_secret_file")
		}
		cfg.OpenConnect = &OpenConnectConfig{
			Gateway:         gateway,
			Username:        strings.TrimSpace(s.Username),
			PasswordFile:    password,
			TokenSecretFile: token,
			AuthGroup:       strings.TrimSpace(s.AuthGroup),
		}
	default:
		return nil, fmt.Errorf("unsupported protocol %q", s.Protocol)
	}
	return cfg, nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// AssignTunnelAddress hands out the first free 10.9.0.n/32 for a tunnel the
// operator pasted without an explicit address (exported 09G-W3.1: the
// canonical import path in the control package uses it instead of a copy).
// Existing configurations own their addresses; a name that does not load is
// skipped, because a broken file must not make the new tunnel uncreatable.
func AssignTunnelAddress(dir string) string {
	taken := make(map[string]bool)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".toml") {
				continue
			}
			loaded, err := Load(filepath.Join(dir, entry.Name()))
			if err != nil {
				continue
			}
			for _, addr := range loaded.Address {
				if prefix, err := netip.ParsePrefix(addr); err == nil {
					taken[prefix.Addr().String()] = true
				}
			}
		}
	}
	for n := 2; n < 255; n++ {
		candidate := fmt.Sprintf("10.9.0.%d/32", n)
		if !taken[strings.TrimSuffix(candidate, "/32")] {
			return candidate
		}
	}
	return "10.9.0.2/32"
}

// ValidateInstanceName reports whether name is a valid tunnel/role/profile
// instance name (exported 09G-W3.4: the control package builds canonical
// configs and must share the one naming rule, not copy the regex).
func ValidateInstanceName(name string) bool {
	return instanceNameRE.MatchString(name)
}

// maxTunnelInterfaceLen is the Linux IFNAMSIZ-1 limit: an interface name is
// at most 15 bytes. The name is derived in the core on every platform, so the
// same limit is applied everywhere to keep role configuration portable.
const maxTunnelInterfaceLen = 15

// TunnelInterface derives an interface name from the tunnel name: the loader accepts
// [A-Za-z0-9_.-]{1,63} only, so everything else becomes a dash. The result must
// also fit the Linux interface-name limit (15 bytes). Short names keep the
// readable kk-<name> form; longer names keep a truncated role prefix plus a
// short hash of the full name so distinct roles do not collide.
func TunnelInterface(name string) string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			return r
		default:
			return '-'
		}
	}, name)
	if slug == "" {
		slug = "tun"
	}
	const prefix = "kk-"
	if len(prefix)+len(slug) <= maxTunnelInterfaceLen {
		return prefix + slug
	}
	sum := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(sum[:])[:4]
	// prefix (3) + role prefix (7) + "-" (1) + hash (4) = 15.
	rolePrefix := slug[:maxTunnelInterfaceLen-len(prefix)-1-len(suffix)]
	rolePrefix = strings.TrimRight(rolePrefix, "-._")
	if rolePrefix == "" {
		rolePrefix = "tun"
	}
	return prefix + rolePrefix + "-" + suffix
}
