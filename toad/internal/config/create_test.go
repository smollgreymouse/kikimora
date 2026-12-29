package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateTunnelWritesLoadableConfig(t *testing.T) {
	dir := t.TempDir()
	path, err := CreateTunnel(dir, TunnelSpec{
		Name:          "lab-awg",
		Protocol:      "amneziawg2",
		Profile:       "lab",
		Endpoint:      "198.51.100.10:51820",
		Address:       []string{"10.8.1.3/32"},
		PrivateKey:    "private-material",
		PeerPublicKey: "peer-material",
	})
	if err != nil {
		t.Fatalf("CreateTunnel: %v", err)
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("tunnel written to %s, want inside %s", path, dir)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("written config does not load: %v", err)
	}
	if cfg.Name != "lab-awg" {
		t.Fatalf("name = %q", cfg.Name)
	}
	if cfg.Protocol != ProtocolAWG2 {
		t.Fatalf("protocol = %q", cfg.Protocol)
	}
	if len(cfg.Profiles) != 1 || cfg.Profiles[0] != "lab" {
		t.Fatalf("profiles = %v", cfg.Profiles)
	}
	if cfg.AWG2 == nil || cfg.AWG2.Endpoint != "198.51.100.10:51820" {
		t.Fatalf("awg2 section = %#v", cfg.AWG2)
	}
}

func TestCreateTunnelValidatesTheSpec(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		spec TunnelSpec
	}{
		{"unsupported protocol", TunnelSpec{Name: "x", Protocol: "wireguard"}},
		{"bad name", TunnelSpec{Name: "bad name", Protocol: "openconnect",
			PasswordFile: filepath.Join(dir, "oc.password"), Gateway: "https://vpn", Username: "lab"}},
		{"awg without keys", TunnelSpec{Name: "x", Protocol: "amneziawg2", Endpoint: "h:1", Address: []string{"10.8.1.9/32"}}},
		{"vless without uuid", TunnelSpec{Name: "x", Protocol: "vless-reality", Endpoint: "h:1", Address: []string{"10.9.0.2/32"}}},
		{"openconnect without gateway", TunnelSpec{Name: "x", Protocol: "openconnect"}},
	}
	for _, testCase := range cases {
		if _, err := CreateTunnel(dir, testCase.spec); err == nil {
			t.Fatalf("%s: accepted", testCase.name)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Fatalf("rejected specs left %d files behind", len(entries))
	}
}

func TestCreateTunnelRefusesDuplicates(t *testing.T) {
	dir := t.TempDir()
	spec := TunnelSpec{Name: "dup", Protocol: "openconnect",
		PasswordFile: filepath.Join(dir, "oc.password"), Gateway: "https://vpn.example", Username: "lab"}
	if _, err := CreateTunnel(dir, spec); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, err := CreateTunnel(dir, spec); err == nil {
		t.Fatal("second create accepted a duplicate")
	}
}

func TestDeclaredProfileRegistry(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"one", "two"} {
		if _, err := CreateTunnel(dir, TunnelSpec{
			Name:         name,
			Protocol:     "openconnect",
			PasswordFile: filepath.Join(dir, "oc.password"),
			Gateway:      "https://vpn.example",
			Username:     "lab",
			Profile:      "default",
		}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}

	added, err := AddDeclaredProfile(dir, "second")
	if err != nil {
		t.Fatalf("AddDeclaredProfile: %v", err)
	}
	if !added {
		t.Fatal("new profile was not reported as new")
	}
	names, err := ReadDeclaredProfiles(dir)
	if err != nil {
		t.Fatalf("ReadDeclaredProfiles: %v", err)
	}
	if len(names) != 1 || names[0] != "second" {
		t.Fatalf("registry = %v, want [second]", names)
	}

	// Registering a profile must not clone it into the role configurations: a profile is
	// an explicit set of roles and starts empty.
	for _, name := range []string{"one", "two"} {
		cfg, err := Load(filepath.Join(dir, name+".toml"))
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Profiles) != 1 || cfg.Profiles[0] != "default" {
			t.Fatalf("%s profiles = %v, want [default]", name, cfg.Profiles)
		}
	}

	again, err := AddDeclaredProfile(dir, "second")
	if err != nil {
		t.Fatalf("second AddDeclaredProfile: %v", err)
	}
	if again {
		t.Fatal("duplicate registration reported as new")
	}

	if _, err := AddDeclaredProfile(dir, "bad name"); err == nil {
		t.Fatal("invalid profile name accepted")
	}
}

