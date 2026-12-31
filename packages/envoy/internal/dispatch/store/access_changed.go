package store

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
)

const AccessChangedChannel = "dispatch_access_changed"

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
	wake  chan struct{}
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

// Wake returns the channel that holds a value once Invalidate has run since its one reader last
// received from it.
func (changes *AccessChanges) Wake() <-chan struct{} {
	changes.mu.Lock()
	defer changes.mu.Unlock()
	if changes.wake == nil {
		changes.wake = make(chan struct{}, 1)
	}
	return changes.wake
}

// Invalidate wakes holders of the old epoch without waiting for them to read.
func (changes *AccessChanges) Invalidate() {
	changes.mu.Lock()
	defer changes.mu.Unlock()
	select {
	case changes.wake <- struct{}{}:
	default:
	}
	if changes.epoch != nil {
		close(changes.epoch)
		changes.epoch = nil
	}
}
