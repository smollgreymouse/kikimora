//go:build windows

package control

import (
	"net"
	"path/filepath"
	"testing"
	"time"
)

// controlTestSocket returns a separate short AF_UNIX socket path per test.
// A previous listener may still be closing when the next test starts.
func controlTestSocket(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, "c.sock")
}

// waitForControlEndpoint blocks until the listener is reachable. Windows does
// not expose Unix socket files to os.Stat, so readiness is probed by dialing.
func waitForControlEndpoint(t *testing.T, address string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, err := net.DialTimeout("unix", address, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("control endpoint %s never became reachable: %v", address, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
