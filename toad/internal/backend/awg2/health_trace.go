package awg2

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/backend"
	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

const healthTracePathEnv = "KIKIMORA_AWG_HEALTH_TRACE"

type healthTraceRecord struct {
	SampledAt     string `json:"sampled_at"`
	PID           int    `json:"pid"`
	Role          string `json:"role"`
	Interface     string `json:"interface"`
	HandshakeSec  string `json:"last_handshake_time_sec"`
	HandshakeNsec string `json:"last_handshake_time_nsec"`
	AgeMS         *int64 `json:"last_handshake_age_ms"`
	Connected     bool   `json:"connected"`
	State         string `json:"state"`
	RXBytes       uint64 `json:"rx_bytes"`
	TXBytes       uint64 `json:"tx_bytes"`
	Endpoint      string `json:"endpoint"`
}

// writeHealthTrace emits only handshake timing and transport counters. It is
// opt-in and deliberately excludes the full UAPI response, which can contain
// peer configuration unrelated to this diagnostic.
func writeHealthTrace(cfg *config.Config, raw string, health backend.Health, sampledAt time.Time) error {
	path := strings.TrimSpace(os.Getenv(healthTracePathEnv))
	if path == "" {
		return nil
	}

	record := healthTraceRecord{
		SampledAt: sampledAt.UTC().Format(time.RFC3339Nano),
		PID:       os.Getpid(),
		Connected: health.Connected,
		State:     health.State,
		RXBytes:   health.RXBytes,
		TXBytes:   health.TXBytes,
		Endpoint:  health.Endpoint,
	}
	if cfg != nil {
		record.Role = cfg.Name
		record.Interface = cfg.Interface
	}
	if health.LastHandshakeAge != nil {
		ageMS := health.LastHandshakeAge.Milliseconds()
		record.AgeMS = &ageMS
	}

	scanner := bufio.NewScanner(strings.NewReader(raw))
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "last_handshake_time_sec":
			record.HandshakeSec = value
		case "last_handshake_time_nsec":
			record.HandshakeNsec = value
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan AWG health trace fields: %w", err)
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open AWG health trace: %w", err)
	}
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("secure AWG health trace: %w", err)
	}
	if err := json.NewEncoder(file).Encode(record); err != nil {
		return fmt.Errorf("write AWG health trace: %w", err)
	}
	return nil
}
