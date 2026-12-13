package control

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/fsutil"
)

// 09G-W5.7: the transactional role edit.
//
// A stopped role changes configuration in place. A CONNECTED role must prove the
// new configuration on a live process: the edit replaces the TOML/secret, then
// the existing fail-closed recovery runs with the new forced reload step, and
// only a Ready replacement makes the edit succeed. Every failure restores the
// exact original bytes and, when that restore cannot be proven, keeps the
// policy authority quarantined instead of reporting a half-applied edit.

// roleConfigUpdateTimeout bounds one config application attempt. The rollback
// attempt gets its own window, so a slow first attempt cannot consume the
// budget that proves the old configuration came back.
const roleConfigUpdateTimeout = 30 * time.Second

// roleConfigUpdatePoll is how often the edit worker re-reads the product state
// while waiting for the replacement generation.
const roleConfigUpdatePoll = 100 * time.Millisecond

// roleConfigUpdateState is the single in-flight connected-role config
// replacement. There is never more than one: a second edit would have to reason
// about two generations of the same process.
type roleConfigUpdateState struct {
	Active    bool
	Role      string
	Token     uint64
	JournalID string
	Revoked   bool
	// SourceProcess pins background validation to the generation that the
	// transaction is replacing. RouteReady snapshots from that old process
	// must not start another validation while Apply owns the handoff.
	SourceProcess Process
	Cancel        context.CancelFunc
	Done          chan struct{}
}

