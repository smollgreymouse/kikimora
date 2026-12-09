package core

import (
	"context"
	"errors"

	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
)

// ErrUnderlayChanged marks a recovery attempt whose prepared endpoint policy
// no longer matches the current physical underlay. The role stays recoverable
// and the manager replays the attempt against the latest material snapshot.
var ErrUnderlayChanged = errors.New("underlay changed during recovery")

type recoveryAttemptUnderlayKey struct{}

// WithRecoveryAttemptUnderlay pins the underlay snapshot shared by endpoint
// reconciliation and transport startup for one recovery attempt.
func WithRecoveryAttemptUnderlay(ctx context.Context, underlay netstate.Snapshot) context.Context {
	return context.WithValue(ctx, recoveryAttemptUnderlayKey{}, underlay)
}

// RecoveryAttemptUnderlay returns the snapshot pinned to the current recovery
// attempt, if the caller is running inside Engine recovery.
func RecoveryAttemptUnderlay(ctx context.Context) (netstate.Snapshot, bool) {
	underlay, ok := ctx.Value(recoveryAttemptUnderlayKey{}).(netstate.Snapshot)
	return underlay, ok
}
