//go:build testhooks

package docs

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOwnerLockWatchSeesARoomCloseLockItsOwner(t *testing.T) {
	t.Parallel()
	requireWatched(t, store.TurnSighting{
		Opener: "internal/dispatch/docs.(*roomReread).underLock",
		InTurn: true,
	}, func(ctx context.Context, service *Service, document string) error {
		if err := service.warmLiveDocument(ctx, document); err != nil {
			return err
		}
		return service.CloseDeletedRoom(ctx, document)
	})
}

func TestTheOwnerLockWatchSeesASeededVersionLockItsOwnerOutsideTheQueue(t *testing.T) {
	t.Parallel()
	requireWatched(t, store.TurnSighting{
		Opener: "internal/dispatch/docs.(*Service).SeedStoredVersionForTest",
		What:   "locks issue:DOC-1 outside the queue",
	}, func(ctx context.Context, service *Service, document string) error {
		_, err := service.SeedStoredVersionForTest(ctx, document, "# Seeded\n", nil, SeedUncounted)
		return err
	})
}

func requireWatched(t *testing.T, want store.TurnSighting, run func(ctx context.Context, service *Service, document string) error) {
	t.Helper()
	database := storetest.Open(t)
	document := createDocument(t, database, "# Notes\n")
	service, _ := newTestServiceInstance(t, database)
	want.Database = database.Pool.Config().ConnConfig.Database
	var seen atomic.Bool
	storetest.SeeTurns(t, database, func(sighting store.TurnSighting) {
		t.Logf("the watch reported %+v", sighting)
		if sighting == want {
			seen.Store(true)
		}
	})
	if err := run(testwait.Context(t), service, document); err != nil {
		t.Fatalf("lock the owner of %s: %v", document, err)
	}
	if !seen.Load() {
		t.Errorf("the watch did not report %+v", want)
	}
}
