package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateLeshyRejectsInvalidBypassWithoutReplacingConfig(t *testing.T) {
	dir := t.TempDir()
	domainsDir := filepath.Join(dir, "domains")
	if err := os.MkdirAll(domainsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "leshy.toml")
	before := []byte("[server]\nlisten_address = \"127.0.0.1:53053\"\n")
	if err := os.WriteFile(configPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	bypassPath := filepath.Join(dir, "bypass.conf")
	if err := os.WriteFile(bypassPath, []byte("not/a-role\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := generateLeshy([]string{
		"--domains", domainsDir,
		"--config", configPath,
		"--vpn", filepath.Join(dir, "vpn"),
		"--bypass", bypassPath,
	})
	if err == nil || !strings.Contains(err.Error(), "invalid bypass mode") {
		t.Fatalf("generateLeshy error = %v, want invalid bypass mode", err)
	}
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read generated config after rejected policy: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("invalid bypass replaced config:\nbefore: %q\nafter:  %q", before, after)
	}
}

func TestGenerateLeshyAcceptsMissingOrEmptyBypassAsDirect(t *testing.T) {
	for _, tc := range []struct {
		name      string
		writeFile bool
	}{
		{name: "missing"},
		{name: "empty", writeFile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			domainsDir := filepath.Join(dir, "domains")
			if err := os.MkdirAll(domainsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(dir, "leshy.toml")
			bypassPath := filepath.Join(dir, "bypass.conf")
			if tc.writeFile {
				if err := os.WriteFile(bypassPath, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if err := generateLeshy([]string{
				"--domains", domainsDir,
				"--config", configPath,
				"--vpn", filepath.Join(dir, "vpn"),
				"--bypass", bypassPath,
			}); err != nil {
				t.Fatalf("generateLeshy: %v", err)
			}
			generated, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatalf("read generated config: %v", err)
			}
			if len(generated) == 0 || !strings.Contains(string(generated), "[server]") {
				t.Fatalf("generated config is empty or missing server section: %q", generated)
			}
		})
	}
}

func TestGenerateLeshyPreservesManagedModeIdentity(t *testing.T) {
	dir := t.TempDir()
	domainsDir := filepath.Join(dir, "domains")
	if err := os.MkdirAll(domainsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "leshy.toml")
	before := `[server]
listen_address = "127.0.0.1:53053"
routing_backend = "kikimora"
kikimora_socket = "/run/kikimora/core.sock"
kikimora_auth_file = "/etc/kikimora/secrets/leshy.token"
kikimora_activation_id = "0123456789abcdef0123456789abcdef"
kikimora_mode_generation = 42
`
	if err := os.WriteFile(configPath, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := generateLeshy([]string{
		"--domains", domainsDir,
		"--config", configPath,
		"--vpn", filepath.Join(dir, "vpn"),
		"--bypass", filepath.Join(dir, "bypass.conf"),
		"--dns-protocol", "tcp",
	}); err != nil {
		t.Fatalf("generateLeshy: %v", err)
	}

	generated, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read generated config: %v", err)
	}
	for _, want := range []string{
		"routing_backend = \"kikimora\"",
		"kikimora_socket = \"/run/kikimora/core.sock\"",
		"kikimora_auth_file = \"/etc/kikimora/secrets/leshy.token\"",
		"kikimora_activation_id = \"0123456789abcdef0123456789abcdef\"",
		"kikimora_mode_generation = 42",
		"dns_protocol = \"tcp\"",
	} {
		if !strings.Contains(string(generated), want) {
			t.Errorf("generated config does not preserve %q:\n%s", want, generated)
		}
	}
}
