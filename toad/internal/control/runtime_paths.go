package control

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// RuntimePaths overrides the four mutable generated-config surfaces of one
// Manager (U5, docs/roadmap.md §12.1). Production code never sets them: an
// empty field keeps the existing default. Hermetic desktop tests inject a
// temporary root through serve flags so a development core never touches
// /etc/kikimora, /var/lib/kikimora or /run/kikimora.
type RuntimePaths struct {
	// LeshyConfig is the generated router configuration path.
	LeshyConfig string
	// RoutingDir is where the routing lists live.
	RoutingDir string
	// BypassConfig is the global default-route decision file.
	BypassConfig string
	// LeshyPublication is the publication root shared by the generated zone
	// route_target paths and the leshy.FileBridge.
	LeshyPublication string
	// RoleStateRoot is the mutable per-role state root (09G-W3.1). Empty
	// keeps the platform default.
	RoleStateRoot string
	// SecretsDir is where core-owned per-role secret files live (09G-W3.1).
	// Empty keeps the platform default.
	SecretsDir string
}

// ErrRuntimePathsClosed is returned when a caller tries to reconfigure the
// runtime paths after StartupManagedAuthority began.
var ErrRuntimePathsClosed = errors.New("runtime paths are closed once StartupManagedAuthority begins")

// SetRuntimePaths applies the overrides. It must be called before
// StartupManagedAuthority: transition recovery and the committed-mode
// restore read and write the generated Leshy config during that sequence,
// so the paths have to be final before it starts. SetRuntimePaths never
// creates files.
func (m *Manager) SetRuntimePaths(paths RuntimePaths) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runtimePathsClosed {
		return ErrRuntimePathsClosed
	}
	// PC8A §1.3: the path surfaces decide where the strict policy sources
	// live; changing them invalidates the committed policy caches so the next
	// strict load re-reads the new locations before startup authority closes
	// the paths.
	m.roleIPv6 = nil
	m.roleIPv6Loaded = false
	m.bypassMode = ""
	m.bypassModeLoaded = false
	if paths.LeshyConfig != "" {
		m.leshyConfigPath = filepath.Clean(paths.LeshyConfig)
	}
	if paths.RoutingDir != "" {
		m.routingDir = filepath.Clean(paths.RoutingDir)
	}
	if paths.BypassConfig != "" {
		m.bypassConfigPath = filepath.Clean(paths.BypassConfig)
		// The cached route-authority owner follows the injected path.
		m.bypassModeLoaded = false
	}
	if paths.LeshyPublication != "" {
		m.leshyPublicationDir = filepath.Clean(paths.LeshyPublication)
	}
	if paths.RoleStateRoot != "" {
		m.roleStateRoot = filepath.Clean(paths.RoleStateRoot)
	}
	if paths.SecretsDir != "" {
		m.secretsDir = filepath.Clean(paths.SecretsDir)
	}
	return nil
}

// roleStateDirectory is the mutable per-role state directory of one role
// (09G-W3.1): recovery journals, validation artifacts and everything the
// role runtime owns outside its configuration file.
func (m *Manager) roleStateDirectory(name string) string {
	return filepath.Join(m.roleStateRootPath(), name)
}

// secretsDirectory is the core-owned directory of per-role secret files
// (09G-W3.1): 0700 on Linux, SYSTEM+Administrators on Windows.
func (m *Manager) secretsDirectory() string {
	return m.secretsDirPath()
}

// roleStateRootPath resolves the override or the platform default. The
// defaults are derived in platform-specific build files, never by embedding
// Unix paths in shared logic.
func (m *Manager) roleStateRootPath() string {
	if m.roleStateRoot != "" {
		return m.roleStateRoot
	}
	return defaultRoleStateRoot()
}

func (m *Manager) secretsDirPath() string {
	if m.secretsDir != "" {
		return m.secretsDir
	}
	return defaultSecretsDir()
}

// DefaultSecretsDirPath exposes the platform-selected root to pre-manager
// recovery that must restore a protected role secret before configs are read.
func DefaultSecretsDirPath() string { return defaultSecretsDir() }

// leshyPublicationDirectory is the one publication root for generated zone
// route_target paths. It must match the leshy.FileBridge directory so a
// generated config and the bridge never disagree about where zones live.
func (m *Manager) leshyPublicationDirectory() string {
	if m.leshyPublicationDir != "" {
		return m.leshyPublicationDir
	}
	return config.DefaultLeshyVPNDir()
}

// closeRuntimePaths freezes the overrides. StartupManagedAuthority calls it
// once at the beginning; later SetRuntimePaths calls fail closed.
func (m *Manager) closeRuntimePaths() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runtimePathsClosed = true
}

// SetLeshyReloadHook replaces the post-write Leshy service restart. The
// development/test serve passes a no-op hook so a hermetic core run never
// restarts the host's real Leshy unit; production serve never calls this and
// keeps config.ReloadLeshy. The hook must be installed before any mutating
// command runs.
func (m *Manager) SetLeshyReloadHook(hook func(context.Context) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reloadHook = hook
}

// SetDiagnosticsHostSources turns the ambient host collectors (journal,
// event log, platform product-log globs, network state commands) on or off.
// Production keeps them enabled; the hermetic Layer-C fixture disables them
// so a diagnostics capture round trip reads nothing from the host. It is not
// exposed as a control API method.
func (m *Manager) SetDiagnosticsHostSources(enabled bool) error {
	m.mu.Lock()
	collector := m.diagnostics
	m.mu.Unlock()
	if collector == nil {
		return errors.New("diagnostics are not configured: call SetDiagnosticsDir first")
	}
	collector.SetHostSources(enabled)
	return nil
}
