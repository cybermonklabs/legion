//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func within[T any](t *testing.T, what string, read func() (T, bool)) T {
	t.Helper()
	var last T
	held := false
	defer func() {
		if !held {
			t.Logf("%s: last read: %+v", what, last)
		}
	}()
	testwait.Eventually(t, what, func() bool {
		var ok bool
		last, ok = read()
		return ok
	})
	held = true
	return last
}

func (r *storeHoldRig) storeHoldsDeletionOf(client crdt.ClientID) (bool, error) {
	rows, err := r.database.Pool.Query(context.Background(),
		`select update from doc_updates where artifact_id = $1 order by version`, r.artifactID)
	if err != nil {
		return false, err
	}
	updates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]byte, error) {
		var update []byte
		return update, row.Scan(&update)
	})
	if err != nil {
		return false, err
	}
	for _, update := range updates {
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			return false, err
		}
		if slices.Contains(ids.Deletes.Clients(), client) {
			return true, nil
		}
	}
	return false, nil
}

func (r *storeHoldRig) awaitParkedTaken(t *testing.T, entries uint64) {
	t.Helper()
	within(t, fmt.Sprintf("the room's appender to take %d entries of parked bytes and hold them", entries), func() (string, bool) {
		queued := 0
		if state := r.service.lockExistingState(r.artifactID); state != nil {
			queued = len(state.parked)
			r.service.unlockState(r.artifactID, state)
		}
		instance := r.service.liveInstance(r.artifactID)
		if instance == nil {
			return "the room holds no instance", false
		}
		instance.unstoredMu.Lock()
		taken, stored := instance.delivery.parkedQueued, instance.delivery.parkedStored
		instance.unstoredMu.Unlock()
		return fmt.Sprintf("%d waiting in the room's queue, %d queued by the instance, %d stored", queued, taken, stored),
			queued == 0 && taken >= entries && stored == 0
	})
}
