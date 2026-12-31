//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestARoomThatAWriteFailedHoldsTheNextAttemptUntilItIsBack(t *testing.T) {
	t.Parallel()
	for _, place := range []struct {
		name  string
		under func(context.Context) context.Context
		holds bool
	}{
		{"by the attempt itself", func(ctx context.Context) context.Context { return ctx }, true},
		{"beside the attempt", store.AsideFromRequest, true},
		{"by work that outlives the attempt", store.WithoutAttempt, false},
	} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			service, room := newTestService(t)
			evicting, release := make(chan struct{}), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			defer letGo()
			service.beforeFailedEviction = func(string) {
				close(evicting)
				<-release
			}
			waiting := testwait.Context(t)
			attemptCtx, attempt := store.WithAttempt(waiting)
			ctx := place.under(attemptCtx)
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			_, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			ledger.flushes = []*RoomFlush{
				{room: room, versions: []persistence.Version{1}},
				{room: room, versions: []persistence.Version{2}},
			}
			ledger.fail(errors.New("the test's commit was refused"))
			testwait.Receive(t, "the failed room's eviction to begin", evicting)

			rooms := attempt.Rooms()
			if !place.holds {
				if len(rooms) != 0 {
					t.Fatalf("the next attempt waits for %+v, want no wait", rooms)
				}
				return
			}
			if len(rooms) != 1 || rooms[0].ArtifactID != room || rooms[0].FailedAt.IsZero() || rooms[0].RecoveredAt != nil {
				t.Fatalf("the next attempt waits for %+v, want the one failed room %s", rooms, room)
			}
			short, cancel := context.WithTimeout(waiting, 20*time.Millisecond)
			defer cancel()
			if err := attempt.RoomsRecovered(short); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the wait for a room that is not back yet ended with %v, want its deadline", err)
			}
			letGo()
			if err := attempt.RoomsRecovered(waiting); err != nil {
				t.Fatalf("the wait for the room once it was let go: %v", err)
			}
			if back := attempt.Rooms()[0]; back.RecoveredAt == nil || back.RecoveredAt.Before(back.FailedAt) {
				t.Fatalf("the room failed at %v and came back at %v", back.FailedAt, back.RecoveredAt)
			}
		})
	}
}

func TestARoomThatFailsToLoadOrToCatchUpHoldsTheNextAttempt(t *testing.T) {
	t.Parallel()
	broken := newProofHistory(t, 101).write("A paragraph that its stored row cuts short.\n")[:8]
	storeBroken := func(t *testing.T, database *store.Store, room string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `insert into doc_updates (artifact_id, version, update, content_changed)
			select $1::uuid, coalesce(max(version), 0) + 1, $2, true from doc_updates where artifact_id = $1::uuid`, room, broken); err != nil {
			t.Fatalf("store the broken row: %v", err)
		}
	}
	for _, place := range []struct {
		name string
		fail func(context.Context, *testing.T) string
	}{
		{"a settlement that loads a cold room", func(ctx context.Context, t *testing.T) string {
			service, room := newTestService(t)
			storeBroken(t, service.store, room)
			if _, err := service.store.Pool.Exec(t.Context(), `insert into doc_settlements_pending (artifact_id) values ($1::uuid) on conflict do nothing`, room); err != nil {
				t.Fatal(err)
			}
			if err := service.SettleIssueDocuments(poolguard.WithTransactionTracking(ctx), "DOC-1"); err == nil {
				t.Fatal("the document with a broken row settled")
			}
			return room
		}},
		{"a catch-up of a resident room", func(ctx context.Context, t *testing.T) string {
			pair := newProcessPair(t)
			if err := pair.taskA.warmLiveDocument(t.Context(), pair.artifactID); err != nil {
				t.Fatal(err)
			}
			live := pair.taskA.srv.GetDoc(pair.artifactID)
			storeBroken(t, pair.database, pair.artifactID)
			if _, err := pair.taskA.catchUpRoom(ctx, pair.database.Pool, pair.artifactID, live); err == nil {
				t.Fatal("the room caught up with a broken row")
			}
			return pair.artifactID
		}},
		{"the guarded part of a loaded room", func(ctx context.Context, t *testing.T) string {
			service, room := newTestService(t)
			service.beginRoomLoad(store.RoomAttemptFrom(ctx), room).read(guardedLoadResult{guarded: broken}, admissionRendering{})
			service.onRoomReady(room, crdt.New())
			return room
		}},
	} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			ctx, attempt := store.WithAttempt(testwait.Context(t))
			room := place.fail(store.AsideFromRequest(ctx), t)
			if rooms := attempt.Rooms(); !slices.ContainsFunc(rooms, func(failed store.RoomRecovery) bool { return failed.ArtifactID == room }) {
				t.Errorf("the next attempt waits for %+v, want the failed room %s", rooms, room)
			}
		})
	}
}
