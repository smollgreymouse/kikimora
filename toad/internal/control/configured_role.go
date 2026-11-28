package control

import (
	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W5.2: the non-secret projection of a role's CONFIGURED state. Runtime
// truth (endpoint/session/interface/validation) stays in its own snapshot
// fields; this is what the operator can edit, and it never carries a credential
// value — only whether the credential is configured.

// ConfiguredAWGSnapshot is the non-secret AmneziaWG configuration view.
type ConfiguredAWGSnapshot struct {
	Endpoint            string   `json:"endpoint"`
	PeerPublicKey       string   `json:"peer_public_key"`
	PresharedKeySet     bool     `json:"preshared_key_set"`
	PrivateKeySet       bool     `json:"private_key_set"`
	AllowedIPs          []string `json:"allowed_ips"`
	PersistentKeepalive int      `json:"persistent_keepalive"`
	JC                  int      `json:"jc"`
	JMin                int      `json:"jmin"`
	JMax                int      `json:"jmax"`
	S1                  int      `json:"s1"`
	S2                  int      `json:"s2"`
	S3                  int      `json:"s3"`
	S4                  int      `json:"s4"`
	H1                  string   `json:"h1"`
	H2                  string   `json:"h2"`
	H3                  string   `json:"h3"`
	H4                  string   `json:"h4"`
	I1                  string   `json:"i1"`
	I2                  string   `json:"i2"`
	I3                  string   `json:"i3"`
	I4                  string   `json:"i4"`
	I5                  string   `json:"i5"`
}

// ConfiguredVLESSSnapshot is the non-secret VLESS configuration view. UUID is a
// credential and is reported only as a flag.
type ConfiguredVLESSSnapshot struct {
	Endpoint    string `json:"endpoint"`
	UUIDSet     bool   `json:"uuid_set"`
	ServerName  string `json:"server_name"`
	PublicKey   string `json:"public_key"`
	ShortID     string `json:"short_id"`
	Flow        string `json:"flow"`
	Fingerprint string `json:"fingerprint"`
	Transport   string `json:"transport"`
	SpiderX     string `json:"spider_x"`
}

// ConfiguredOpenConnectSnapshot is the non-secret OpenConnect configuration
// view. Secret contents never appear; only the configured flag.
type ConfiguredOpenConnectSnapshot struct {
	Gateway          string `json:"gateway"`
	Username         string `json:"username"`
	AuthGroup        string `json:"auth_group"`
	AuthMethod       string `json:"auth_method"`
	SecretConfigured bool   `json:"secret_configured"`
	VPNProtocol      string `json:"vpn_protocol"`
	UserAgent        string `json:"user_agent"`
	ServerCert       string `json:"server_cert"`
	DisableUDP       bool   `json:"disable_udp"`
	DisableIPv6      bool   `json:"disable_ipv6"`
	HttpAuth         string `json:"http_auth"`
	ReconnectTimeout int    `json:"reconnect_timeout"`
}

// ConfiguredRoleSnapshot is the complete editable configuration of one role.
// Immutable technical identity (id, interface, state dir, zone, endpoint policy,
// profiles) is intentionally absent: it is not editable and the ordinary role
// snapshot already carries it.
type ConfiguredRoleSnapshot struct {
	DisplayName string                         `json:"display_name"`
	Address     []string                       `json:"address"`
	MTU         int                            `json:"mtu"`
	AWG         *ConfiguredAWGSnapshot         `json:"awg,omitempty"`
	VLESS       *ConfiguredVLESSSnapshot       `json:"vless,omitempty"`
	OpenConnect *ConfiguredOpenConnectSnapshot `json:"openconnect,omitempty"`
}

// configuredRoleSnapshot renders the projection from one live configuration. It
// must never copy a credential value into the snapshot.
func configuredRoleSnapshot(cfg *config.Config) ConfiguredRoleSnapshot {
	if cfg == nil {
		return ConfiguredRoleSnapshot{}
	}
	out := ConfiguredRoleSnapshot{
		DisplayName: cfg.EffectiveDisplayName(),
		Address:     append([]string(nil), cfg.Address...),
		MTU:         cfg.MTU,
	}
	if awg := cfg.AWG2; awg != nil {
		out.AWG = &ConfiguredAWGSnapshot{
			Endpoint:            awg.Endpoint,
			PeerPublicKey:       awg.PeerPublicKey,
			PresharedKeySet:     awg.PresharedKey != "",
			PrivateKeySet:       awg.PrivateKey != "",
			AllowedIPs:          append([]string(nil), awg.AllowedIPs...),
			PersistentKeepalive: awg.PersistentKeepalive,
			JC:                  awg.JC,
			JMin:                awg.JMin,
			JMax:                awg.JMax,
			S1:                  awg.S1,
			S2:                  awg.S2,
			S3:                  awg.S3,
			S4:                  awg.S4,
			H1:                  awg.H1,
			H2:                  awg.H2,
			H3:                  awg.H3,
			H4:                  awg.H4,
			I1:                  awg.I1,
			I2:                  awg.I2,
			I3:                  awg.I3,
			I4:                  awg.I4,
			I5:                  awg.I5,
		}
	}
	if vless := cfg.VLESS; vless != nil {
		out.VLESS = &ConfiguredVLESSSnapshot{
			Endpoint:    vless.Endpoint,
			UUIDSet:     vless.UUID != "",
			ServerName:  vless.ServerName,
			PublicKey:   vless.PublicKey,
			ShortID:     vless.ShortID,
			Flow:        vless.Flow,
			Fingerprint: vless.Fingerprint,
			Transport:   vless.Transport,
			SpiderX:     vless.SpiderX,
		}
	}
	if oc := cfg.OpenConnect; oc != nil {
		out.OpenConnect = &ConfiguredOpenConnectSnapshot{
			Gateway:          oc.Gateway,
			Username:         oc.Username,
			AuthGroup:        oc.AuthGroup,
			AuthMethod:       oc.TokenMode,
			SecretConfigured: oc.PasswordFile != "" || oc.TokenSecretFile != "",
			VPNProtocol:      oc.VPNProtocol,
			UserAgent:        oc.UserAgent,
			ServerCert:       oc.ServerCert,
			DisableUDP:       oc.DisableUDP,
			DisableIPv6:      oc.DisableIPv6,
			HttpAuth:         oc.HttpAuth,
			ReconnectTimeout: oc.ReconnectTimeout,
		}
	}
	return out
}

// roleConfiguredSnapshot is the role-locked variant used by snapshotRoleLocked.
func (m *Manager) roleConfiguredSnapshot(r *role) ConfiguredRoleSnapshot {
	if r == nil || r.cfg == nil {
		return ConfiguredRoleSnapshot{}
	}
	return configuredRoleSnapshot(r.cfg)
}
