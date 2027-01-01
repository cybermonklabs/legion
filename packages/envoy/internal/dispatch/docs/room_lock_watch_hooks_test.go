//go:build testhooks

package docs

import (
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheOwnerLockWatchSeesARoomCloseLockItsOwner(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Notes\n")
	service, _ := newTestServiceInstance(t, database)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room of %s: %v", artifactID, err)
	}
	want := store.TurnSighting{
		Database: database.Pool.Config().ConnConfig.Database,
		Opener:   "internal/dispatch/docs.(*roomLockWaits).tryUnderLock",
		What:     "locks issue:DOC-1 outside the queue",
	}
	var seen atomic.Bool
	storetest.SeeTurns(t, database, func(sighting store.TurnSighting) {
		t.Logf("the watch reported %+v", sighting)
		if sighting == want {
			seen.Store(true)
		}
	})
	if err := service.CloseDeletedRoom(ctx, artifactID); err != nil {
		t.Fatalf("lock the owner of %s to close its room: %v", artifactID, err)
	}
	if !seen.Load() {
		t.Errorf("the watch did not report %+v", want)
	}
}
