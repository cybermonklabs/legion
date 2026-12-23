package store

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
)

// AccessChangedChannel is notified in the same transaction as an access change, so
// every listening Dispatch process invalidates its readers after the write commits.
// The notification carries no viewer data.
const AccessChangedChannel = "dispatch_access_changed"

// AnnounceAccessChange notifies AccessChangedChannel in tx, which Postgres delivers if tx commits.
func AnnounceAccessChange(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, AccessChangedChannel); err != nil {
		return fmt.Errorf("announce the access change: %w", err)
	}
	return nil
}

// AccessChanges invalidates every reader of an access epoch with one notification.
// It holds no reader or socket references.
type AccessChanges struct {
	mu    sync.Mutex
	epoch chan struct{}
}

// Epoch returns a channel that closes when the current access snapshot expires.
func (changes *AccessChanges) Epoch() <-chan struct{} {
	changes.mu.Lock()
	defer changes.mu.Unlock()
	if changes.epoch == nil {
		changes.epoch = make(chan struct{})
	}
	return changes.epoch
}

// Invalidate wakes holders of the old epoch without waiting for them to read.
func (changes *AccessChanges) Invalidate() {
	changes.mu.Lock()
	defer changes.mu.Unlock()
	if changes.epoch != nil {
		close(changes.epoch)
		changes.epoch = nil
	}
}
