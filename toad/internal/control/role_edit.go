package control

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W5.4/W5.5: the explicit role patch. Protocol is immutable for a role, so
// exactly one protocol patch may be non-nil and it must match the role's current
// protocol. A nil pointer means "leave unchanged"; a non-nil credential pointer
// replaces the credential. Nothing here can change Name, Interface, StateDir,
// LeshyZone, EndpointPolicy or Profiles — those are the technical identity.

// AWGRolePatch is the editable subset of an AmneziaWG role.
type AWGRolePatch struct {
	Endpoint            *string   `json:"endpoint,omitempty"`
	PeerPublicKey       *string   `json:"peer_public_key,omitempty"`
	PrivateKey          *string   `json:"private_key,omitempty"`
	PresharedKey        *string   `json:"preshared_key,omitempty"`
	ClearPresharedKey   *bool     `json:"clear_preshared_key,omitempty"`
	AllowedIPs          *[]string `json:"allowed_ips,omitempty"`
	PersistentKeepalive *int      `json:"persistent_keepalive,omitempty"`
	JC                  *int      `json:"jc,omitempty"`
	JMin                *int      `json:"jmin,omitempty"`
	JMax                *int      `json:"jmax,omitempty"`
	S1                  *int      `json:"s1,omitempty"`
	S2                  *int      `json:"s2,omitempty"`
	S3                  *int      `json:"s3,omitempty"`
	S4                  *int      `json:"s4,omitempty"`
	H1                  *string   `json:"h1,omitempty"`
	H2                  *string   `json:"h2,omitempty"`
	H3                  *string   `json:"h3,omitempty"`
	H4                  *string   `json:"h4,omitempty"`
	I1                  *string   `json:"i1,omitempty"`
	I2                  *string   `json:"i2,omitempty"`
	I3                  *string   `json:"i3,omitempty"`
	I4                  *string   `json:"i4,omitempty"`
	I5                  *string   `json:"i5,omitempty"`
}

// VLESSRolePatch is the editable subset of a VLESS role.
type VLESSRolePatch struct {
	Endpoint    *string `json:"endpoint,omitempty"`
	UUID        *string `json:"uuid,omitempty"`
	ServerName  *string `json:"server_name,omitempty"`
	PublicKey   *string `json:"public_key,omitempty"`
	ShortID     *string `json:"short_id,omitempty"`
	Flow        *string `json:"flow,omitempty"`
	Fingerprint *string `json:"fingerprint,omitempty"`
	Transport   *string `json:"transport,omitempty"`
	SpiderX     *string `json:"spider_x,omitempty"`
}

// OpenConnectRolePatch is the editable subset of an OpenConnect role. Secret is
// never persisted in the TOML: it replaces the core-owned secret file.
type OpenConnectRolePatch struct {
	Gateway          *string `json:"gateway,omitempty"`
	Username         *string `json:"username,omitempty"`
	AuthGroup        *string `json:"auth_group,omitempty"`
	AuthMethod       *string `json:"auth_method,omitempty"`
	Secret           *string `json:"secret,omitempty"`
	VPNProtocol      *string `json:"vpn_protocol,omitempty"`
	UserAgent        *string `json:"user_agent,omitempty"`
	ServerCert       *string `json:"server_cert,omitempty"`
	DisableUDP       *bool   `json:"disable_udp,omitempty"`
	DisableIPv6      *bool   `json:"disable_ipv6,omitempty"`
	HttpAuth         *string `json:"http_auth,omitempty"`
	ReconnectTimeout *int    `json:"reconnect_timeout,omitempty"`
}

// RolePatch is one role edit request.
type RolePatch struct {
	Role        string                `json:"role"`
	DisplayName *string               `json:"display_name,omitempty"`
	Address     *[]string             `json:"address,omitempty"`
	MTU         *int                  `json:"mtu,omitempty"`
	AWG         *AWGRolePatch         `json:"awg,omitempty"`
	VLESS       *VLESSRolePatch       `json:"vless,omitempty"`
	OpenConnect *OpenConnectRolePatch `json:"openconnect,omitempty"`
}

// rolePatchFieldError is one validation failure tied to a stable field key.
// The keys are the same ones the desktop form addresses.
type rolePatchFieldError struct {
	Field   string
	Message string
}

