package control

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/platform"
)

const (
	firstDynamicEndpointRulePriority = 52
	lastDynamicEndpointRulePriority  = 32765
)

// allocateEndpointRulePriority runs under policyMu. It reserves priorities
// from loaded and persisted role state before choosing the first free slot in
// the endpoint-policy interval. Kernel priorities are observations, never
// ownership claims: this allocator only avoids them.
func (m *Manager) allocateEndpointRulePriority(ctx context.Context) (int, error) {
	reserved := make(map[int]struct{})
	reserve := func(priority int) {
		if priority > 0 {
			reserved[priority] = struct{}{}
		}
	}

	m.mu.Lock()
	configDir, stateDir := m.configDir, m.stateDir
	roleConfigs := make(map[string]*config.Config, len(m.roles))
	rolePaths := make(map[string]string, len(m.roles))
	for name, current := range m.roles {
		if current == nil {
			continue
		}
		roleConfigs[name] = current.cfg
		rolePaths[name] = current.configPath
	}
	observed := m.endpointRulePriorities
	m.mu.Unlock()

	for _, cfg := range roleConfigs {
		if cfg != nil {
			reserve(cfg.EffectiveEndpointPolicy().Priority)
		}
	}

	// The config directory is the durable source of role priorities. Reading it
	// also covers a valid role TOML that has not yet been registered in memory.
	if configDir != "" {
		entries, err := os.ReadDir(configDir)
		if err != nil {
			return 0, fmt.Errorf("read role config directory: %w", err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".toml") {
				continue
			}
			cfg, err := config.Load(filepath.Join(configDir, entry.Name()))
			if err != nil {
				return 0, fmt.Errorf("read endpoint priority from %s: %w", entry.Name(), err)
			}
			reserve(cfg.EffectiveEndpointPolicy().Priority)
		}
	}

	var lifecycle managedRoleLifecycleRecord
	if stateDir != "" {
		var err error
		lifecycle, err = readManagedRoleLifecycle(stateDir)
		if err != nil {
			return 0, err
		}
		for _, add := range lifecycle.Adds {
			if add.Zone == "" {
				continue
			}
			cfg, err := loadLifecycleRoleConfig(configDir, rolePaths, stateDir, add.Role, add.ConfigSHA256)
			if err != nil {
				return 0, fmt.Errorf("reserve staged role %q endpoint priority: %w", add.Role, err)
			}
			policy := cfg.EffectiveEndpointPolicy()
			if cfg.Name != add.Role || policy.Zone != add.Zone || policy.Priority == 0 {
				return 0, fmt.Errorf("staged role %q has incomplete endpoint policy identity", add.Role)
			}
			reserve(policy.Priority)
		}
		for _, retirement := range lifecycle.Retirements {
			if retirement.Zone == "" {
				continue
			}
			if retirement.RulePriority != 0 {
				reserve(retirement.RulePriority)
				continue
			}
			// Pre-field tombstones are still in flight. Recover the old value
			// from the exact source TOML while it exists; once it is gone, the
			// tombstone is insufficient evidence to safely reuse its slot.
			cfg, err := loadLifecycleRoleConfig(configDir, rolePaths, stateDir, retirement.Role, retirement.ConfigSHA256)
			if err != nil {
				return 0, fmt.Errorf("cannot determine endpoint priority for retiring role %q: %w", retirement.Role, err)
			}
			policy := cfg.EffectiveEndpointPolicy()
			if cfg.Name != retirement.Role || policy.Zone != retirement.Zone || policy.Priority == 0 {
				return 0, fmt.Errorf("retiring role %q has no recoverable endpoint priority", retirement.Role)
			}
			reserve(policy.Priority)
		}

		stageDir := managedRoleStageDir(stateDir)
		staged, err := os.ReadDir(stageDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("read staged role directory: %w", err)
		}
		for _, entry := range staged {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".toml") {
				continue
			}
			cfg, err := config.Load(filepath.Join(stageDir, entry.Name()))
			if err != nil {
				return 0, fmt.Errorf("read staged endpoint priority from %s: %w", entry.Name(), err)
			}
			policy := cfg.EffectiveEndpointPolicy()
			if policy.Zone != "" && policy.Priority == 0 {
				return 0, fmt.Errorf("staged role %q has no endpoint rule priority", cfg.Name)
			}
			reserve(policy.Priority)
		}
	}

	if observed == nil {
		observed = observedEndpointRulePriorities
	}
	priorities, err := observed(ctx)
	if err != nil {
		return 0, fmt.Errorf("observe existing endpoint rule priorities: %w", err)
	}
	for _, priority := range priorities {
		reserve(priority)
	}

	for priority := firstDynamicEndpointRulePriority; priority <= lastDynamicEndpointRulePriority; priority++ {
		if _, occupied := reserved[priority]; !occupied {
			return priority, nil
		}
	}
	return 0, fmt.Errorf("no endpoint rule priority is available in %d-%d", firstDynamicEndpointRulePriority, lastDynamicEndpointRulePriority)
}

func loadLifecycleRoleConfig(configDir string, rolePaths map[string]string, stateDir, role, expectedHash string) (*config.Config, error) {
	stagePath := managedRoleStagePath(stateDir, role)
	activePath := rolePaths[role]
	if activePath == "" && configDir != "" {
		activePath = filepath.Join(configDir, role+".toml")
	}
	path := stagePath
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		path = activePath
	} else if err != nil {
		return nil, err
	}
	if path == "" {
		return nil, os.ErrNotExist
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if expectedHash != "" && managedRoleConfigHash(data) != expectedHash {
		return nil, fmt.Errorf("source TOML hash does not match lifecycle record")
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func observedEndpointRulePriorities(ctx context.Context) ([]int, error) {
	routeManager, _ := platform.DefaultRouteManager()
	snapshot, err := routeManager.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	priorities := make([]int, 0, len(snapshot.Rules))
	for _, rule := range snapshot.Rules {
		if rule.Priority > 0 {
			priorities = append(priorities, rule.Priority)
		}
	}
	return priorities, nil
}