// UpdateRole applies one explicit role patch.
func (m *Manager) UpdateRole(ctx context.Context, patch RolePatch) error {
	role := strings.TrimSpace(patch.Role)
	if role == "" {
		return fmt.Errorf("the role patch does not name a role")
	}
	if m.configDir == "" {
		return fmt.Errorf("the core has no configuration directory")
	}

	m.policyMu.Lock()
	if err := m.rejectSwitchLocked("editing a role configuration"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	if err := m.rejectPolicyMutationLocked("edit a role configuration", ""); err != nil {
		m.policyMu.Unlock()
		return err
	}
	// Preflight: every other policy transaction must be quiet, because this one
	// may replace the running process of the role it edits.
	m.mu.Lock()
	if err := m.rejectDuringCompositionTransitionLocked("editing a role configuration"); err != nil {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return err
	}
	if m.roleConfigUpdate.Active {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("another role configuration update is in progress")
	}
	if m.bypassTransition.Active {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("the global default route is changing; retry the edit afterwards")
	}
	r, ok := m.roles[role]
	if !ok {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("unknown role %q", role)
	}
	if r.removalPending {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("role %q is pending removal", role)
	}
	if r.validationInFlight || r.recoveryInFlight || r.startInFlight || m.recoveryRetryPending[role] {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("role %q is busy with a recovery transaction; retry the edit afterwards", role)
	}
	oldCfg := r.cfg
	connected := r.enabled || r.process != nil
	m.mu.Unlock()

	candidate, fieldErrors, err := applyRolePatch(oldCfg, patch)
	if err != nil {
		m.policyMu.Unlock()
		return &RolePatchError{FieldErrors: fieldErrors, Err: err}
	}

	// The exact original bytes are the rollback contract; capture them before
	// the first durable write.
	oldImage, err := snapshotPolicyFile(r.configPath)
	if err != nil {
		m.policyMu.Unlock()
		return err
	}
	secretUpdate, err := m.stageRoleSecretEditLocked(patch, oldCfg)
	if err != nil {
		m.policyMu.Unlock()
		return err
	}

	if !connected {
		err := m.applyStoppedRoleConfigLocked(ctx, r, oldCfg, candidate, oldImage, secretUpdate)
		m.policyMu.Unlock()
		return err
	}

	// A connected role commits the update token first: the subscription then
	// closes every UI mutation gate while the process is replaced.
	if ctx == nil {
		ctx = context.Background()
	}
	updateCtx, cancelUpdate := context.WithCancel(ctx)
	updateDone := make(chan struct{})
	m.mu.Lock()
	token, beginErr := m.beginRoleConfigUpdateLocked(role)
	if beginErr == nil {
		m.roleConfigUpdate.Cancel = cancelUpdate
		m.roleConfigUpdate.Done = updateDone
	}
	m.mu.Unlock()
	if beginErr != nil {
		cancelUpdate()
		close(updateDone)
		m.policyMu.Unlock()
		return beginErr
	}
	journalID, journalErr := m.prepareRoleConfigUpdateJournal(role, token, oldImage, candidate, secretUpdate)
	if journalErr != nil {
		cancelUpdate()
		close(updateDone)
		m.finishRoleConfigUpdate(token)
		m.policyMu.Unlock()
		return journalErr
	}
	m.mu.Lock()
	if m.roleConfigUpdate.Active && m.roleConfigUpdate.Token == token {
		m.roleConfigUpdate.JournalID = journalID
	}
	m.mu.Unlock()
	m.policyMu.Unlock()

	defer close(updateDone)
	defer cancelUpdate()
	return m.applyConnectedRoleConfig(updateCtx, role, oldCfg, candidate, oldImage, secretUpdate, token, journalID)
}

// RolePatchError carries the stable field keys of a rejected patch. It keeps the
// per-field detail the desktop form renders while still failing the command.
type RolePatchError struct {
	FieldErrors []rolePatchFieldError
	Err         error
}

func (e *RolePatchError) Error() string { return e.Err.Error() }
func (e *RolePatchError) Unwrap() error { return e.Err }

// roleSecretEdit is one staged OpenConnect secret replacement. The old image is
// kept so a rollback restores the exact previous credential instead of deleting
// a secret that existed before the edit.
type roleSecretEdit struct {
	path    string
	value   string
	existed bool
	old     []byte
	mode    uint32
}

// stageRoleSecretEditLocked prepares the secret replacement a patch asks for.
// Only OpenConnect carries a core-owned secret file.
func (m *Manager) stageRoleSecretEditLocked(patch RolePatch, oldCfg *config.Config) (*roleSecretEdit, error) {
	if patch.OpenConnect == nil || patch.OpenConnect.Secret == nil || *patch.OpenConnect.Secret == "" {
		return nil, nil
	}
	if oldCfg.Protocol != config.ProtocolOpenConnect {
		return nil, fmt.Errorf("role %q does not carry an OpenConnect secret", oldCfg.Name)
	}
	kind := config.SecretPassword
	if oldCfg.OpenConnect != nil && oldCfg.OpenConnect.TokenMode == "totp" {
		kind = config.SecretToken
	}
	path, err := config.RoleSecretPath(m.secretsDirPath(), oldCfg.Name, kind)
	if err != nil {
		return nil, err
	}
	edit := &roleSecretEdit{path: path, value: *patch.OpenConnect.Secret, mode: 0o600}
	snap, err := snapshotPolicyFile(path)
	if err != nil {
		return nil, err
	}
	edit.existed = snap.Existed
	if snap.Existed {
		edit.old = snap.Data
		edit.mode = uint32(snap.Mode)
	}
	return edit, nil
}

// applyRoleSecretEdit writes the staged secret (0600, durable) or restores the
// exact previous image.
func (m *Manager) writeRoleSecretEdit(edit *roleSecretEdit) error {
	if edit == nil {
		return nil
	}
	dir := filepath.Dir(edit.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the secret directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("tighten the secret directory: %w", err)
	}
	return fsutil.WriteAtomicFile(edit.path, []byte(edit.value), 0o600)
}

func (m *Manager) restoreRoleSecretEdit(edit *roleSecretEdit) error {
	if edit == nil {
		return nil
	}
	if !edit.existed {
		if err := fsutil.RemoveDurable(edit.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the staged secret %s: %w", edit.path, err)
		}
		return nil
	}
	return fsutil.WriteAtomicFile(edit.path, edit.old, os.FileMode(edit.mode))
}

// applyStoppedRoleConfigLocked commits an edit for a role that is not running.
// There is no process to prove, so the transaction is the durable write plus the
// generated-config reload; a failure restores every original byte.
func (m *Manager) applyStoppedRoleConfigLocked(
	ctx context.Context,
	r *role,
	oldCfg, candidate *config.Config,
	oldImage policyFileSnapshot,
	secretEdit *roleSecretEdit,
) error {
	if err := m.writeRoleSecretEdit(secretEdit); err != nil {
		return err
	}
	bindRoleSecretPath(candidate, secretEdit)
	if err := config.ReplaceTunnelConfig(r.configPath, candidate); err != nil {
		return errors.Join(err, restorePolicyFile(oldImage), m.restoreRoleSecretEdit(secretEdit))
	}
	m.mu.Lock()
	r.cfg = candidate
	m.bumpLocked()
	m.mu.Unlock()

	// Always regenerate and reload: a configuration change can move a zone,
	// address family or endpoint policy, and the stopped role is still part of
	// the generated router state.
	if err := m.regenerateLeshyConfigPolicyLocked(); err != nil {
		// An exact image restore, not a re-encode: the rollback contract is
		// byte-for-byte.
		restoreErr := restorePolicyFile(oldImage)
		m.mu.Lock()
		r.cfg = oldCfg
		m.bumpLocked()
		m.mu.Unlock()
		return errors.Join(err, restoreErr, m.restoreRoleSecretEdit(secretEdit))
	}
	if err := m.reloadLeshy(ctx); err != nil {
		// The router kept reading the NEW file but refused the reload: put the
		// original back and reload again so the running state matches disk.
		restoreErr := restorePolicyFile(oldImage)
		m.mu.Lock()
		r.cfg = oldCfg
		m.bumpLocked()
		m.mu.Unlock()
		restoreGenerated := m.regenerateLeshyConfigPolicyLocked()
		reloadErr := m.reloadLeshy(ctx)
		return errors.Join(err, restoreErr, m.restoreRoleSecretEdit(secretEdit), restoreGenerated, reloadErr)
	}
	return nil
}

// applyConnectedRoleConfig commits an edit for a running role and proves it on a
// replacement process. policyMu is NOT held here: the wait for a healthy
// replacement takes seconds.
func (m *Manager) applyConnectedRoleConfig(
	ctx context.Context,
	roleName string,
	oldCfg, candidate *config.Config,
	oldImage policyFileSnapshot,
	secretEdit *roleSecretEdit,
	token uint64,
	journalID string,
) error {
	committed := false
	defer func() {
		// Every early return must release the gate; only the unproved-rollback
		// path deliberately keeps it (it quarantines policy authority instead).
		if !committed {
			return
		}
	}()

	if err := m.writeRoleSecretEdit(secretEdit); err != nil {
		restoreErr := m.restoreRoleSecretEdit(secretEdit)
		phase := roleConfigUpdateRollbackProven
		if restoreErr != nil {
			phase = roleConfigUpdateRollbackUnknown
		}
		phaseErr := markRoleConfigUpdatePhase(m.stateDir, journalID, phase)
		if restoreErr == nil && phaseErr == nil {
			_ = m.cleanupRoleConfigUpdateJournalIfUnreferenced(journalID)
			m.finishRoleConfigUpdate(token)
		} else {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName,
				"role configuration update preparation could not be rolled back: "+errors.Join(restoreErr, phaseErr).Error())
			m.mu.Unlock()
		}
		return errors.Join(err, restoreErr, phaseErr)
	}
	bindRoleSecretPath(candidate, secretEdit)
	m.mu.Lock()
	configPath := m.roles[roleName].configPath
	m.mu.Unlock()
	if err := config.ReplaceTunnelConfig(configPath, candidate); err != nil {
		restoreConfigErr := restorePolicyFile(oldImage)
		restoreSecretErr := m.restoreRoleSecretEdit(secretEdit)
		rollbackErr := errors.Join(restoreConfigErr, restoreSecretErr)
		phase := roleConfigUpdateRollbackProven
		if rollbackErr != nil {
			phase = roleConfigUpdateRollbackUnknown
		}
		phaseErr := markRoleConfigUpdatePhase(m.stateDir, journalID, phase)
		if rollbackErr == nil && phaseErr == nil {
			_ = m.cleanupRoleConfigUpdateJournalIfUnreferenced(journalID)
			m.finishRoleConfigUpdate(token)
		} else {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName,
				"role configuration replacement rollback is unproved: "+errors.Join(rollbackErr, phaseErr).Error())
			m.mu.Unlock()
		}
		return errors.Join(err, rollbackErr, phaseErr)
	}

	m.mu.Lock()
	r, ok := m.roles[roleName]
	if !ok {
		m.mu.Unlock()
		restoreErr := errors.Join(restorePolicyFile(oldImage), m.restoreRoleSecretEdit(secretEdit))
		phase := roleConfigUpdateRollbackProven
		if restoreErr != nil {
			phase = roleConfigUpdateRollbackUnknown
		}
		phaseErr := markRoleConfigUpdatePhase(m.stateDir, journalID, phase)
		if restoreErr == nil && phaseErr == nil {
			_ = m.cleanupRoleConfigUpdateJournalIfUnreferenced(journalID)
			m.finishRoleConfigUpdate(token)
		} else {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName,
				"role configuration disappeared during an unproved update rollback: "+errors.Join(restoreErr, phaseErr).Error())
			m.mu.Unlock()
		}
		return errors.Join(fmt.Errorf("role %q disappeared during the edit", roleName), restoreErr, phaseErr)
	}
	r.cfg = candidate
	oldGeneration := uint64(0)
	if productRole, exists := m.product.Role(roleName); exists {
		oldGeneration = productRole.ToadGeneration
	}
	epoch := m.underlay.Epoch
	driver := m.recoveryDriver
	m.bumpLocked()
	m.mu.Unlock()
	if journalID != "" {
		if err := markRoleConfigUpdatePhase(m.stateDir, journalID, roleConfigUpdateCandidateWritten); err != nil {
			return m.rollbackRoleConfig(roleName, oldCfg, oldImage, secretEdit, token, oldGeneration, epoch, driver,
				fmt.Errorf("record the replacement role config phase: %w", err))
		}
	}

	if driver == nil {
		restoreErr := m.restoreRoleConfig(roleName, oldCfg, oldImage, secretEdit)
		phase := roleConfigUpdateRollbackProven
		if restoreErr != nil {
			phase = roleConfigUpdateRollbackUnknown
		}
		phaseErr := markRoleConfigUpdatePhase(m.stateDir, journalID, phase)
		if restoreErr == nil && phaseErr == nil {
			_ = m.cleanupRoleConfigUpdateJournalIfUnreferenced(journalID)
			m.finishRoleConfigUpdate(token)
		} else {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName,
				"role configuration update could not be verified and restored: "+errors.Join(restoreErr, phaseErr).Error())
			m.mu.Unlock()
		}
		return errors.Join(errors.New("no recovery driver is configured"), restoreErr, phaseErr)
	}

	// Prove the new configuration on a replacement process. A successful launch
	// answers ErrToadRestartPending; anything else is a failure to roll back.
	engine := core.Engine{
		Controller:            m.product,
		Driver:                driver,
		ManagedSelectedRoutes: m.managedSelected,
	}
	recoverErr := engine.RecoverAction(ctx, roleName, m.currentRoleOperation(roleName), epoch, core.ActionReloadConfig)
	if recoverErr != nil && !errors.Is(recoverErr, core.ErrToadRestartPending) {
		return m.rollbackRoleConfig(roleName, oldCfg, oldImage, secretEdit, token, oldGeneration, epoch, driver, recoverErr)
	}

	waitErr := m.waitForReconfiguredRole(ctx, roleName, token, oldGeneration, roleConfigUpdateTimeout, false)
	if waitErr != nil {
		return m.rollbackRoleConfig(roleName, oldCfg, oldImage, secretEdit, token,
			m.currentRoleGeneration(roleName), epoch, driver, waitErr)
	}

	m.mu.Lock()
	if !m.roleConfigUpdateTokenActiveLocked(roleName, token) {
		m.mu.Unlock()
		return m.rollbackRoleConfig(roleName, oldCfg, oldImage, secretEdit, token,
			m.currentRoleGeneration(roleName), epoch, driver,
			fmt.Errorf("the role configuration update token was superseded"))
	}
	if !m.roleConfigUpdateCurrentLocked(roleName, token) {
		m.mu.Unlock()
		return m.rollbackRoleConfig(roleName, oldCfg, oldImage, secretEdit, token,
			m.currentRoleGeneration(roleName), epoch, driver,
			fmt.Errorf("the role configuration update was revoked by DisconnectAll"))
	}
	if journalID != "" {
		if err := markRoleConfigUpdatePhase(m.stateDir, journalID, roleConfigUpdateCommitted); err != nil {
			m.mu.Unlock()
			return m.rollbackRoleConfig(roleName, oldCfg, oldImage, secretEdit, token,
				m.currentRoleGeneration(roleName), epoch, driver,
				fmt.Errorf("record the committed role config phase: %w", err))
		}
		if err := m.cleanupRoleConfigUpdateJournalIfUnreferenced(journalID); err != nil {
			m.roleConfigUpdate.Revoked = true
			m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName,
				"the committed role configuration update journal could not be cleaned: "+err.Error())
			m.mu.Unlock()
			return fmt.Errorf("role configuration committed but its recovery journal remains: %w", err)
		}
	}
	m.finishRoleConfigUpdateLocked(roleName, token)
	m.bumpLocked()
	m.mu.Unlock()
	committed = true
	return nil
}

