//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestARoomThatAWriteFailedHoldsTheNextAttemptUntilItIsBack(t *testing.T) {
	t.Parallel()
	itself := func(ctx context.Context) context.Context { return ctx }
	for _, place := range []struct {
		name     string
		under    func(context.Context) context.Context
		replaced bool
		holds    bool
	}{
		{name: "by the attempt itself", under: itself, holds: true},
		{name: "by the attempt itself, in a room that has another state since", under: itself, replaced: true, holds: true},
		{name: "beside the attempt", under: store.AsideFromRequest, holds: true},
		{name: "by work that outlives the attempt", under: store.WithoutAttempt},
	} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			service, room := newTestService(t)
			service.settle = time.Hour
			if err := service.warmLiveDocument(t.Context(), room); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			state := service.lockState(room)
			service.unlockState(room, state)
			if place.replaced {
				state = &roomState{released: true}
			}
			evicting, letGo := holdFailedEviction(t, service, room)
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
				{room: room, state: state, versions: []persistence.Version{1}},
				{room: room, state: state, versions: []persistence.Version{2}},
			}
			if err := ledger.commitConsuming(ctx, func(context.Context) error { return errors.New("the test's commit was refused") }); err == nil {
				t.Fatal("the test's refused commit answered no error")
			}
			testwait.Receive(t, "the failed room's eviction to begin", evicting)

			if !place.holds {
				if rooms := attempt.Rooms(); len(rooms) != 0 {
					t.Fatalf("the next attempt waits for %+v, want no wait", rooms)
				}
				return
			}
			requireHeldUntilBack(waiting, t, attempt, room, letGo)
		})
	}
}

func requireHeldUntilBack(ctx context.Context, t *testing.T, attempt *store.Attempt, room string, letGo func()) {
	t.Helper()
	rooms := attempt.Rooms()
	if len(rooms) != 1 || rooms[0].ArtifactID != room || rooms[0].FailedAt.IsZero() || rooms[0].RecoveredAt != nil {
		t.Fatalf("the next attempt waits for %+v, want the one failed room %s", rooms, room)
	}
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := attempt.RoomsRecovered(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the wait for a room that is not back yet ended with %v, want its deadline", err)
	}
	letGo()
	if err := attempt.RoomsRecovered(ctx); err != nil {
		t.Fatalf("the wait for the room once it was let go: %v", err)
	}
	if back := attempt.Rooms()[0]; back.RecoveredAt == nil || back.RecoveredAt.Before(back.FailedAt) {
		t.Fatalf("the room failed at %v and came back at %v", back.FailedAt, back.RecoveredAt)
	}
}

// A settlement puts its repair into the open room before its COMMIT. Where Postgres ends that COMMIT
// for another write, nothing is stored and the room holds what the store does not: the room fails, and
// the next attempt waits until it is back.
func TestASettlementWhoseCommitMeetsAConflictHoldsTheNextAttempt(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(t.Context(), room); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, room)
	typeMarkedParagraph(t, service, room, pmdoc.Attr[string]{})
	waitForLandedAppends(t, service, room)
	if pmdoc.BlockIDRepairCount(storedProofTree(t, service, room)) == 0 {
		t.Fatal("the browser's paragraph has a block id, so the settlement repairs nothing and nothing here is tested")
	}
	evicting, letGo := holdFailedEviction(t, service, room)
	state := service.lockState(room)
	generation := state.roomGeneration
	service.unlockState(room, state)
	waiting := testwait.Context(t)
	ctx, attempt := store.WithAttempt(waiting)
	if err := attempt.ArmConflict(store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict}); err != nil {
		t.Fatal(err)
	}
	if err := service.settleRoomWithin(ctx, room, generation, false).err; !attempt.ConflictFired() || !attempt.RefusedWith(err) {
		t.Fatalf("the settlement ended with %v, want the conflict of its commit", err)
	}
	testwait.Receive(t, "the failed room's eviction to begin", evicting)
	requireHeldUntilBack(waiting, t, attempt, room, letGo)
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
