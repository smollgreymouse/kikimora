package awg2

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/backend"
	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

func TestWriteHealthTraceIsOptInAndOmitsUnrelatedUAPI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "awg-health.jsonl")
	t.Setenv(healthTracePathEnv, path)
	age := 137 * time.Millisecond
	health := backend.Health{
		State:            "online",
		Connected:        true,
		LastHandshakeAge: &age,
		RXBytes:          92,
		TXBytes:          445,
		Endpoint:         "72.56.119.116:31912",
	}
	raw := "private_key=must-not-be-recorded\nlast_handshake_time_sec=1796557007\nlast_handshake_time_nsec=995000000\nrx_bytes=92\ntx_bytes=445\n"
	sampledAt := time.Unix(1796557008, 132000000)

	if err := writeHealthTrace(&config.Config{Name: "fra-amnwg", Interface: "kk-fra-amnwg"}, raw, health, sampledAt); err != nil {
		t.Fatalf("writeHealthTrace() error = %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if strings.Contains(string(data), "private_key") || strings.Contains(string(data), "must-not-be-recorded") {
		t.Fatalf("trace included unrelated UAPI data: %s", data)
	}
	var got healthTraceRecord
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if got.HandshakeSec != "1796557007" || got.HandshakeNsec != "995000000" {
		t.Fatalf("trace handshake timestamp = %s.%s", got.HandshakeSec, got.HandshakeNsec)
	}
	if got.SampledAt != sampledAt.UTC().Format(time.RFC3339Nano) || got.AgeMS == nil || *got.AgeMS != 137 {
		t.Fatalf("trace sample time/age = %s/%v", got.SampledAt, got.AgeMS)
	}
	if got.Role != "fra-amnwg" || got.Interface != "kk-fra-amnwg" || got.RXBytes != 92 || got.TXBytes != 445 {
		t.Fatalf("trace identity/counters = %+v", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("trace permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestWriteHealthTraceDisabledDoesNotCreateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "awg-health.jsonl")
	t.Setenv(healthTracePathEnv, " ")
	if err := writeHealthTrace(nil, "last_handshake_time_sec=0\n", backend.Health{}, time.Now()); err != nil {
		t.Fatalf("writeHealthTrace() error = %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("trace file unexpectedly exists or stat failed: %v", err)
	}
}