// waitForReconfiguredRole waits for a replacement generation that is genuinely
// Ready — a launched process is not a working connection.
func (m *Manager) waitForReconfiguredRole(ctx context.Context, roleName string, token, oldGeneration uint64, timeout time.Duration, allowRevoked bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(timeout)
	for {
		m.mu.Lock()
		if !m.roleConfigUpdateTokenActiveLocked(roleName, token) ||
			(!allowRevoked && !m.roleConfigUpdateCurrentLocked(roleName, token)) {
			m.mu.Unlock()
			return fmt.Errorf("the role configuration update token was superseded")
		}
		productRole, exists := m.product.Role(roleName)
		m.mu.Unlock()
		if exists && productRole.ToadGeneration != 0 && productRole.ToadGeneration != oldGeneration &&
			productRole.Desired && productRole.State == core.RoleReady && productRole.Validation.Healthy {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the new configuration did not reach Ready within %s", timeout)
		}
		timer := time.NewTimer(roleConfigUpdatePoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// rollbackRoleConfig restores the exact old configuration and proves it on
// another replacement process. An unproved rollback keeps the update gate and
// quarantines policy authority: the role is then fail-closed, never silently on
// an unknown configuration.
func (m *Manager) rollbackRoleConfig(
	roleName string,
	oldCfg *config.Config,
	oldImage policyFileSnapshot,
	secretEdit *roleSecretEdit,
	token, failedGeneration, epoch uint64,
	driver core.RecoveryDriver,
	cause error,
) error {
	var phaseErr error
	m.mu.Lock()
	stateDir := m.stateDir
	journalID := ""
	if m.roleConfigUpdate.Active && m.roleConfigUpdate.Token == token {
		journalID = m.roleConfigUpdate.JournalID
	}
	m.mu.Unlock()
	if journalID != "" {
		phaseErr = markRoleConfigUpdatePhase(stateDir, journalID, roleConfigUpdateRollbackUnknown)
	}
	if err := m.restoreRoleConfig(roleName, oldCfg, oldImage, secretEdit); err != nil {
		m.mu.Lock()
		m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName, "role configuration rollback is unproved: "+err.Error())
		m.mu.Unlock()
		return errors.Join(cause, phaseErr, err)
	}
	if phaseErr != nil {
		m.mu.Lock()
		m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName, "role configuration rollback journal is unproved: "+phaseErr.Error())
		m.mu.Unlock()
		return errors.Join(cause, phaseErr)
	}
	engine := core.Engine{
		Controller:            m.product,
		Driver:                driver,
		ManagedSelectedRoutes: m.managedSelected,
	}
	recoverErr := engine.RecoverAction(context.Background(), roleName, m.currentRoleOperation(roleName), epoch, core.ActionReloadConfig)
	if recoverErr != nil && !errors.Is(recoverErr, core.ErrToadRestartPending) {
		m.mu.Lock()
		m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName, "role configuration rollback is unproved: "+recoverErr.Error())
		m.mu.Unlock()
		return errors.Join(cause, recoverErr)
	}
	rollbackCtx, cancel := context.WithTimeout(context.Background(), roleConfigUpdateTimeout)
	defer cancel()
	if waitErr := m.waitForReconfiguredRole(rollbackCtx, roleName, token, failedGeneration, roleConfigUpdateTimeout, true); waitErr != nil {
		m.mu.Lock()
		m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName, "role configuration rollback is unproved: "+waitErr.Error())
		m.mu.Unlock()
		return errors.Join(cause, waitErr)
	}
	if journalID != "" {
		if err := markRoleConfigUpdatePhase(stateDir, journalID, roleConfigUpdateRollbackProven); err != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName, "role configuration rollback proof could not be persisted: "+err.Error())
			m.mu.Unlock()
			return errors.Join(cause, err)
		}
		if err := m.cleanupRoleConfigUpdateJournalIfUnreferenced(journalID); err != nil {
			m.mu.Lock()
			m.quarantinePolicyAuthorityLocked(policyAuthorityRoleConfiguration, roleName, "role configuration rollback journal could not be cleaned: "+err.Error())
			m.mu.Unlock()
			return errors.Join(cause, err)
		}
	}
	m.mu.Lock()
	m.finishRoleConfigUpdateLocked(roleName, token)
	m.bumpLocked()
	m.mu.Unlock()
	return cause
}