// applyRolePatch builds the candidate configuration for one patch. It NEVER
// mutates the live configuration: validation runs entirely on a deep copy, so a
// rejected edit changes nothing. OpenConnect secret replacement is staged by the
// caller (UpdateRole) and never written by this pure function.
func applyRolePatch(old *config.Config, patch RolePatch) (*config.Config, []rolePatchFieldError, error) {
	if old == nil {
		return nil, nil, errors.New("there is no configuration to patch")
	}
	if strings.TrimSpace(patch.Role) != old.Name {
		return nil, nil, fmt.Errorf("the patch names role %q but the configuration is %q", patch.Role, old.Name)
	}
	protocolPatches := 0
	if patch.AWG != nil {
		protocolPatches++
	}
	if patch.VLESS != nil {
		protocolPatches++
	}
	if patch.OpenConnect != nil {
		protocolPatches++
	}
	if protocolPatches > 1 {
		return nil, nil, errors.New("a role patch may carry at most one protocol section")
	}
	candidate := old.Clone()

	var fieldErrors []rolePatchFieldError
	addError := func(field, message string) {
		fieldErrors = append(fieldErrors, rolePatchFieldError{Field: field, Message: message})
	}

	if patch.DisplayName != nil {
		// The RAW value is validated: trimming it first would silently accept
		// " label" and the operator would never learn the input was rejected.
		if err := config.ValidateDisplayName(*patch.DisplayName); err != nil {
			addError("display_name", err.Error())
		} else {
			candidate.DisplayName = *patch.DisplayName
		}
	}
	if patch.Address != nil {
		if len(*patch.Address) == 0 {
			addError("address", "a role needs at least one address")
		} else {
			candidate.Address = slices.Clone(*patch.Address)
		}
	}
	if patch.MTU != nil {
		if *patch.MTU < 576 || *patch.MTU > 9000 {
			addError("mtu", fmt.Sprintf("mtu must be in range 576..9000, got %d", *patch.MTU))
		} else {
			candidate.MTU = *patch.MTU
		}
	}

	switch {
	case patch.AWG != nil:
		if candidate.AWG2 == nil {
			return nil, nil, fmt.Errorf("role %q is not an AmneziaWG role", old.Name)
		}
		applyAWGPatch(candidate.AWG2, patch.AWG, addError)
	case patch.VLESS != nil:
		if candidate.VLESS == nil {
			return nil, nil, fmt.Errorf("role %q is not a VLESS role", old.Name)
		}
		applyVLESSPatch(candidate.VLESS, patch.VLESS)
	case patch.OpenConnect != nil:
		if candidate.OpenConnect == nil {
			return nil, nil, fmt.Errorf("role %q is not an OpenConnect role", old.Name)
		}
		applyOpenConnectPatch(candidate.OpenConnect, patch.OpenConnect, addError)
	}

	// Immutable technical identity: whatever the patch carried, these must be
	// byte-for-value equal to the live configuration.
	candidate.Name = old.Name
	candidate.Interface = old.Interface
	candidate.StateDir = old.StateDir
	candidate.LeshyZone = old.LeshyZone
	candidate.EndpointPolicy = old.EndpointPolicy
	candidate.Profiles = slices.Clone(old.Profiles)

	if len(fieldErrors) > 0 {
		return nil, fieldErrors, fmt.Errorf("role %q: %d field(s) are invalid", old.Name, len(fieldErrors))
	}
	if err := candidate.Validate(); err != nil {
		return nil, []rolePatchFieldError{{Field: "config", Message: err.Error()}}, err
	}
	return candidate, nil, nil
}

// applyAWGPatch applies the non-secret and credential fields of an AWG patch.
func applyAWGPatch(awg *config.AWG2Config, patch *AWGRolePatch, addError func(string, string)) {
	if patch.Endpoint != nil {
		awg.Endpoint = strings.TrimSpace(*patch.Endpoint)
	}
	if patch.PeerPublicKey != nil {
		awg.PeerPublicKey = strings.TrimSpace(*patch.PeerPublicKey)
	}
	if patch.PrivateKey != nil && *patch.PrivateKey != "" {
		awg.PrivateKey = *patch.PrivateKey
	}
	if patch.PresharedKey != nil && *patch.PresharedKey != "" {
		awg.PresharedKey = *patch.PresharedKey
	}
	// Clearing a preshared key is an explicit operator action, never a side
	// effect of an empty field.
	if patch.ClearPresharedKey != nil && *patch.ClearPresharedKey {
		awg.PresharedKey = ""
	}
	if patch.AllowedIPs != nil {
		if len(*patch.AllowedIPs) == 0 {
			addError("awg.allowed_ips", "allowed_ips must not be empty")
		} else {
			awg.AllowedIPs = slices.Clone(*patch.AllowedIPs)
		}
	}
	setInt := func(target *int, value *int, field string, min, max int) {
		if value == nil {
			return
		}
		if *value < min || *value > max {
			addError(field, fmt.Sprintf("%s must be in range %d..%d, got %d", field, min, max, *value))
			return
		}
		*target = *value
	}
	setInt(&awg.PersistentKeepalive, patch.PersistentKeepalive, "awg.persistent_keepalive", 0, 65535)
	setInt(&awg.JC, patch.JC, "awg.jc", 0, 128)
	setInt(&awg.JMin, patch.JMin, "awg.jmin", 0, 1280)
	setInt(&awg.JMax, patch.JMax, "awg.jmax", 0, 1280)
	setInt(&awg.S1, patch.S1, "awg.s1", 0, 1280)
	setInt(&awg.S2, patch.S2, "awg.s2", 0, 1280)
	setInt(&awg.S3, patch.S3, "awg.s3", 0, 1280)
	setInt(&awg.S4, patch.S4, "awg.s4", 0, 1280)
	setString := func(target *string, value *string, field string) {
		if value == nil {
			return
		}
		trimmed := strings.TrimSpace(*value)
		if trimmed == "" {
			addError(field, field+" must not be empty")
			return
		}
		*target = trimmed
	}
	setString(&awg.H1, patch.H1, "awg.h1")
	setString(&awg.H2, patch.H2, "awg.h2")
	setString(&awg.H3, patch.H3, "awg.h3")
	setString(&awg.H4, patch.H4, "awg.h4")
	setString(&awg.I1, patch.I1, "awg.i1")
	setString(&awg.I2, patch.I2, "awg.i2")
	setString(&awg.I3, patch.I3, "awg.i3")
	setString(&awg.I4, patch.I4, "awg.i4")
	setString(&awg.I5, patch.I5, "awg.i5")
}

