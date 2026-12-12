package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

const managedRoleLifecycleSchema = 1

var managedActivationIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type managedRoleLifecycleRecord struct {
	Schema      int                     `json:"schema"`
	Adds        []managedRoleAdd        `json:"adds,omitempty"`
	Retirements []managedRoleRetirement `json:"retirements,omitempty"`
}

type managedRoleAdd struct {
	OperationID  string `json:"operation_id"`
	Role         string `json:"role"`
	Zone         string `json:"zone"`
	ActivationID string `json:"activation_id"`
	Generation   uint64 `json:"generation"`
	ConfigSHA256 string `json:"config_sha256"`
}

type managedRoleRetirement struct {
	OperationID  string `json:"operation_id"`
	Role         string `json:"role"`
	Zone         string `json:"zone"`
	RulePriority int    `json:"rule_priority,omitempty"`
	ActivationID string `json:"activation_id"`
	Generation   uint64 `json:"generation"`
	ConfigSHA256 string `json:"config_sha256"`
	Phase        string `json:"phase"`
}

const (
	managedRoleRetiring       = "retiring"
	managedRoleResourcesClean = "resources_clean"
)

// PrepareManagedRoleLifecycleStartup resolves the exact role configuration set
// that NewManager may load. Only a recorded staged add is promoted; a completed
// retirement is excluded before the manager reads active TOMLs.
func PrepareManagedRoleLifecycleStartup(configDir, stateDir, routingDir string, configured []string) ([]string, error) {
	if routingDir == "" {
		routingDir = config.DefaultRoutingDir()
	}
	return prepareManagedRoleLifecycleStartup(configDir, stateDir, routingDir, configured)
}

func managedRoleLifecyclePath(stateDir string) string {
	return filepath.Join(stateDir, "managed-role-lifecycle.json")
}

func managedRoleStageDir(stateDir string) string {
	return filepath.Join(stateDir, "managed-role-stage")
}

func managedRoleStagePath(stateDir, role string) string {
	return filepath.Join(managedRoleStageDir(stateDir), role+".toml")
}