// restoreRoleConfig puts the exact original TOML and secret back.
func (m *Manager) restoreRoleConfig(
	roleName string,
	oldCfg *config.Config,
	oldImage policyFileSnapshot,
	secretEdit *roleSecretEdit,
) error {
	m.mu.Lock()
	r, ok := m.roles[roleName]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("role %q disappeared during the rollback", roleName)
	}
	var errs []error
	// The rollback restores the EXACT original bytes and mode. Re-encoding the
	// parsed configuration would normalize comments, ordering and formatting —
	// a rollback must be byte-for-byte, not "equivalent TOML".
	if err := restorePolicyFile(oldImage); err != nil {
		errs = append(errs, err)
	}
	if err := m.restoreRoleSecretEdit(secretEdit); err != nil {
		errs = append(errs, err)
	}
	m.mu.Lock()
	r.cfg = oldCfg
	m.bumpLocked()
	m.mu.Unlock()
	return errors.Join(errs...)
}

// beginRoleConfigUpdateLocked claims the single global config-update slot
// (09G-W5.7). Callers hold m.mu.
func (m *Manager) beginRoleConfigUpdateLocked(role string) (uint64, error) {
	if m.roleConfigUpdate.Active {
		return 0, fmt.Errorf("another role configuration update is in progress")
	}
	current, exists := m.roles[role]
	if !exists {
		return 0, fmt.Errorf("unknown role %q", role)
	}
	if current.validationInFlight || current.recoveryInFlight || current.startInFlight ||
		current.recoveryReservation != nil || m.recoveryRetryPending[role] {
		return 0, fmt.Errorf("role %q is busy with a recovery transaction; retry the edit afterwards", role)
	}
	m.roleConfigUpdateSeq++
	m.roleConfigUpdate = roleConfigUpdateState{
		Active:        true,
		Role:          role,
		Token:         m.roleConfigUpdateSeq,
		SourceProcess: current.process,
	}
	m.bumpLocked()
	return m.roleConfigUpdate.Token, nil
}

