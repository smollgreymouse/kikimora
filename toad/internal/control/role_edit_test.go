package control

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// 09G-W5.4/W5.5 gates: the wire format is the contract. Qt sends these exact
// snake_case keys, so the decode test below pins every multiword key before any
// client serializer exists.

const rolePatchWireFixture = `{
  "role": "lab",
  "display_name": "Дом · лаборатория",
  "address": ["10.10.0.2/32", "fd00::2/128"],
  "mtu": 1420,
  "awg": {
    "endpoint": "vpn.example.com:51820",
    "peer_public_key": "peer-key",
    "private_key": "private-key",
    "preshared_key": "",
    "clear_preshared_key": true,
    "allowed_ips": ["0.0.0.0/0", "::/0"],
    "persistent_keepalive": 25,
    "jc": 4,
    "jmin": 40,
    "jmax": 70,
    "s1": 12,
    "s2": 34,
    "s3": 0,
    "s4": 0,
    "h1": "111",
    "h2": "222",
    "h3": "333",
    "h4": "444",
    "i1": "aaaa",
    "i2": "bbbb",
    "i3": "cccc",
    "i4": "dddd",
    "i5": "eeee"
  }
}`

// TestRolePatchWireKeysDecode pins the exact snake_case wire keys.
func TestRolePatchWireKeysDecode(t *testing.T) {
	var patch RolePatch
	if err := json.Unmarshal([]byte(rolePatchWireFixture), &patch); err != nil {
		t.Fatalf("decode the role patch: %v", err)
	}
	if patch.Role != "lab" {
		t.Fatalf("role = %q", patch.Role)
	}
	if patch.DisplayName == nil || *patch.DisplayName != "Дом · лаборатория" {
		t.Fatalf("display_name did not decode: %v", patch.DisplayName)
	}
	if patch.Address == nil || len(*patch.Address) != 2 {
		t.Fatalf("address did not decode: %v", patch.Address)
	}
	if patch.MTU == nil || *patch.MTU != 1420 {
		t.Fatalf("mtu did not decode: %v", patch.MTU)
	}
	awg := patch.AWG
	if awg == nil {
		t.Fatal("the awg section did not decode")
	}
	checks := map[string]struct {
		set bool
		ok  bool
	}{
		"endpoint":             {awg.Endpoint != nil, awg.Endpoint != nil && *awg.Endpoint == "vpn.example.com:51820"},
		"peer_public_key":      {awg.PeerPublicKey != nil, awg.PeerPublicKey != nil && *awg.PeerPublicKey == "peer-key"},
		"private_key":          {awg.PrivateKey != nil, awg.PrivateKey != nil && *awg.PrivateKey == "private-key"},
		"preshared_key":        {awg.PresharedKey != nil, awg.PresharedKey != nil && *awg.PresharedKey == ""},
		"clear_preshared_key":  {awg.ClearPresharedKey != nil, awg.ClearPresharedKey != nil && *awg.ClearPresharedKey},
		"allowed_ips":          {awg.AllowedIPs != nil, awg.AllowedIPs != nil && len(*awg.AllowedIPs) == 2},
		"persistent_keepalive": {awg.PersistentKeepalive != nil, awg.PersistentKeepalive != nil && *awg.PersistentKeepalive == 25},
		"jc":                   {awg.JC != nil, awg.JC != nil && *awg.JC == 4},
		"jmin":                 {awg.JMin != nil, awg.JMin != nil && *awg.JMin == 40},
		"jmax":                 {awg.JMax != nil, awg.JMax != nil && *awg.JMax == 70},
		"s1":                   {awg.S1 != nil, awg.S1 != nil && *awg.S1 == 12},
		"s2":                   {awg.S2 != nil, awg.S2 != nil && *awg.S2 == 34},
		"s3":                   {awg.S3 != nil, awg.S3 != nil && *awg.S3 == 0},
		"s4":                   {awg.S4 != nil, awg.S4 != nil && *awg.S4 == 0},
		"h1":                   {awg.H1 != nil, awg.H1 != nil && *awg.H1 == "111"},
		"h2":                   {awg.H2 != nil, awg.H2 != nil && *awg.H2 == "222"},
		"h3":                   {awg.H3 != nil, awg.H3 != nil && *awg.H3 == "333"},
		"h4":                   {awg.H4 != nil, awg.H4 != nil && *awg.H4 == "444"},
		"i1":                   {awg.I1 != nil, awg.I1 != nil && *awg.I1 == "aaaa"},
		"i2":                   {awg.I2 != nil, awg.I2 != nil && *awg.I2 == "bbbb"},
		"i3":                   {awg.I3 != nil, awg.I3 != nil && *awg.I3 == "cccc"},
		"i4":                   {awg.I4 != nil, awg.I4 != nil && *awg.I4 == "dddd"},
		"i5":                   {awg.I5 != nil, awg.I5 != nil && *awg.I5 == "eeee"},
	}
	for key, check := range checks {
		if !check.set {
			t.Fatalf("%q did not decode into its pointer field", key)
		}
		if !check.ok {
			t.Fatalf("%q decoded into the wrong value", key)
		}
	}
}