func readManagedRoleLifecycle(stateDir string) (managedRoleLifecycleRecord, error) {
	record := managedRoleLifecycleRecord{Schema: managedRoleLifecycleSchema}
	data, err := os.ReadFile(managedRoleLifecyclePath(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, fmt.Errorf("read managed role lifecycle record: %w", err)
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return managedRoleLifecycleRecord{}, fmt.Errorf("decode managed role lifecycle record: %w", err)
	}
	if err := validateManagedRoleLifecycleRecord(record); err != nil {
		return managedRoleLifecycleRecord{}, fmt.Errorf("invalid managed role lifecycle record: %w", err)
	}
	return record, nil
}

func writeManagedRoleLifecycle(stateDir string, record managedRoleLifecycleRecord) error {
	if stateDir == "" {
		return fmt.Errorf("managed role lifecycle requires the core state directory")
	}
	if err := validateManagedRoleLifecycleRecord(record); err != nil {
		return fmt.Errorf("refusing to write invalid managed role lifecycle record: %w", err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("create core state directory: %w", err)
	}
	if len(record.Adds) == 0 && len(record.Retirements) == 0 {
		return fsutil.RemoveDurable(managedRoleLifecyclePath(stateDir))
	}
	record.Schema = managedRoleLifecycleSchema
	return fsutil.WriteAtomicJSON(managedRoleLifecyclePath(stateDir), record, 0o600)
}

func putManagedRoleAdd(stateDir string, add managedRoleAdd) error {
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	for _, existing := range record.Adds {
		if existing.Role == add.Role {
			return fmt.Errorf("role %q already has a staged add", add.Role)
		}
	}
	for _, existing := range record.Retirements {
		if existing.Role == add.Role {
			return fmt.Errorf("role %q already has a retirement in progress", add.Role)
		}
	}
	record.Adds = append(record.Adds, add)
	return writeManagedRoleLifecycle(stateDir, record)
}

func putManagedRoleRetirement(stateDir string, retirement managedRoleRetirement) error {
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	for _, existing := range record.Adds {
		if existing.Role == retirement.Role {
			return fmt.Errorf("role %q has a staged add", retirement.Role)
		}
	}
	for _, existing := range record.Retirements {
		if existing.Role == retirement.Role {
			if existing == retirement {
				return nil
			}
			return fmt.Errorf("role %q already has a different retirement", retirement.Role)
		}
	}
	record.Retirements = append(record.Retirements, retirement)
	return writeManagedRoleLifecycle(stateDir, record)
}

func setManagedRoleRetirementPhase(stateDir, role, operationID, phase string) error {
	if phase != managedRoleRetiring && phase != managedRoleResourcesClean {
		return fmt.Errorf("unsupported managed role retirement phase %q", phase)
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	for index := range record.Retirements {
		retirement := &record.Retirements[index]
		if retirement.Role != role {
			continue
		}
		if retirement.OperationID != operationID {
			return fmt.Errorf("role %q retirement operation changed", role)
		}
		retirement.Phase = phase
		return writeManagedRoleLifecycle(stateDir, record)
	}
	return fmt.Errorf("role %q has no retirement record", role)
}

func removeManagedRoleLifecycleEntry(stateDir, role, operationID string) error {
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	for index := range record.Adds {
		if record.Adds[index].Role == role {
			if record.Adds[index].OperationID != operationID {
				return fmt.Errorf("role %q staged-add operation changed", role)
			}
			record.Adds = slices.Delete(record.Adds, index, index+1)
			return writeManagedRoleLifecycle(stateDir, record)
		}
	}
	for index := range record.Retirements {
		if record.Retirements[index].Role == role {
			if record.Retirements[index].OperationID != operationID {
				return fmt.Errorf("role %q retirement operation changed", role)
			}
			record.Retirements = slices.Delete(record.Retirements, index, index+1)
			return writeManagedRoleLifecycle(stateDir, record)
		}
	}
	return fmt.Errorf("role %q has no managed lifecycle entry", role)
}

func (m *Manager) rejectManagedRoleLifecycleConflict(role string) error {
	m.mu.Lock()
	stateDir := m.stateDir
	m.mu.Unlock()
	if stateDir == "" {
		return nil
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	for _, add := range record.Adds {
		if add.Role == role {
			return fmt.Errorf("role %q already has a staged add; restart the core before editing it", role)
		}
	}
	for _, retirement := range record.Retirements {
		if retirement.Role == role {
			return fmt.Errorf("role %q has a retirement in progress", role)
		}
	}
	if _, err := os.Stat(managedRoleStagePath(stateDir, role)); err == nil {
		return fmt.Errorf("role %q has an unreferenced staged configuration; startup requires operator review", role)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect staged configuration for role %q: %w", role, err)
	}
	return nil
}

func (m *Manager) managedRoleAddPending(role string) (bool, error) {
	m.mu.Lock()
	stateDir := m.stateDir
	m.mu.Unlock()
	if stateDir == "" {
		return false, nil
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return false, err
	}
	for _, add := range record.Adds {
		if add.Role == role {
			return true, nil
		}
	}
	return false, nil
}

func (m *Manager) stagedRoleZones(state committedManagedState, adds []managedRoleAdd) (map[string]string, error) {
	zones := make(map[string]string, len(adds))
	if len(adds) == 0 {
		return zones, nil
	}
	if !state.Managed || state.Marker == nil {
		return nil, fmt.Errorf("staged role additions require a committed managed marker")
	}
	m.mu.Lock()
	roles := make(map[string]*role, len(m.roles))
	zoneOwners := make(map[string]string, len(m.roles))
	for name, current := range m.roles {
		roles[name] = current
		if current == nil || current.cfg == nil {
			continue
		}
		zone := current.cfg.EffectiveEndpointPolicy().Zone
		if zone == "" {
			continue
		}
		if previous := zoneOwners[zone]; previous != "" && previous != name {
			m.mu.Unlock()
			return nil, fmt.Errorf("managed zone %q is claimed by roles %q and %q", zone, previous, name)
		}
		zoneOwners[zone] = name
	}
	m.mu.Unlock()
	for _, add := range adds {
		if add.ActivationID != state.Marker.ActivationID || add.Generation != state.Marker.ModeGeneration {
			return nil, fmt.Errorf("staged role %q belongs to a different managed activation", add.Role)
		}
		current := roles[add.Role]
		if current == nil || current.cfg == nil || current.configPath == "" {
			return nil, fmt.Errorf("staged role %q is not loaded from its active TOML", add.Role)
		}
		data, err := os.ReadFile(current.configPath)
		if err != nil {
			return nil, fmt.Errorf("read staged role %q active TOML: %w", add.Role, err)
		}
		if managedRoleConfigHash(data) != add.ConfigSHA256 {
			return nil, fmt.Errorf("staged role %q active TOML does not match its lifecycle record", add.Role)
		}
		zone := current.cfg.EffectiveEndpointPolicy().Zone
		if current.cfg.Name != add.Role || zone != add.Zone {
			return nil, fmt.Errorf("staged role %q active configuration identity does not match its lifecycle record", add.Role)
		}
		if previous := zoneOwners[zone]; previous != "" && previous != add.Role {
			return nil, fmt.Errorf("staged role zone %q is already claimed by role %q", zone, previous)
		}
		zoneOwners[zone] = add.Role
		zones[add.Role] = zone
	}
	return zones, nil
}

func completeManagedRoleAdds(stateDir string, adds []managedRoleAdd) error {
	for _, add := range adds {
		stagePath := managedRoleStagePath(stateDir, add.Role)
		if err := fsutil.RemoveDurable(stagePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove promoted stage for role %q: %w", add.Role, err)
		}
		if err := removeManagedRoleLifecycleEntry(stateDir, add.Role, add.OperationID); err != nil {
			return fmt.Errorf("clear staged-add record for role %q: %w", add.Role, err)
		}
	}
	return nil
}

// commitStagedManagedRoleAddsAfterLifecycleReplay extends the committed
// marker only after retirement replay has finished. The prepared startup pass
// has already matched each staged record to its exact active TOML; this pass
// rechecks the loaded role set after retirements, persists the marker, verifies
// the generated Leshy config, and only then removes the staging records.
func (m *Manager) commitStagedManagedRoleAddsAfterLifecycleReplay(stateDir string, adds []managedRoleAdd) error {
	if len(adds) == 0 {
		return nil
	}
	m.mu.Lock()
	state := m.startupCommitted
	m.mu.Unlock()
	roleZones, err := m.stagedRoleZones(state, adds)
	if err != nil {
		return fmt.Errorf("validate staged managed roles after lifecycle replay: %w", err)
	}
	state, err = m.extendManagedMarkerForRoleZones(state, roleZones)
	if err != nil {
		return fmt.Errorf("extend the managed marker for staged roles: %w", err)
	}
	for role := range roleZones {
		m.SetManagedSelectedRole(role, true)
	}
	// The same contract as a live add: a promoted role joins the durable
	// desired state, explicitly false. The all-off drain replayed after this
	// promotion compares the in-memory desired set with the durable one, and
	// a role missing from the latter made the core refuse to start (R8A,
	// W6.7 row 12 after a DISCONNECT, 2026-12-12).
	m.mu.Lock()
	desired := m.desiredStateLocked()
	m.mu.Unlock()
	if err := m.saveDesiredSnapshot(context.Background(), desired); err != nil {
		return fmt.Errorf("persist the promoted roles in the desired state: %w", err)
	}
	m.mu.Lock()
	m.startupCommitted = state
	m.mu.Unlock()
	if err := m.RegenerateAndVerifyLeshyConfig(state); err != nil {
		return fmt.Errorf("regenerate and verify the staged-role policy: %w", err)
	}
	if err := completeManagedRoleAdds(stateDir, adds); err != nil {
		return fmt.Errorf("complete staged managed role additions: %w", err)
	}
	return nil
}

func (m *Manager) stageManagedRoleAddLocked(cfg *config.Config, cleanupSecret func() error) (string, error) {
	name := cfg.Name
	m.mu.Lock()
	stateDir := m.stateDir
	committed := m.startupCommitted
	m.mu.Unlock()
	if stateDir == "" || !committed.Managed || committed.Marker == nil {
		return "", fmt.Errorf("managed role creation requires a committed activation and core state directory")
	}
	zone := cfg.EffectiveEndpointPolicy().Zone
	if zone == "" {
		return "", fmt.Errorf("a managed core requires a nonempty Leshy zone for %q", name)
	}
	cleanupUncommitted := func(primary error) error {
		var cleanupErr error
		if err := fsutil.RemoveDurable(managedRoleStagePath(stateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErr = fmt.Errorf("remove the uncommitted staged TOML: %w", err)
		}
		if cleanupSecret != nil {
			if err := cleanupSecret(); err != nil && cleanupErr == nil {
				cleanupErr = fmt.Errorf("cleanup callback failed: %w", err)
			}
		}
		if cleanupErr != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityManagedLifecycle, name+":uncommitted-stage", fmt.Sprintf("staged role add rollback is unproved: %v (original failure: %v)", cleanupErr, primary))
			m.mu.Unlock()
			return errors.Join(primary, cleanupErr)
		}
		return primary
	}
	if err := os.MkdirAll(managedRoleStageDir(stateDir), 0o700); err != nil {
		return "", cleanupUncommitted(fmt.Errorf("create managed role staging directory: %w", err))
	}
	if _, err := config.WriteTunnelConfig(managedRoleStageDir(stateDir), cfg); err != nil {
		return "", cleanupUncommitted(err)
	}
	stagePath := managedRoleStagePath(stateDir, name)
	data, err := os.ReadFile(stagePath)
	if err != nil {
		return "", cleanupUncommitted(fmt.Errorf("read staged role TOML: %w", err))
	}
	operationID, err := newManagedRoleOperationID()
	if err != nil {
		return "", cleanupUncommitted(err)
	}
	add := managedRoleAdd{
		OperationID:  operationID,
		Role:         name,
		Zone:         zone,
		ActivationID: committed.Marker.ActivationID,
		Generation:   committed.Marker.ModeGeneration,
		ConfigSHA256: managedRoleConfigHash(data),
	}
	if err := putManagedRoleAdd(stateDir, add); err != nil {
		record, readErr := readManagedRoleLifecycle(stateDir)
		if readErr == nil {
			for _, existing := range record.Adds {
				if existing == add {
					m.mu.Lock()
					m.quarantinePolicyAuthorityLocked(policyAuthorityManagedLifecycle, operationID, fmt.Sprintf("managed role add %q has an unconfirmed durable record: %v", name, err))
					m.mu.Unlock()
					return "", fmt.Errorf("stage managed role %q; durable commit is unconfirmed: %w", name, err)
				}
			}
		} else {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityManagedLifecycle, operationID, fmt.Sprintf("managed role add %q record cannot be classified: %v (write error: %v)", name, readErr, err))
			m.mu.Unlock()
			return "", fmt.Errorf("stage managed role %q; durable record cannot be classified: %w", name, errors.Join(err, readErr))
		}
		return "", cleanupUncommitted(fmt.Errorf("write managed role add record: %w", err))
	}
	return name, nil
}

func validateManagedRoleLifecycleRecord(record managedRoleLifecycleRecord) error {
	if record.Schema != managedRoleLifecycleSchema {
		return fmt.Errorf("unsupported schema %d", record.Schema)
	}
	seen := make(map[string]string, len(record.Adds)+len(record.Retirements))
	validateIdentity := func(operationID, role, activationID, hash string, generation uint64) error {
		if len(operationID) != 32 || !isLowerHex(operationID) {
			return fmt.Errorf("role %q has an invalid operation id", role)
		}
		if !config.ValidateInstanceName(role) {
			return fmt.Errorf("invalid role name %q", role)
		}
		if !managedActivationIDPattern.MatchString(activationID) || generation == 0 {
			return fmt.Errorf("role %q has an incomplete managed identity", role)
		}
		if len(hash) != sha256.Size*2 || !isLowerHex(hash) {
			return fmt.Errorf("role %q has an invalid config hash", role)
		}
		return nil
	}
	for _, add := range record.Adds {
		if err := validateIdentity(add.OperationID, add.Role, add.ActivationID, add.ConfigSHA256, add.Generation); err != nil {
			return err
		}
		if add.Zone == "" {
			return fmt.Errorf("staged role %q has no managed zone", add.Role)
		}
		if previous := seen[add.Role]; previous != "" {
			return fmt.Errorf("role %q has conflicting lifecycle entries %q and add", add.Role, previous)
		}
		seen[add.Role] = "add"
	}
	for _, retirement := range record.Retirements {
		if err := validateIdentity(retirement.OperationID, retirement.Role, retirement.ActivationID, retirement.ConfigSHA256, retirement.Generation); err != nil {
			return err
		}
		if retirement.Phase != managedRoleRetiring && retirement.Phase != managedRoleResourcesClean {
			return fmt.Errorf("role %q has unsupported retirement phase %q", retirement.Role, retirement.Phase)
		}
		if previous := seen[retirement.Role]; previous != "" {
			return fmt.Errorf("role %q has conflicting lifecycle entries %q and retirement", retirement.Role, previous)
		}
		seen[retirement.Role] = "retirement"
	}
	return nil
}

func isLowerHex(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && hex.EncodeToString(decoded) == value
}

func newManagedRoleOperationID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate managed role lifecycle id: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

func managedRoleConfigHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// prepareManagedRoleLifecycleStartup promotes only exact staged additions and
// excludes resources-clean retirements before NewManager reads active TOMLs.
// Arbitrary files in the stage directory never acquire runtime authority.
func prepareManagedRoleLifecycleStartup(configDir, stateDir, routingDir string, configured []string) ([]string, error) {
	if stateDir == "" {
		return configured, nil
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return nil, err
	}
	if len(record.Adds) == 0 && len(record.Retirements) == 0 {
		if err := rejectOrphanManagedRoleStages(stateDir, nil); err != nil {
			return nil, err
		}
		return configured, nil
	}
	if configDir == "" || stateDir == "" {
		return nil, fmt.Errorf("managed role lifecycle records require config and state directories")
	}
	marker, found, err := readManagedMarker(filepath.Join(configDir, "leshy-managed.json"))
	if err != nil {
		return nil, err
	}
	if !found || marker == nil {
		return nil, fmt.Errorf("managed role lifecycle record exists without a committed managed marker")
	}
	paths := append([]string(nil), configured...)
	seenPath := make(map[string]bool, len(paths))
	for _, path := range paths {
		seenPath[filepath.Clean(path)] = true
	}
	stageRoles := make(map[string]bool, len(record.Adds))
	for _, add := range record.Adds {
		if marker.ActivationID != add.ActivationID || marker.ModeGeneration != add.Generation {
			return nil, fmt.Errorf("staged role %q belongs to a different managed activation", add.Role)
		}
		stageRoles[add.Role] = true
		activePath := filepath.Join(configDir, add.Role+".toml")
		stagePath := managedRoleStagePath(stateDir, add.Role)
		activeData, activeErr := os.ReadFile(activePath)
		stageData, stageErr := os.ReadFile(stagePath)
		activeExists := activeErr == nil
		stageExists := stageErr == nil
		if activeErr != nil && !errors.Is(activeErr, os.ErrNotExist) {
			return nil, fmt.Errorf("read active TOML for staged role %q: %w", add.Role, activeErr)
		}
		if stageErr != nil && !errors.Is(stageErr, os.ErrNotExist) {
			return nil, fmt.Errorf("read staged TOML for role %q: %w", add.Role, stageErr)
		}
		if !activeExists && !stageExists {
			return nil, fmt.Errorf("staged role %q has neither a staging TOML nor a promoted TOML", add.Role)
		}
		if activeExists && managedRoleConfigHash(activeData) != add.ConfigSHA256 {
			return nil, fmt.Errorf("active TOML identity for staged role %q does not match its lifecycle record", add.Role)
		}
		if stageExists && managedRoleConfigHash(stageData) != add.ConfigSHA256 {
			return nil, fmt.Errorf("staged TOML identity for role %q does not match its lifecycle record", add.Role)
		}
		data := stageData
		cfgPath := stagePath
		if activeExists {
			data = activeData
			cfgPath = activePath
		}
		cfg, err := config.Load(cfgPath)
		if err != nil {
			return nil, fmt.Errorf("validate staged role %q: %w", add.Role, err)
		}
		if cfg.Name != add.Role || cfg.EffectiveEndpointPolicy().Zone != add.Zone {
			return nil, fmt.Errorf("staged role %q configuration identity does not match its lifecycle record", add.Role)
		}
		for _, otherPath := range paths {
			if filepath.Clean(otherPath) == filepath.Clean(activePath) {
				continue
			}
			other, err := config.Load(otherPath)
			if err != nil {
				return nil, fmt.Errorf("validate configured role %q before staged promotion: %w", otherPath, err)
			}
			if other.Name != add.Role && other.EffectiveEndpointPolicy().Zone == add.Zone {
				return nil, fmt.Errorf("staged zone %q is already claimed by role %q", add.Zone, other.Name)
			}
		}
		if !activeExists {
			if err := fsutil.WriteAtomicFile(activePath, data, 0o600); err != nil {
				return nil, fmt.Errorf("promote staged role %q: %w", add.Role, err)
			}
		}
		if !seenPath[filepath.Clean(activePath)] {
			paths = append(paths, activePath)
			seenPath[filepath.Clean(activePath)] = true
		}
	}

	for _, retirement := range record.Retirements {
		if marker.ActivationID != retirement.ActivationID || marker.ModeGeneration != retirement.Generation {
			return nil, fmt.Errorf("retiring role %q belongs to a different managed activation", retirement.Role)
		}
		activePath := filepath.Join(configDir, retirement.Role+".toml")
		data, readErr := os.ReadFile(activePath)
		if retirement.Phase == managedRoleRetiring {
			if readErr != nil {
				return nil, fmt.Errorf("retiring role %q lost its source TOML before resources_clean: %w", retirement.Role, readErr)
			}
			if managedRoleConfigHash(data) != retirement.ConfigSHA256 {
				return nil, fmt.Errorf("retiring role %q source TOML does not match its tombstone", retirement.Role)
			}
			cfg, err := config.Load(activePath)
			if err != nil || cfg.Name != retirement.Role || cfg.EffectiveEndpointPolicy().Zone != retirement.Zone {
				return nil, fmt.Errorf("retiring role %q source TOML identity is invalid: %v", retirement.Role, err)
			}
			if !seenPath[filepath.Clean(activePath)] {
				paths = append(paths, activePath)
				seenPath[filepath.Clean(activePath)] = true
			}
			continue
		}
		if readErr == nil {
			if managedRoleConfigHash(data) != retirement.ConfigSHA256 {
				return nil, fmt.Errorf("resources-clean role %q source TOML does not match its tombstone", retirement.Role)
			}
			if err := fsutil.RemoveDurable(activePath); err != nil {
				return nil, fmt.Errorf("remove resources-clean role %q TOML: %w", retirement.Role, err)
			}
		} else if !errors.Is(readErr, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect resources-clean role %q TOML: %w", retirement.Role, readErr)
		}
		listPath := filepath.Join(routingDir, retirement.Role+".txt")
		if err := fsutil.RemoveDurable(listPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove resources-clean routing list for %q: %w", retirement.Role, err)
		}
		paths = slices.DeleteFunc(paths, func(path string) bool { return filepath.Clean(path) == filepath.Clean(activePath) })
		delete(seenPath, filepath.Clean(activePath))
	}
	if err := rejectOrphanManagedRoleStages(stateDir, stageRoles); err != nil {
		return nil, err
	}
	return paths, nil
}

func rejectOrphanManagedRoleStages(stateDir string, recorded map[string]bool) error {
	entries, err := os.ReadDir(managedRoleStageDir(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read managed role stage directory: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".toml" {
			continue
		}
		role := strings.TrimSuffix(entry.Name(), ".toml")
		if !recorded[role] {
			return fmt.Errorf("unreferenced staged role TOML %q requires operator review", entry.Name())
		}
	}
	return nil
}