// roleConfigUpdateCurrentLocked reports whether token still owns the slot.
func (m *Manager) roleConfigUpdateCurrentLocked(role string, token uint64) bool {
	return m.roleConfigUpdateTokenActiveLocked(role, token) && !m.roleConfigUpdate.Revoked
}

func (m *Manager) roleConfigUpdateTokenActiveLocked(role string, token uint64) bool {
	return m.roleConfigUpdate.Active && m.roleConfigUpdate.Role == role && m.roleConfigUpdate.Token == token
}

// finishRoleConfigUpdateLocked clears the slot when token owns it.
func (m *Manager) finishRoleConfigUpdateLocked(role string, token uint64) {
	if !m.roleConfigUpdateTokenActiveLocked(role, token) {
		return
	}
	m.roleConfigUpdate = roleConfigUpdateState{}
}

// finishRoleConfigUpdate clears the slot from outside m.mu.
func (m *Manager) finishRoleConfigUpdate(token uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.roleConfigUpdate.Active && m.roleConfigUpdate.Token == token {
		m.roleConfigUpdate = roleConfigUpdateState{}
		m.bumpLocked()
	}
}

// currentRoleOperation returns the role's operation token for a recovery run.
func (m *Manager) currentRoleOperation(roleName string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.roles[roleName]; ok {
		return r.operation
	}
	return 0
}