// TestRolePatchVlessAndOpenConnectWireKeys covers the other two protocols.
func TestRolePatchVlessAndOpenConnectWireKeys(t *testing.T) {
	var vless RolePatch
	if err := json.Unmarshal([]byte(`{"role":"v","vless":{
		"endpoint":"example.com:443","uuid":"u","server_name":"example.com",
		"public_key":"pk","short_id":"sid","flow":"xtls-rprx-vision",
		"fingerprint":"chrome","transport":"xhttp","spider_x":"/spider"}}`), &vless); err != nil {
		t.Fatal(err)
	}
	v := vless.VLESS
	if v == nil || v.Endpoint == nil || *v.Endpoint != "example.com:443" ||
		v.UUID == nil || *v.UUID != "u" ||
		v.ServerName == nil || *v.ServerName != "example.com" ||
		v.PublicKey == nil || *v.PublicKey != "pk" ||
		v.ShortID == nil || *v.ShortID != "sid" ||
		v.Flow == nil || *v.Flow != "xtls-rprx-vision" ||
		v.Fingerprint == nil || *v.Fingerprint != "chrome" ||
		v.Transport == nil || *v.Transport != "xhttp" ||
		v.SpiderX == nil || *v.SpiderX != "/spider" {
		t.Fatalf("the vless wire keys did not decode: %+v", v)
	}

	var oc RolePatch
	if err := json.Unmarshal([]byte(`{"role":"o","openconnect":{
		"gateway":"vpn.example.com","username":"operator","auth_group":"staff",
		"auth_method":"token","secret":"s3cret","vpn_protocol":"anyconnect",
		"user_agent":"agent","server_cert":"pin","disable_udp":true,
		"disable_ipv6":true,"http_auth":"basic","reconnect_timeout":30}}`), &oc); err != nil {
		t.Fatal(err)
	}
	o := oc.OpenConnect
	if o == nil || o.Gateway == nil || *o.Gateway != "vpn.example.com" ||
		o.Username == nil || *o.Username != "operator" ||
		o.AuthGroup == nil || *o.AuthGroup != "staff" ||
		o.AuthMethod == nil || *o.AuthMethod != "token" ||
		o.Secret == nil || *o.Secret != "s3cret" ||
		o.VPNProtocol == nil || *o.VPNProtocol != "anyconnect" ||
		o.UserAgent == nil || *o.UserAgent != "agent" ||
		o.ServerCert == nil || *o.ServerCert != "pin" ||
		o.DisableUDP == nil || !*o.DisableUDP ||
		o.DisableIPv6 == nil || !*o.DisableIPv6 ||
		o.HttpAuth == nil || *o.HttpAuth != "basic" ||
		o.ReconnectTimeout == nil || *o.ReconnectTimeout != 30 {
		t.Fatalf("the openconnect wire keys did not decode: %+v", o)
	}
}

func patchString(value string) *string { return &value }

