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

// Held reports whether anyone has asked for the current access snapshot.
func (changes *AccessChanges) Held() bool {
	changes.mu.Lock()
	defer changes.mu.Unlock()
	return changes.epoch != nil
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