func TestCreateTunnelRejectsOpenConnectWithoutCredentials(t *testing.T) {
	dir := t.TempDir()
	if _, err := CreateTunnel(dir, TunnelSpec{
		Name: "oc", Protocol: "openconnect",
		Gateway: "https://vpn.example", Username: "lab",
	}); err == nil {
		t.Fatal("openconnect tunnel without a secret source was created")
	}
	if _, err := CreateTunnel(dir, TunnelSpec{
		Name: "oc", Protocol: "openconnect", Gateway: "https://vpn.example", Username: "lab",
		PasswordFile: filepath.Join(dir, "oc.password"),
	}); err != nil {
		t.Fatalf("complete spec rejected: %v", err)
	}
}

// TestCreateTunnelAssignsFreeVlessAddress pins the pasted-vless-link path
// (independent audit): the link never carries a managed-interface address,
// the core hands out the first free 10.9.0.x/32, and two links must not
// collide.
func TestTunnelInterfaceFitsLinuxLimitAndKeepsRolePrefix(t *testing.T) {
	// Short names keep the historical readable form byte-for-byte.
	for name, want := range map[string]string{
		"role-a":       "kk-role-a",
		"frankfurt":    "kk-frankfurt",
		"abcdefghijkl": "kk-abcdefghijkl",
	} {
		if got := TunnelInterface(name); got != want {
			t.Fatalf("TunnelInterface(%q) = %q, want %q", name, got, want)
		}
	}

	long := "frankfurt-timeweb"
	got := TunnelInterface(long)
	if len(got) > maxTunnelInterfaceLen {
		t.Fatalf("TunnelInterface(%q) = %q, length %d exceeds %d", long, got, len(got), maxTunnelInterfaceLen)
	}
	if !strings.HasPrefix(got, "kk-frankfu-") {
		t.Fatalf("TunnelInterface(%q) = %q, want the role prefix preserved", long, got)
	}
	if !interfaceNameRE.MatchString(got) {
		t.Fatalf("TunnelInterface(%q) = %q does not match the interface name grammar", long, got)
	}
	if again := TunnelInterface(long); again != got {
		t.Fatalf("TunnelInterface is not deterministic: %q vs %q", got, again)
	}

	// Names that share the truncated prefix must still get distinct interfaces.
	other := TunnelInterface("frankfurt-timeweb-2")
	if other == got {
		t.Fatalf("distinct long roles collided on %q", got)
	}
	if len(other) > maxTunnelInterfaceLen {
		t.Fatalf("TunnelInterface(long-2) = %q, length %d exceeds %d", other, len(other), maxTunnelInterfaceLen)
	}

	// Very long and non-instance characters stay valid and bounded.
	for _, name := range []string{
		strings.Repeat("a", 200),
		"role with spaces and ünïcode",
		strings.Repeat("-", 40),
	} {
		iface := TunnelInterface(name)
		if len(iface) > maxTunnelInterfaceLen {
			t.Fatalf("TunnelInterface(%q) = %q, length %d exceeds %d", name, iface, len(iface), maxTunnelInterfaceLen)
		}
		if !interfaceNameRE.MatchString(iface) {
			t.Fatalf("TunnelInterface(%q) = %q does not match the interface name grammar", name, iface)
		}
	}
}

func TestCreateTunnelAssignsFreeVlessAddress(t *testing.T) {
	dir := t.TempDir()
	first, err := CreateTunnel(dir, TunnelSpec{
		Name: "vless-a", Protocol: "vless-reality", Endpoint: "example.com:443",
		Address: []string{"10.9.0.2/32"},
		UUID:    "11111111-1111-1111-1111-111111111111", ServerName: "example.com",
		PublicKey: "pub",
	})
	if err != nil {
		t.Fatalf("first tunnel: %v", err)
	}
	second, err := CreateTunnel(dir, TunnelSpec{
		Name: "vless-b", Protocol: "vless-reality", Endpoint: "other.example:443",
		UUID: "22222222-2222-2222-2222-222222222222", ServerName: "other.example",
		PublicKey: "pub2",
	})
	if err != nil {
		t.Fatalf("second tunnel without an address: %v", err)
	}
	a, err := Load(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(second)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Address) != 1 || b.Address[0] != "10.9.0.3/32" {
		t.Fatalf("assigned address = %v, want [10.9.0.3/32]", b.Address)
	}
	if a.Address[0] == b.Address[0] {
		t.Fatal("address collision between two tunnels")
	}
}