// applyVLESSPatch applies a VLESS patch. The UUID is a credential: an empty
// value keeps the existing one.
func applyVLESSPatch(vless *config.VLESSRealityConfig, patch *VLESSRolePatch) {
	if patch.Endpoint != nil {
		vless.Endpoint = strings.TrimSpace(*patch.Endpoint)
	}
	if patch.UUID != nil && *patch.UUID != "" {
		vless.UUID = strings.TrimSpace(*patch.UUID)
	}
	if patch.ServerName != nil {
		vless.ServerName = strings.TrimSpace(*patch.ServerName)
	}
	if patch.PublicKey != nil {
		vless.PublicKey = strings.TrimSpace(*patch.PublicKey)
	}
	if patch.ShortID != nil {
		vless.ShortID = strings.TrimSpace(*patch.ShortID)
	}
	if patch.Flow != nil {
		vless.Flow = strings.TrimSpace(*patch.Flow)
	}
	if patch.Fingerprint != nil {
		vless.Fingerprint = strings.TrimSpace(*patch.Fingerprint)
	}
	if patch.Transport != nil {
		vless.Transport = strings.TrimSpace(*patch.Transport)
	}
	if patch.SpiderX != nil {
		vless.SpiderX = strings.TrimSpace(*patch.SpiderX)
	}
}

// applyOpenConnectPatch applies an OpenConnect patch. The secret is deliberately
// NOT handled here: it belongs to the core-owned secret file, which UpdateRole
// stages and replaces transactionally.
func applyOpenConnectPatch(oc *config.OpenConnectConfig, patch *OpenConnectRolePatch, addError func(string, string)) {
	if patch.Gateway != nil {
		oc.Gateway = strings.TrimSpace(*patch.Gateway)
	}
	if patch.Username != nil {
		oc.Username = strings.TrimSpace(*patch.Username)
	}
	if patch.AuthGroup != nil {
		oc.AuthGroup = strings.TrimSpace(*patch.AuthGroup)
	}
	if patch.AuthMethod != nil {
		// token_mode is a closed vocabulary: "none" means the password file is
		// used, "totp" means a token secret. The wire value stays the
		// operator-facing name, and a token requirement is validated below by
		// Config.Validate together with the secret file it depends on.
		switch strings.TrimSpace(*patch.AuthMethod) {
		case "", "password", "none":
			oc.TokenMode = "none"
		case "token", "totp":
			oc.TokenMode = "totp"
		default:
			addError("openconnect.auth_method", fmt.Sprintf(
				"unknown auth method %q", strings.TrimSpace(*patch.AuthMethod)))
		}
	}
	if patch.VPNProtocol != nil {
		oc.VPNProtocol = strings.TrimSpace(*patch.VPNProtocol)
	}
	if patch.UserAgent != nil {
		oc.UserAgent = strings.TrimSpace(*patch.UserAgent)
	}
	if patch.ServerCert != nil {
		oc.ServerCert = strings.TrimSpace(*patch.ServerCert)
	}
	if patch.DisableUDP != nil {
		oc.DisableUDP = *patch.DisableUDP
	}
	if patch.DisableIPv6 != nil {
		oc.DisableIPv6 = *patch.DisableIPv6
	}
	if patch.HttpAuth != nil {
		oc.HttpAuth = strings.TrimSpace(*patch.HttpAuth)
	}
	if patch.ReconnectTimeout != nil {
		if *patch.ReconnectTimeout < 0 {
			addError("openconnect.reconnect_timeout", "reconnect_timeout must not be negative")
		} else {
			oc.ReconnectTimeout = *patch.ReconnectTimeout
		}
	}
}
