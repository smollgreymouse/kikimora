package control

import (
	"context"
	"fmt"

	"github.com/smollgreymouse/kikimora/toad/internal/core"
)

// 09G-W5.6: the process replacement a configuration edit needs. Ordinary
// RestartTransport may keep a live process running with its old loaded TOML, so
// the edit path replaces the process outright and lets the normal
// RouteReady -> validation -> activation pipeline bring it back.

// replaceRoleProcessForConfigReload stops the current Toad and starts a new one
// from the same TOML path. It returns core.ErrToadRestartPending on a successful
// launch: the replacement has not yet published an authoritative Toad
// generation, so the caller must wait for Ready instead of pretending the
// Validate/Publish steps can run synchronously.
func (m *Manager) replaceRoleProcessForConfigReload(ctx context.Context, name string) error {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	if !r.enabled {
		m.mu.Unlock()
		return fmt.Errorf("role %q is not desired; a configuration reload needs it connected", name)
	}
	if r.process == nil {
		// Nothing is running: there is no stale in-memory configuration to
		// replace. The next ordinary start reads the new TOML anyway.
		m.mu.Unlock()
		return nil
	}
	previous, socket := r.process, r.controlSocket
	r.process = nil
	r.stateValid = false
	r.streamed = false
	// Any pending validator belongs to the old process generation. Its result
	// is fenced by process identity, so release the owner before launching the
	// replacement instead of leaving validationInFlight stuck on stale work.
	r.validationInFlight = false
	r.validationPendingEpoch = 0
	r.operation++
	operation := r.operation
	delete(m.restartHandoffPending, name)
	m.roles[name] = r
	m.bumpLocked()
	m.mu.Unlock()

	// Stop the old process OUTSIDE m.mu: a Toad teardown takes seconds and must
	// never block a snapshot.
	m.stopToad(socket)
	if err := previous.Stop(); err != nil {
		// A failed stop is not proof that the old TUN was released. Keep its
		// handle if this operation still owns the slot so rollback cannot
		// launch another generation over an unproved live process.
		m.mu.Lock()
		if current, exists := m.roles[name]; exists && current == r && current.operation == operation && current.process == nil {
			current.process = previous
			m.bumpLocked()
		}
		m.mu.Unlock()
		return fmt.Errorf("stop the previous Toad for %q: %w", name, err)
	}
	// Start directly (not ConnectRole): desired=true is already committed.
	if err := m.startRoleProcess(ctx, name); err != nil {
		return fmt.Errorf("start the reconfigured Toad for %q: %w", name, err)
	}
	return core.ErrToadRestartPending
}

// releaseRoleResourcesIfStale is the fenced resource teardown a profile
// settlement owns: the newest intent may release a departing role, an older one
// must never tear down a role the newer intent re-enabled. It re-checks the
// epoch under m.mu immediately before the driver call.
func (m *Manager) releaseRoleResourcesIfStale(name string, epoch uint64) error {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	if epoch != m.profileSwitchEpoch || r.enabled {
		m.mu.Unlock()
		return errStaleProfileSettlement
	}
	m.mu.Unlock()
	return m.releaseRoleResources(context.Background(), name, true)
}