func patchInt(value int) *int { return &value }

func patchBool(value bool) *bool { return &value }

func patchStrings(values ...string) *[]string { return &values }

// TestApplyRolePatchNeverMutatesTheLiveConfig is the fail-closed core of the
// edit path: validation runs on a copy, so a rejected patch changes nothing.
func TestApplyRolePatchNeverMutatesTheLiveConfig(t *testing.T) {
	live := secretFixtureConfig(t, "lab")
	before, err := json.Marshal(live)
	if err != nil {
		t.Fatal(err)
	}

	// A rejected patch (invalid MTU) must not touch the live configuration.
	if _, _, err := applyRolePatch(live, RolePatch{
		Role: "lab",
		MTU:  patchInt(10),
	}); err == nil {
		t.Fatal("an out-of-range MTU must be rejected")
	}
	after, err := json.Marshal(live)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("a rejected patch mutated the live configuration")
	}

	// A committed patch returns a candidate and STILL leaves the live one alone.
	candidate, _, err := applyRolePatch(live, RolePatch{
		Role:        "lab",
		DisplayName: patchString("Переименовано"),
		MTU:         patchInt(1360),
		AWG: &AWGRolePatch{
			Endpoint:   patchString("new.example.com:51820"),
			AllowedIPs: patchStrings("0.0.0.0/0"),
		},
	})
	if err != nil {
		t.Fatalf("applyRolePatch: %v", err)
	}
	if candidate == live {
		t.Fatal("the candidate must be a separate configuration")
	}
	if candidate.MTU != 1360 || candidate.DisplayName != "Переименовано" {
		t.Fatalf("the candidate did not apply the patch: %+v", candidate)
	}
	if live.MTU != 1380 || live.DisplayName != "Lab lab" || live.AWG2.Endpoint != "vpn.example.com:51820" {
		t.Fatal("the live configuration changed")
	}
	if candidate.AWG2 == live.AWG2 {
		t.Fatal("the nested AWG section was aliased into the candidate")
	}
}

