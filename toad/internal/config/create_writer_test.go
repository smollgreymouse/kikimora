package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 09G-W3.1: WriteTunnelConfig is the durable create linearization point of
// the live role lifecycle. The full AWG and VLESS field sets must survive
// the encode/Load roundtrip, the file must be 0600, an existing destination
// must be refused, and no create helper may derive the Unix /etc/kikimora
// state layout — the caller owns the exact paths.
func TestWriteTunnelConfigRoundTripsFullProtocolFields(t *testing.T) {
	dir := t.TempDir()

	awg := &Config{
		Name:     "awg-full",
		Protocol: ProtocolAWG2,
		AWG2: &AWG2Config{
			PrivateKey:    "private-key-value",
			PeerPublicKey: "peer-key-value",
			PresharedKey:  "preshared-value",
			Endpoint:      "vpn.example:51820",
			AllowedIPs:    []string{"10.8.0.0/24", "10.9.0.0/24"},
		},
		Address:   []string{"10.9.0.7/32"},
		Interface: TunnelInterface("awg-full"),
		MTU:       1380,
		StateDir:  filepath.Join(dir, "state", "awg-full"),
		LeshyZone: "awg-full",
		Profiles:  []string{"work"},
	}
	path, err := WriteTunnelConfig(dir, awg)
	if err != nil {
		t.Fatalf("WriteTunnelConfig(awg): %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("written config mode = %o, want 600", perm)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.AWG2 == nil {
		t.Fatal("AWG2 section lost in roundtrip")
	}
	if loaded.AWG2.PrivateKey != "private-key-value" ||
		loaded.AWG2.PeerPublicKey != "peer-key-value" ||
		loaded.AWG2.PresharedKey != "preshared-value" ||
		loaded.AWG2.Endpoint != "vpn.example:51820" ||
		len(loaded.AWG2.AllowedIPs) != 2 ||
		loaded.AWG2.AllowedIPs[0] != "10.8.0.0/24" {
		t.Fatalf("AWG2 fields did not survive the roundtrip: %+v", loaded.AWG2)
	}
	if len(loaded.Address) != 1 || loaded.Address[0] != "10.9.0.7/32" ||
		loaded.Interface != TunnelInterface("awg-full") || loaded.MTU != 1380 ||
		loaded.LeshyZone != "awg-full" ||
		len(loaded.Profiles) != 1 || loaded.Profiles[0] != "work" {
		t.Fatalf("top-level fields did not survive the roundtrip: %+v", loaded)
	}

	vless := &Config{
		Name:     "vless-full",
		Protocol: ProtocolVLESSReality,
		VLESS: &VLESSRealityConfig{
			Endpoint:   "vless.example:443",
			UUID:       "uuid-value",
			ServerName: "sni.example",
			PublicKey:  "public-key-value",
			ShortID:    "ab",
			Flow:       "xtls-rprx-vision",
		},
		Address:   []string{AssignTunnelAddress(dir)},
		Interface: TunnelInterface("vless-full"),
		MTU:       1380,
		StateDir:  filepath.Join(dir, "state", "vless-full"),
		LeshyZone: "vless-full",
	}
	vlessPath, err := WriteTunnelConfig(dir, vless)
	if err != nil {
		t.Fatalf("WriteTunnelConfig(vless): %v", err)
	}
	loadedVless, err := Load(vlessPath)
	if err != nil {
		t.Fatalf("Load(vless): %v", err)
	}
	if loadedVless.VLESS == nil {
		t.Fatal("VLESS section lost in roundtrip")
	}
	if loadedVless.VLESS.UUID != "uuid-value" ||
		loadedVless.VLESS.ServerName != "sni.example" ||
		loadedVless.VLESS.PublicKey != "public-key-value" ||
		loadedVless.VLESS.ShortID != "ab" ||
		loadedVless.VLESS.Flow != "xtls-rprx-vision" ||
		loadedVless.VLESS.Endpoint != "vless.example:443" {
		t.Fatalf("VLESS fields did not survive the roundtrip: %+v", loadedVless.VLESS)
	}

	// An existing destination is refused: the create linearization point
	// never overwrites a committed role.
	if _, err := WriteTunnelConfig(dir, awg); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate WriteTunnelConfig error = %v, want already-exists", err)
	}

	// No create helper derives the Unix state layout: a caller-provided
	// StateDir is preserved verbatim by the roundtrip.
	if loaded.StateDir != filepath.Join(dir, "state", "awg-full") {
		t.Fatalf("StateDir = %q, want the caller-owned path", loaded.StateDir)
	}
	if strings.Contains(loaded.StateDir, "/etc/kikimora") ||
		strings.Contains(loaded.StateDir, "/var/lib/kikimora") {
		t.Fatalf("a create helper derived a system state path: %q", loaded.StateDir)
	}
}
