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

type AccessChanges struct {
	mu    sync.Mutex
	epoch chan struct{}
}

func (changes *AccessChanges) Epoch() <-chan struct{} {
	changes.mu.Lock()
	defer changes.mu.Unlock()
	if changes.epoch == nil {
		changes.epoch = make(chan struct{})
	}
	return changes.epoch
}

func (changes *AccessChanges) Invalidate() {
	changes.mu.Lock()
	defer changes.mu.Unlock()
	if changes.epoch != nil {
		close(changes.epoch)
		changes.epoch = nil
	}
}