// TestApplyRolePatchKeepsTechnicalIdentity: a patch may not move the fields the
// operator does not own, whatever it carries.
func TestApplyRolePatchKeepsTechnicalIdentity(t *testing.T) {
	live := secretFixtureConfig(t, "lab")
	stateDir := filepath.Join(t.TempDir(), "state", "lab")
	live.Interface = "kklab"
	live.StateDir = stateDir
	live.LeshyZone = "lab-zone"
	live.EndpointPolicy.RulePriority = 40
	live.Profiles = []string{"default", "work"}

	// The wire cannot even carry them, but the invariant is enforced in code.
	candidate, _, err := applyRolePatch(live, RolePatch{
		Role:        "lab",
		DisplayName: patchString("Label"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Name != "lab" || candidate.Interface != "kklab" ||
		candidate.StateDir != stateDir ||
		candidate.LeshyZone != "lab-zone" ||
		candidate.EndpointPolicy.RulePriority != 40 {
		t.Fatalf("the technical identity moved: %+v", candidate)
	}
	if strings.Join(candidate.Profiles, ",") != "default,work" {
		t.Fatalf("the profile membership moved: %v", candidate.Profiles)
	}
}

// TestApplyRolePatchProtocolRules: exactly one protocol section, and it must
// match the role's immutable protocol.
func TestApplyRolePatchProtocolRules(t *testing.T) {
	live := secretFixtureConfig(t, "lab")

	if _, _, err := applyRolePatch(live, RolePatch{
		Role:  "lab",
		AWG:   &AWGRolePatch{Endpoint: patchString("a:1")},
		VLESS: &VLESSRolePatch{Endpoint: patchString("b:2")},
	}); err == nil {
		t.Fatal("two protocol sections must be rejected")
	}
	if _, _, err := applyRolePatch(live, RolePatch{
		Role:  "lab",
		VLESS: &VLESSRolePatch{Endpoint: patchString("b:2")},
	}); err == nil {
		t.Fatal("a protocol patch that does not match the role must be rejected")
	}
	if _, _, err := applyRolePatch(live, RolePatch{Role: "other"}); err == nil {
		t.Fatal("a patch naming another role must be rejected")
	}
	if _, _, err := applyRolePatch(nil, RolePatch{Role: "lab"}); err == nil {
		t.Fatal("a nil configuration must be rejected")
	}
}

// TestApplyRolePatchCredentialSemantics: a blank credential keeps the existing
// one, a non-nil value replaces it, and clearing a PSK is explicit.
func TestApplyRolePatchCredentialSemantics(t *testing.T) {
	live := secretFixtureConfig(t, "lab")

	kept, _, err := applyRolePatch(live, RolePatch{
		Role: "lab",
		AWG: &AWGRolePatch{
			PrivateKey:   patchString(""),
			PresharedKey: patchString(""),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if kept.AWG2.PrivateKey != "SECRET-PRIVATE-KEY-MARKER" {
		t.Fatal("a blank private key replaced the stored credential")
	}
	if kept.AWG2.PresharedKey != "SECRET-PRESHARED-KEY-MARKER" {
		t.Fatal("a blank preshared key replaced the stored credential")
	}

	replaced, _, err := applyRolePatch(live, RolePatch{
		Role: "lab",
		AWG:  &AWGRolePatch{PrivateKey: patchString("new-private")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if replaced.AWG2.PrivateKey != "new-private" {
		t.Fatal("a non-nil credential did not replace the stored one")
	}
	if live.AWG2.PrivateKey != "SECRET-PRIVATE-KEY-MARKER" {
		t.Fatal("replacing a credential mutated the live configuration")
	}

	cleared, _, err := applyRolePatch(live, RolePatch{
		Role: "lab",
		AWG:  &AWGRolePatch{ClearPresharedKey: patchBool(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.AWG2.PresharedKey != "" {
		t.Fatal("an explicit clear did not drop the preshared key")
	}
}

// TestApplyRolePatchFieldErrorsAreStable: the desktop form addresses these exact
// keys, and no secret value may appear in a message.
func TestApplyRolePatchFieldErrorsAreStable(t *testing.T) {
	live := secretFixtureConfig(t, "lab")
	_, fieldErrors, err := applyRolePatch(live, RolePatch{
		Role:        "lab",
		DisplayName: patchString(" bad "),
		MTU:         patchInt(9001),
		Address:     patchStrings(),
	})
	if err == nil {
		t.Fatal("the patch must be rejected")
	}
	keys := map[string]bool{}
	for _, fieldError := range fieldErrors {
		keys[fieldError.Field] = true
		if strings.Contains(fieldError.Message, "SECRET") {
			t.Fatalf("a field error leaked a secret: %q", fieldError.Message)
		}
	}
	for _, want := range []string{"display_name", "mtu", "address"} {
		if !keys[want] {
			t.Fatalf("missing field error %q (got %v)", want, keys)
		}
	}
}

// TestApplyRolePatchOpenConnectSecretStaysOutOfTheToml: the pure builder never
// writes the secret anywhere.
func TestApplyRolePatchOpenConnectSecretStaysOutOfTheToml(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state", "oc")
	live := &config.Config{
		Name:      "oc",
		Protocol:  config.ProtocolOpenConnect,
		Interface: "kkoc",
		Address:   []string{"10.0.0.2/32"},
		MTU:       1380,
		StateDir:  stateDir,
		Profiles:  []string{"default"},
		OpenConnect: &config.OpenConnectConfig{
			Gateway:   "vpn.example.com",
			Username:  "operator",
			TokenMode: "none",
		},
	}
	candidate, _, err := applyRolePatch(live, RolePatch{
		Role:        "oc",
		OpenConnect: &OpenConnectRolePatch{Secret: patchString("never-in-toml")},
	})
	if err != nil {
		t.Fatalf("applyRolePatch: %v", err)
	}
	encoded, err := json.Marshal(candidate)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "never-in-toml") {
		t.Fatal("the secret reached the configuration")
	}
}
