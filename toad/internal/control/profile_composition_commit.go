package control

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

// markProfileCompositionCommitted writes the durable linearization point. If
// the write reports an error, a directory sync and read-back resolve whether
// the same transaction is still prepared or has durably committed.
func (m *Manager) resolveProfileCompositionCommit() (config.ProfileCompositionUndoPhase, error) {
	mark := config.MarkProfileCompositionCommitted
	if m.profileCompositionCommitHook != nil {
		mark = m.profileCompositionCommitHook
	}
	if err := mark(m.stateDir); err == nil {
		return config.ProfileUndoCommitted, nil
	} else {
		phase, confirmErr := config.ConfirmProfileCompositionUndoPhase(m.stateDir)
		if confirmErr != nil {
			return "", fmt.Errorf("mark the profile composition committed: %w", errors.Join(err, confirmErr))
		}
		if phase == config.ProfileUndoCommitted {
			Debugf("profile composition commit marker was confirmed after write error: %v", err)
			return phase, nil
		}
		return phase, fmt.Errorf("mark the profile composition committed; durable phase remains %q: %w", phase, err)
	}
}

// markProfileCompositionCommitted preserves the simple error-only form for
// lifecycle callers. Transaction owners that must resolve the phase use
// resolveProfileCompositionCommit and publish only after it confirms commit.
func (m *Manager) markProfileCompositionCommitted() error {
	phase, err := m.resolveProfileCompositionCommit()
	if err != nil {
		return err
	}
	if phase != config.ProfileUndoCommitted {
		return fmt.Errorf("profile composition commit stopped at phase %q", phase)
	}
	return nil
}

// commitProfileComposition resolves the journal phase and rolls back only when
// the durable outcome is still prepared. An unresolved outcome leaves the
// exact transaction artifacts for startup recovery and closes policy authority.
func (m *Manager) commitProfileComposition(tx *config.ProfileCompositionTxn, undoActive bool, ctx context.Context, previousDesired PersistedDesiredState, desiredWriteAttempted bool) error {
	if !undoActive {
		return nil
	}
	phase, err := m.resolveProfileCompositionCommit()
	if err == nil && phase == config.ProfileUndoCommitted {
		return nil
	}
	if phase == config.ProfileUndoPrepared {
		return m.failProfileCompositionTransaction(ctx, tx, undoActive, previousDesired, desiredWriteAttempted, err)
	}
	if err == nil {
		err = fmt.Errorf("profile composition commit has unsupported durable phase %q", phase)
	}
	m.mu.Lock()
	m.profileCompositionNeedsRestart = true
	m.quarantinePolicyAuthorityLocked(policyAuthorityProfileComposition, "composition", "profile composition commit outcome is unproved: "+err.Error())
	m.mu.Unlock()
	return err
}

// cleanupProfileCompositionJournal is retryable after commit. Failure cannot
// change the already committed API result; startup removes the committed record.
func (m *Manager) cleanupProfileCompositionJournal() {
	remove := config.RemoveProfileCompositionUndo
	if m.profileCompositionCleanupHook != nil {
		remove = m.profileCompositionCleanupHook
	}
	if err := remove(m.stateDir); err != nil {
		Debugf("remove committed profile composition journal; startup will retry: %v", err)
	}
}

func (m *Manager) desiredStoreCoveredByJournal(undoActive bool) bool {
	if !undoActive {
		return false
	}
	expected := filepath.Clean(filepath.Join(m.stateDir, "desired.json"))
	m.mu.Lock()
	store := m.desiredStore
	m.mu.Unlock()
	switch desired := store.(type) {
	case FileDesiredStateStore:
		return filepath.Clean(desired.Path) == expected
	case *FileDesiredStateStore:
		return desired != nil && filepath.Clean(desired.Path) == expected
	default:
		return false
	}
}

func (m *Manager) persistProfileDesiredCandidate(ctx context.Context, desired PersistedDesiredState) (bool, error) {
	m.mu.Lock()
	store := m.desiredStore
	m.mu.Unlock()
	if store == nil {
		return false, nil
	}
	return true, store.Save(ctx, desired)
}

func (m *Manager) publishActiveProfileIntentLocked(ctx context.Context, want map[string]bool, desiredPersisted bool) profileSettlement {
	changed := make([]string, 0, len(want))
	for roleName, r := range m.roles {
		wanted := want[roleName]
		if r.enabled == wanted {
			continue
		}
		previousEnabled := r.enabled
		if r.enabled {
			r.operation++
		}
		r.enabled = wanted
		snapshotPresent := m.desiredRenderSnapshot != nil
		snapshotProfile := ""
		snapshotDesired := false
		if snapshotPresent {
			snapshotProfile = m.desiredRenderSnapshot.ActiveProfile
			snapshotDesired = m.desiredRenderSnapshot.Roles[roleName]
		}
		recoveryTrace("desired-intent-source source=profile-composition role=%q previous_manager_enabled=%t desired=%t manager_enabled_after=%t operation=%d active_profile=%q desired_persisted=%t desired_state_status=%q profile_switch_epoch=%d composition_active=%t composition_kind=%q composition_id=%q composition_intent=%q composition_from=%q composition_to=%q mode_generation=%d render_snapshot_present=%t render_snapshot_profile=%q render_snapshot_desired=%t", roleName, previousEnabled, wanted, r.enabled, r.operation, m.activeProfile, desiredPersisted, m.desiredStateStatus, m.profileSwitchEpoch, m.compositionTransition.Active, m.compositionTransition.Kind, m.compositionTransition.ID, m.compositionTransition.Intent, m.compositionTransition.From, m.compositionTransition.To, m.modeGeneration, snapshotPresent, snapshotProfile, snapshotDesired)
		_ = m.product.SetRoleDesired(ctx, roleName, wanted)
		changed = append(changed, roleName)
	}
	sort.Strings(changed)
	if desiredPersisted {
		m.desiredStateStatus = "persisted"
	}
	m.profileSwitchEpoch++
	return profileSettlement{epoch: m.profileSwitchEpoch, changed: changed, want: want}
}
