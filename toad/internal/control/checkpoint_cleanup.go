package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

func (m *SelectedRouteManager) checkpointPath(role string) (string, error) {
	if m.stateDir == nil {
		return "", fmt.Errorf("role %q has no selected-route checkpoint path resolver", role)
	}
	dir, ok := m.stateDir(role)
	if !ok || dir == "" {
		return "", fmt.Errorf("role %q has no selected-route checkpoint path", role)
	}
	path := filepath.Join(dir, "selected-routes.json")
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", fmt.Errorf("role %q has a non-canonical selected-route checkpoint path", role)
	}
	return path, nil
}

// deferReceiptCheckpointWrite allows only a generation-only retirement write
// to wait for the journaled all-off cleanup protocol. The witnessed checkpoint
// and registry must already be empty, and the receipt's exact route identities
// must still be freshly absent.
func (m *SelectedRouteManager) deferReceiptCheckpointWrite(ctx context.Context, role string) (bool, error) {
	if m.stateDir == nil {
		return false, nil
	}
	if dir, ok := m.stateDir(role); !ok || dir == "" {
		return false, nil
	}
	path, err := m.checkpointPath(role)
	if err != nil {
		return false, err
	}
	m.checkpointWriteMu.Lock()
	guard, guarded := m.checkpointGuards[path]
	m.checkpointWriteMu.Unlock()
	if !guarded {
		return false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read protected all-off checkpoint for %q before deferring its generation write: %w", role, err)
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != guard.sha256 {
		return false, fmt.Errorf("all-off checkpoint witness for %q changed since its durable drain receipt", role)
	}
	checkpoint, err := routing.ReadSelectedRoutesCheckpoint(path)
	if err != nil {
		return false, fmt.Errorf("decode protected all-off checkpoint for %q: %w", role, err)
	}
	if checkpoint.Role != role || checkpoint.Platform != routing.RuntimeCheckpointPlatform() ||
		checkpoint.ActivationID != guard.activationID || checkpoint.ModeGeneration != guard.modeGeneration {
		return false, fmt.Errorf("protected all-off checkpoint for %q changed its managed activation", role)
	}
	if len(checkpoint.Entries) != 0 || len(m.registry.Snapshot(role)) != 0 {
		return false, nil
	}

	journalDir, err := m.handoverJournalDir()
	if err != nil {
		return false, fmt.Errorf("resolve the durable all-off journal before deferring checkpoint %q: %w", role, err)
	}
	journal, exists, err := ReadProfileSwitchJournal(journalDir)
	if err != nil {
		return false, fmt.Errorf("read the durable all-off journal before deferring checkpoint %q: %w", role, err)
	}
	if !exists || journal.ID != guard.operationID || journal.StopRequest == nil ||
		journal.StopRequest.ID != guard.stopRequestID || journal.DrainReceipt == nil {
		return false, fmt.Errorf("protected checkpoint %q has no matching durable all-off receipt", role)
	}
	if err := validateDisconnectAllDrainReceiptBinding(journal, journal.DrainReceipt.Hold.SourceRole,
		guard.activationID, guard.modeGeneration); err != nil {
		return false, fmt.Errorf("validate the all-off receipt before deferring checkpoint %q: %w", role, err)
	}
	if err := m.verifyBypassHandoverDrained(ctx, bypassDrainReceiptHandover(*journal.DrainReceipt)); err != nil {
		return false, fmt.Errorf("fresh resource absence proof before deferring checkpoint %q: %w", role, err)
	}
	return true, nil
}

func (m *SelectedRouteManager) prepareBypassDrainCheckpointCleanupPlan(
	journal ProfileSwitchJournal,
	roles []string,
	activationID string,
	modeGeneration uint64,
) (BypassDrainCheckpointCleanupPlan, error) {
	if journal.DrainReceipt == nil {
		return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("all-off checkpoint cleanup has no drain receipt")
	}
	orderedRoles := append([]string(nil), roles...)
	sort.Strings(orderedRoles)
	if len(orderedRoles) == 0 || len(orderedRoles) != len(journal.DrainReceipt.CheckpointWitnesses) {
		return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("all-off checkpoint cleanup inventory differs from its receipt")
	}
	if err := validateDisconnectAllDrainReceiptBinding(journal, journal.DrainReceipt.Hold.SourceRole, activationID, modeGeneration); err != nil {
		return BypassDrainCheckpointCleanupPlan{}, err
	}
	plan := BypassDrainCheckpointCleanupPlan{Version: 1, Entries: make([]BypassDrainCheckpointCleanupPlanEntry, 0, len(orderedRoles))}
	for i, role := range orderedRoles {
		witness := journal.DrainReceipt.CheckpointWitnesses[i]
		if witness.Role != role {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("all-off checkpoint cleanup inventory differs from its receipt at role %q", role)
		}
		path, err := m.checkpointPath(role)
		if err != nil {
			return BypassDrainCheckpointCleanupPlan{}, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("read receipt-protected checkpoint for %q: %w", role, err)
		}
		digest := sha256.Sum256(data)
		sourceSHA := hex.EncodeToString(digest[:])
		if sourceSHA != witness.SHA256 {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("checkpoint for %q changed since its durable drain receipt", role)
		}
		checkpoint, err := routing.ReadSelectedRoutesCheckpoint(path)
		if err != nil {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("decode receipt-protected checkpoint for %q: %w", role, err)
		}
		if checkpoint.Role != role || checkpoint.Platform != routing.RuntimeCheckpointPlatform() ||
			checkpoint.ActivationID != activationID || checkpoint.ModeGeneration != modeGeneration {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("receipt-protected checkpoint for %q has a different activation", role)
		}
		if len(checkpoint.Entries) != 0 || len(m.registry.Snapshot(role)) != 0 {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("receipt-protected checkpoint or registry for %q still contains selected-route ownership", role)
		}
		if checkpoint.RouteGeneration == 0 {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("receipt-protected checkpoint for %q has no route generation", role)
		}
		targetGeneration := m.routeGenerationLocked(role)
		if targetGeneration <= checkpoint.RouteGeneration {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("retirement generation for %q did not advance beyond its protected checkpoint", role)
		}
		target := checkpoint
		target.RouteGeneration = targetGeneration
		target.Entries = make([]routing.SelectedRoute, 0)
		targetBytes, err := json.Marshal(target)
		if err != nil {
			return BypassDrainCheckpointCleanupPlan{}, fmt.Errorf("encode empty checkpoint cleanup target for %q: %w", role, err)
		}
		targetBytes = append(targetBytes, '\n')
		targetDigest := sha256.Sum256(targetBytes)
		plan.Entries = append(plan.Entries, BypassDrainCheckpointCleanupPlanEntry{
			Role: role, Path: path, ActivationID: activationID, ModeGeneration: modeGeneration,
			SourceRouteGeneration: checkpoint.RouteGeneration, TargetRouteGeneration: targetGeneration,
			SourceSHA256: sourceSHA, TargetSHA256: hex.EncodeToString(targetDigest[:]), TargetBytes: targetBytes,
		})
	}
	return plan, nil
}

func (m *SelectedRouteManager) restoreBypassDrainCheckpointCleanupPlan(
	ctx context.Context,
	journal ProfileSwitchJournal,
	roles []string,
	activationID string,
	modeGeneration uint64,
	restoreHold bool,
) error {
	if journal.CheckpointCleanup == nil {
		return fmt.Errorf("checkpoint cleanup phase has no durable plan")
	}
	if err := validateProfileSwitchJournal(journal); err != nil {
		return err
	}
	if err := validateDisconnectAllDrainReceiptBinding(journal, journal.DrainReceipt.Hold.SourceRole, activationID, modeGeneration); err != nil {
		return err
	}
	orderedRoles := append([]string(nil), roles...)
	sort.Strings(orderedRoles)
	if len(orderedRoles) != len(journal.CheckpointCleanup.Entries) {
		return fmt.Errorf("checkpoint cleanup plan does not cover every managed role")
	}
	if restoreHold {
		if err := m.installBypassDrainReceiptHold(ctx, *journal.DrainReceipt); err != nil {
			return fmt.Errorf("restore the deny-only selected-route hold for checkpoint cleanup: %w", err)
		}
	}
	type classifiedEntry struct {
		entry    BypassDrainCheckpointCleanupPlanEntry
		current  []byte
		isSource bool
	}
	classified := make([]classifiedEntry, 0, len(journal.CheckpointCleanup.Entries))
	for i, entry := range journal.CheckpointCleanup.Entries {
		if entry.Role != orderedRoles[i] || entry.ActivationID != activationID || entry.ModeGeneration != modeGeneration {
			return fmt.Errorf("checkpoint cleanup plan binding differs for role %q", entry.Role)
		}
		path, err := m.checkpointPath(entry.Role)
		if err != nil {
			return err
		}
		if path != entry.Path {
			return fmt.Errorf("checkpoint cleanup plan path for %q differs from the active state directory", entry.Role)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read checkpoint cleanup source for %q: %w", entry.Role, err)
		}
		digest := sha256.Sum256(data)
		hash := hex.EncodeToString(digest[:])
		if hash != entry.SourceSHA256 && hash != entry.TargetSHA256 {
			return fmt.Errorf("checkpoint for %q matches neither its planned source nor target SHA-256", entry.Role)
		}
		if hash == entry.TargetSHA256 {
			if !bytes.Equal(data, entry.TargetBytes) {
				return fmt.Errorf("checkpoint target bytes for %q differ despite a matching SHA-256", entry.Role)
			}
			if err := validateCleanupTargetBytes(entry, data); err != nil {
				return err
			}
		} else {
			checkpoint, err := routing.ReadSelectedRoutesCheckpoint(path)
			if err != nil {
				return fmt.Errorf("decode checkpoint cleanup source for %q: %w", entry.Role, err)
			}
			if checkpoint.Role != entry.Role || checkpoint.Platform != routing.RuntimeCheckpointPlatform() ||
				checkpoint.ActivationID != activationID || checkpoint.ModeGeneration != modeGeneration ||
				checkpoint.RouteGeneration != entry.SourceRouteGeneration || len(checkpoint.Entries) != 0 {
				return fmt.Errorf("checkpoint cleanup source for %q has unexpected contents", entry.Role)
			}
		}
		if len(m.registry.Snapshot(entry.Role)) != 0 {
			return fmt.Errorf("selected-route registry for %q is not empty during checkpoint cleanup", entry.Role)
		}
		classified = append(classified, classifiedEntry{entry: entry, current: data, isSource: hash == entry.SourceSHA256})
	}

	// Install the receipt guard for every classified file before changing any
	// bytes. Existing source or target files are both accepted for crash replay.
	m.checkpointWriteMu.Lock()
	for i := range classified {
		item := &classified[i]
		data, err := os.ReadFile(item.entry.Path)
		if err != nil {
			m.checkpointWriteMu.Unlock()
			return fmt.Errorf("recheck checkpoint cleanup source for %q: %w", item.entry.Role, err)
		}
		digest := sha256.Sum256(data)
		hash := hex.EncodeToString(digest[:])
		if hash != item.entry.SourceSHA256 && hash != item.entry.TargetSHA256 {
			m.checkpointWriteMu.Unlock()
			return fmt.Errorf("checkpoint for %q changed while the cleanup guard was restored", item.entry.Role)
		}
		guard := selectedCheckpointWitnessGuard{
			role: item.entry.Role, sha256: hash, operationID: journal.ID,
			stopRequestID: journal.StopRequest.ID, activationID: activationID, modeGeneration: modeGeneration,
		}
		if previous, exists := m.checkpointGuards[item.entry.Path]; exists {
			if previous.role != guard.role || previous.operationID != guard.operationID ||
				previous.stopRequestID != guard.stopRequestID || previous.activationID != guard.activationID ||
				previous.modeGeneration != guard.modeGeneration ||
				(previous.sha256 != item.entry.SourceSHA256 && previous.sha256 != item.entry.TargetSHA256) {
				m.checkpointWriteMu.Unlock()
				return fmt.Errorf("checkpoint %q is guarded by a different cleanup operation", item.entry.Role)
			}
		}
		item.current = data
		item.isSource = hash == item.entry.SourceSHA256
		if m.checkpointGuards == nil {
			m.checkpointGuards = make(map[string]selectedCheckpointWitnessGuard)
		}
		m.checkpointGuards[item.entry.Path] = guard
	}
	m.checkpointWriteMu.Unlock()

	for _, item := range classified {
		if !item.isSource {
			continue
		}
		if err := fsutil.WriteAtomicFile(item.entry.Path, item.entry.TargetBytes, 0o600); err != nil {
			return fmt.Errorf("write planned empty checkpoint for %q: %w", item.entry.Role, err)
		}
	}
	for _, item := range classified {
		data, err := os.ReadFile(item.entry.Path)
		if err != nil {
			return fmt.Errorf("read back planned empty checkpoint for %q: %w", item.entry.Role, err)
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != item.entry.TargetSHA256 || !bytes.Equal(data, item.entry.TargetBytes) {
			return fmt.Errorf("read-back checkpoint for %q differs from the planned target", item.entry.Role)
		}
		if err := validateCleanupTargetBytes(item.entry, data); err != nil {
			return err
		}
	}
	m.checkpointWriteMu.Lock()
	defer m.checkpointWriteMu.Unlock()
	for _, item := range classified {
		data, err := os.ReadFile(item.entry.Path)
		if err != nil {
			return fmt.Errorf("recheck planned checkpoint for %q: %w", item.entry.Role, err)
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != item.entry.TargetSHA256 {
			return fmt.Errorf("checkpoint for %q changed before cleanup replay completed", item.entry.Role)
		}
	}
	for _, item := range classified {
		guard := m.checkpointGuards[item.entry.Path]
		guard.sha256 = item.entry.TargetSHA256
		m.checkpointGuards[item.entry.Path] = guard
	}
	return nil
}

func validateCleanupTargetBytes(entry BypassDrainCheckpointCleanupPlanEntry, data []byte) error {
	if !bytes.Equal(data, entry.TargetBytes) {
		return fmt.Errorf("checkpoint target bytes for %q differ from its journaled plan", entry.Role)
	}
	var checkpoint routing.SelectedRoutesCheckpoint
	if err := json.Unmarshal(data, &checkpoint); err != nil {
		return fmt.Errorf("decode checkpoint cleanup target for %q: %w", entry.Role, err)
	}
	if checkpoint.Role != entry.Role || checkpoint.RouteGeneration != entry.TargetRouteGeneration ||
		checkpoint.ActivationID != entry.ActivationID || checkpoint.ModeGeneration != entry.ModeGeneration ||
		checkpoint.Platform != routing.RuntimeCheckpointPlatform() || len(checkpoint.Entries) != 0 {
		return fmt.Errorf("checkpoint cleanup target for %q has unexpected contents", entry.Role)
	}
	return nil
}

func (m *SelectedRouteManager) verifyBypassDrainCheckpointCleanup(
	ctx context.Context,
	journal ProfileSwitchJournal,
	roles []string,
	activationID string,
	modeGeneration uint64,
) error {
	if journal.CheckpointCleanup == nil || journal.DrainReceipt == nil {
		return fmt.Errorf("checkpoint cleanup proof has no durable plan or drain receipt")
	}
	if err := validateProfileSwitchJournal(journal); err != nil {
		return err
	}
	if err := validateDisconnectAllDrainReceiptBinding(journal, journal.DrainReceipt.Hold.SourceRole, activationID, modeGeneration); err != nil {
		return err
	}
	orderedRoles := append([]string(nil), roles...)
	sort.Strings(orderedRoles)
	if len(orderedRoles) != len(journal.CheckpointCleanup.Entries) {
		return fmt.Errorf("checkpoint cleanup proof does not cover every managed role")
	}
	for i, entry := range journal.CheckpointCleanup.Entries {
		if entry.Role != orderedRoles[i] || entry.ActivationID != activationID || entry.ModeGeneration != modeGeneration {
			return fmt.Errorf("checkpoint cleanup proof binding differs for role %q", entry.Role)
		}
		path, err := m.checkpointPath(entry.Role)
		if err != nil {
			return err
		}
		if path != entry.Path {
			return fmt.Errorf("checkpoint cleanup proof path for %q differs from the active state directory", entry.Role)
		}
		guard, exists := m.checkpointGuards[path]
		if !exists || guard.role != entry.Role || guard.sha256 != entry.TargetSHA256 ||
			guard.operationID != journal.ID || guard.stopRequestID != journal.StopRequest.ID ||
			guard.activationID != activationID || guard.modeGeneration != modeGeneration {
			return fmt.Errorf("checkpoint %q is not protected by the completed cleanup plan", entry.Role)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read cleaned checkpoint for %q: %w", entry.Role, err)
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != entry.TargetSHA256 {
			return fmt.Errorf("cleaned checkpoint for %q differs from its planned target", entry.Role)
		}
		if err := validateCleanupTargetBytes(entry, data); err != nil {
			return err
		}
		if len(m.registry.Snapshot(entry.Role)) != 0 {
			return fmt.Errorf("selected-route registry still owns resources for %q", entry.Role)
		}
	}
	if err := m.ensureStartupAllOffCheckpointInventory(ctx, orderedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("verify the cleaned all-off checkpoint inventory: %w", err)
	}
	if err := m.verifyStartupAllOffBypassAbsence(ctx, orderedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("fresh selected-route absence proof after checkpoint cleanup: %w", err)
	}
	if err := m.verifyBypassHandoverDrained(ctx, bypassDrainReceiptHandover(*journal.DrainReceipt)); err != nil {
		return fmt.Errorf("fresh exact route absence proof after checkpoint cleanup: %w", err)
	}
	return nil
}

func (m *SelectedRouteManager) releaseBypassDrainCheckpointCleanupGuard(journal ProfileSwitchJournal) error {
	if journal.CheckpointCleanup == nil || journal.DrainReceipt == nil || journal.StopRequest == nil {
		return fmt.Errorf("checkpoint cleanup guard has no durable journal identity")
	}
	if err := validateProfileSwitchJournal(journal); err != nil {
		return err
	}
	m.checkpointWriteMu.Lock()
	defer m.checkpointWriteMu.Unlock()
	for _, entry := range journal.CheckpointCleanup.Entries {
		guard, exists := m.checkpointGuards[entry.Path]
		if !exists || guard.role != entry.Role || guard.sha256 != entry.TargetSHA256 ||
			guard.operationID != journal.ID || guard.stopRequestID != journal.StopRequest.ID ||
			guard.activationID != entry.ActivationID || guard.modeGeneration != entry.ModeGeneration {
			return fmt.Errorf("checkpoint %q is not protected by the completed cleanup plan", entry.Role)
		}
		data, err := os.ReadFile(entry.Path)
		if err != nil {
			return fmt.Errorf("read cleaned checkpoint for %q before releasing its guard: %w", entry.Role, err)
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != entry.TargetSHA256 || !bytes.Equal(data, entry.TargetBytes) {
			return fmt.Errorf("cleaned checkpoint for %q changed before guard release", entry.Role)
		}
	}
	for _, entry := range journal.CheckpointCleanup.Entries {
		delete(m.checkpointGuards, entry.Path)
	}
	return nil
}

func (m *Manager) completeStartupBypassDrainCheckpointCleanup(
	ctx context.Context,
	stateDir string,
	journal ProfileSwitchJournal,
	managedRoles []string,
	owner string,
	activationID string,
	modeGeneration uint64,
) error {
	if journal.Phase != ProfileSwitchCheckpointCleanupPending || journal.StopRequest == nil || journal.DrainReceipt == nil {
		return fmt.Errorf("startup checkpoint cleanup has no matching receipt-backed stop request")
	}
	if !journal.RolesReleased || !desiredStateAllOff(journal.TargetDesired) {
		return fmt.Errorf("startup checkpoint cleanup is not durably all-off")
	}
	if err := validateDisconnectAllDrainReceiptBinding(journal, owner, activationID, modeGeneration); err != nil {
		return fmt.Errorf("validate startup checkpoint cleanup receipt: %w", err)
	}
	if err := m.rebindStartupDrainReceiptTransition(journal, owner, activationID, modeGeneration); err != nil {
		return fmt.Errorf("restore the receipt-bound all-off transition: %w", err)
	}

	m.mu.Lock()
	store := m.desiredStore
	configDir := m.configDir
	startupCommitted := m.startupCommitted
	pending := m.pendingStopRequest
	effectiveMode := m.effectiveBypassModeLocked()
	var processErr error
	for name, role := range m.roles {
		if role == nil {
			processErr = fmt.Errorf("role %q disappeared during startup checkpoint cleanup", name)
			break
		}
		if role.enabled || role.process != nil || role.startInFlight || role.startPending || role.recoveryInFlight {
			processErr = fmt.Errorf("role %q is still enabled or has a live/in-flight process during startup checkpoint cleanup", name)
			break
		}
		if enabled, exists := journal.TargetDesired.Roles[name]; !exists || enabled {
			processErr = fmt.Errorf("startup checkpoint cleanup target does not durably disable role %q", name)
			break
		}
	}
	m.mu.Unlock()
	if processErr != nil {
		return processErr
	}
	if pending == nil || pending.ID != journal.StopRequest.ID || pending.SwitchID != journal.ID || pending.Intent != "all_off" {
		return fmt.Errorf("startup checkpoint cleanup lost its original pending stop request")
	}
	if effectiveMode != config.BypassDirect {
		return fmt.Errorf("startup checkpoint cleanup expects effective direct ownership, found %q", effectiveMode)
	}
	if store == nil {
		return fmt.Errorf("startup checkpoint cleanup has no durable desired-state reader")
	}
	persisted, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("read desired state before startup checkpoint cleanup: %w", err)
	}
	if !persistedDesiredStatesEqual(persisted, journal.TargetDesired) {
		return fmt.Errorf("startup checkpoint cleanup target differs from durable desired state")
	}
	if err := m.verifyRolesReleased(ctx, managedRoles); err != nil {
		return fmt.Errorf("fresh role-resource proof before startup checkpoint cleanup: %w", err)
	}
	if configDir == "" {
		return fmt.Errorf("startup checkpoint cleanup has no configuration directory")
	}
	profile := journal.ToProfile
	if profile == "" {
		profile = journal.FromProfile
	}
	if profile == "" {
		profile = "default"
	}
	defaults, err := config.ReadProfileDefaults(configDir)
	if err != nil {
		return fmt.Errorf("read profile defaults before startup checkpoint cleanup: %w", err)
	}
	expectedConfigured := defaults.Profiles[profile]
	if expectedConfigured == "" {
		expectedConfigured = config.BypassDirect
	}
	if journal.Schema >= ProfileSwitchJournalSchema && journal.ConfiguredDefault != expectedConfigured {
		return fmt.Errorf("startup checkpoint cleanup configured owner %q differs from saved profile preference %q", journal.ConfiguredDefault, expectedConfigured)
	}
	strictMode, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return fmt.Errorf("read configured bypass owner before startup checkpoint cleanup: %w", err)
	}
	if strictMode == "" {
		strictMode = config.BypassDirect
	}
	if strictMode != expectedConfigured {
		return fmt.Errorf("startup checkpoint cleanup expects configured owner %q, found %q", expectedConfigured, strictMode)
	}
	if m.selectedRoutes == nil {
		return fmt.Errorf("startup checkpoint cleanup has no selected-route proof reader")
	}
	if err := m.selectedRoutes.verifyBypassDrainCheckpointCleanup(ctx, journal, managedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("fresh route and checkpoint proof before startup cleanup: %w", err)
	}
	if err := m.RegenerateAndVerifyLeshyConfig(startupCommitted); err != nil {
		return fmt.Errorf("re-render Leshy config for receipt-backed all-off cleanup: %w", err)
	}
	if err := m.reloadLeshyForStartupAllOff(ctx); err != nil {
		return fmt.Errorf("reload Leshy for receipt-backed all-off cleanup: %w", err)
	}
	if err := m.selectedRoutes.verifyBypassDrainCheckpointCleanup(ctx, journal, managedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("fresh route and checkpoint proof after Leshy reload: %w", err)
	}
	if err := m.verifyRolesReleased(ctx, managedRoles); err != nil {
		return fmt.Errorf("fresh role-resource proof after Leshy reload: %w", err)
	}
	if interrupted := journal.StopRequest.InterruptedRoleUpdate; interrupted != nil {
		if err := m.proveInterruptedRoleUpdateStopped(ctx, journal); err != nil {
			return fmt.Errorf("prove the interrupted role update stopped before checkpoint journal removal: %w", err)
		}
	}
	expectedTransition := bypassTransition{
		Active: true, From: journal.DrainReceipt.Hold.SourceRole, To: config.BypassDirect,
		OperationID: journal.ID, ActivationID: activationID,
	}
	m.mu.Lock()
	currentTransition := m.bypassTransition
	m.mu.Unlock()
	if currentTransition != expectedTransition {
		return fmt.Errorf("the all-off transition changed after its receipt-authorized Leshy reload")
	}
	if err := RemoveProfileSwitchJournal(stateDir); err != nil {
		return fmt.Errorf("remove the completed receipt-backed checkpoint cleanup journal: %w", err)
	}
	if err := m.selectedRoutes.releaseBypassDrainReceiptHold(ctx, *journal.DrainReceipt); err != nil {
		return fmt.Errorf("release the completed all-off deny-only route hold: %w", err)
	}
	if err := m.selectedRoutes.releaseBypassDrainCheckpointCleanupGuard(journal); err != nil {
		return fmt.Errorf("release the completed checkpoint cleanup guard: %w", err)
	}
	m.finishBypassHandover(journal.DrainReceipt.Hold.SourceRole)
	if interrupted := journal.StopRequest.InterruptedRoleUpdate; interrupted != nil {
		if err := m.cleanupRoleConfigUpdateJournalIfProven(interrupted.ID); err != nil {
			return fmt.Errorf("clean the resolved interrupted role update: %w", err)
		}
	}
	m.mu.Lock()
	if m.pendingStopRequest == nil || m.pendingStopRequest.ID != journal.StopRequest.ID {
		m.mu.Unlock()
		return fmt.Errorf("pending stop request changed after checkpoint cleanup proof")
	}
	m.configuredBypassOwner = expectedConfigured
	m.bypassRecoveryOwners = nil
	m.startupBypassDrainOwner = ""
	m.clearBypassTransitionLocked()
	m.clearCompositionTransitionLocked(journal.ID)
	m.clearPendingStopRequestLocked()
	m.mu.Unlock()
	if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
		return fmt.Errorf("prove the committed desired/default policy after startup checkpoint cleanup: %w", err)
	}
	return nil
}