// currentRoleGeneration returns the role's current product generation.
func (m *Manager) currentRoleGeneration(roleName string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if productRole, ok := m.product.Role(roleName); ok {
		return productRole.ToadGeneration
	}
	return 0
}

// rejectRoleConfigUpdateLocked is the gate every other policy mutation calls
// while a connected-role edit is replacing a process.
func (m *Manager) rejectRoleConfigUpdateLocked(action string) error {
	m.mu.Lock()
	active, role := m.roleConfigUpdate.Active, m.roleConfigUpdate.Role
	m.mu.Unlock()
	if !active {
		return nil
	}
	return fmt.Errorf("%s is not available while role %q is being reconfigured", action, role)
}

// rejectConfigUpdateLocked is rejectRoleConfigUpdateLocked for callers that
// already hold policyMu and therefore must not take it again.
func (m *Manager) rejectConfigUpdateLocked(action string) error {
	return m.rejectRoleConfigUpdateLocked(action)
}

// bindRoleSecretPath points the candidate configuration at the core-owned secret
// file it just received (09G-W5.7). The TOML carries the PATH only; the value
// never enters the configuration, the snapshot or a log line.
func bindRoleSecretPath(candidate *config.Config, edit *roleSecretEdit) {
	if candidate == nil || edit == nil || candidate.OpenConnect == nil {
		return
	}
	if strings.HasSuffix(edit.path, ".token") {
		candidate.OpenConnect.TokenSecretFile = edit.path
		return
	}
	candidate.OpenConnect.PasswordFile = edit.path
}
