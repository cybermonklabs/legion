//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALedgersFailedRoomsAreAwaitedOutsideTheTransaction(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	other := createDocument(t, service.store, "other")
	ctx := testwait.Context(t)
	held, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	service.beforeFailedEviction = func(name string) {
		if name == other {
			close(held)
			<-release
		}
	}

	attemptCtx, attempt := store.WithAttempt(ctx)
	tx, err := service.store.Pool.Begin(attemptCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(attemptCtx, tx)
	defer ledger.Discard()
	// A flush left the room's cursor ahead of durable history even without a live write of its own.
	ledger.flushes = []*RoomFlush{
		{room: room, versions: []persistence.Version{1}},
		{room: room, versions: []persistence.Version{2}},
		{room: other, versions: []persistence.Version{1}},
	}
	ledger.fail(errors.New("commit refused"))
	waits := attempt.Waits()
	if len(waits) != 2 {
		t.Fatalf("the attempt has %d waits for two failed rooms", len(waits))
	}
	testwait.Receive(t, "the second room's eviction to be held", held)
	if err := waits[1](joined); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("a wait on a joined transaction returned %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	ledger.Discard()
	if err := waits[0](ctx); err != nil {
		t.Fatalf("first room did not recover: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	if err := waits[1](short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the held room returned %v at the deadline", err)
	}
	if got := attempt.RoomRecoveries(); got[0].RecoveredAt == nil || got[1].RecoveredAt != nil {
		t.Fatalf("one of two rooms recovered: %+v", got)
	}
	letGo()
	if err := waits[1](ctx); err != nil {
		t.Fatalf("second room did not recover once released: %v", err)
	}
	got := attempt.RoomRecoveries()
	if !slices.Equal([]string{got[0].ArtifactID, got[1].ArtifactID}, []string{room, other}) ||
		got[0].Generation == got[1].Generation || got[0].Generation == 0 || got[1].Generation == 0 ||
		got[1].RecoveredAt == nil || got[1].RecoveredAt.Before(got[1].FailedAt) {
		t.Fatalf("room generations and recovery times: %+v", got)
	}

	t.Run("eviction completed with a close error", func(t *testing.T) {
		cause, closeErr := errors.New("second commit refused"), errors.New("could not close")
		state := service.lockState(room)
		state.failed = cause
		done := make(chan struct{})
		failure := &failedRoomRecovery{room: store.RoomRecovery{ArtifactID: room}, done: done}
		service.unlockState(room, state)
		if err := service.forgetEvicted(room, state, closeErr); !errors.Is(err, closeErr) {
			t.Fatalf("failed eviction: %v", err)
		}
		close(done)
		if _, err := service.waitForFailedRoom(ctx, failure); !errors.Is(err, cause) {
			t.Fatalf("wait accepted a still-failed room: %v", err)
		}
		if err := service.forgetEvicted(room, state, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := service.waitForFailedRoom(ctx, failure); err != nil {
			t.Fatalf("later successful eviction did not recover the room: %v", err)
		}
	})
}
