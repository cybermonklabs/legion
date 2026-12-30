//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roomsPoolRequests struct {
	storetest.StatementCounter
	rooms atomic.Pointer[pgxpool.Pool]
	asked chan struct{}
	taken chan struct{}
}

func (r *roomsPoolRequests) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if pool == r.rooms.Load() {
		select {
		case r.asked <- struct{}{}:
		default:
		}
	}
	return ctx
}

func (r *roomsPoolRequests) TraceAcquireEnd(_ context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Err == nil && pool == r.rooms.Load() {
		select {
		case r.taken <- struct{}{}:
		default:
		}
	}
}

// laggingRoom is an open room that lacks a row which another process stored.
type laggingRoom struct {
	database *store.Store
	service  *Service
	other    *Service
	clock    *clocktest.Fake
	requests *roomsPoolRequests
	room     string
}

func newLaggingRoom(t *testing.T) laggingRoom {
	t.Helper()
	database := storetest.Open(t)
	lagging := laggingRoom{
		database: database,
		clock:    clocktest.New(time.Now()),
		requests: &roomsPoolRequests{asked: make(chan struct{}, 1), taken: make(chan struct{}, 16)},
		room:     createDocument(t, database, "First.\n"),
	}
	lagging.service, _ = newTestServiceInstanceOnClock(t, storetest.TracedStore(t, database, lagging.requests), nil, lagging.clock)
	holdRoomsResident(t, lagging.service)
	lagging.other, _ = newTestServiceInstance(t, database)
	seedServiceText(t, lagging.service, lagging.room, "First.\n")
	if err := lagging.service.warmLiveDocument(context.Background(), lagging.room); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	editAsBrowserPeer(t, lagging.other, lagging.room, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, lagging.other, lagging.room)
	if !roomBehind(t, lagging.service, lagging.room) {
		t.Fatal("the room already holds the other process's write, so nothing here is tested")
	}
	rooms, err := lagging.service.store.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	lagging.requests.rooms.Store(rooms)
	return lagging
}

func (l laggingRoom) settle(ctx context.Context, room string) settleOutcome {
	state := l.service.lockState(room)
	generation := state.roomGeneration
	l.service.unlockState(room, state)
	return l.service.settleRoomWithin(ctx, room, generation, false)
}

func (l laggingRoom) judgePublishedLoss() error {
	write := &liveWrite{
		artifactID: l.room,
		generation: l.service.cursorOf(l.service.srv.GetDoc(l.room)).historyGeneration(),
		loss:       &lossCheck{},
	}
	l.service.recordPublishedLoss(write)
	if !write.lostVerdict || len(write.lost) != 0 {
		return fmt.Errorf("the loss check = lost %v, verdict %t; want nothing lost", write.lost, write.lostVerdict)
	}
	return nil
}

// holdCatchUp holds the room as a catch-up does that never ends.
func (l laggingRoom) holdCatchUp(t *testing.T, workers *sync.WaitGroup) (release func()) {
	t.Helper()
	instance := l.service.instanceOf(l.service.srv.GetDoc(l.room))
	if !instance.catchUp.TryAcquire(1) {
		t.Fatal("a catch-up of the room runs already, so the test cannot hold the room")
	}
	release = sync.OnceFunc(func() { instance.catchUp.Release(1) })
	testcleanup.Add(t, func() {
		release()
		workers.Wait()
	})
	return release
}

// startWaiting starts call, and returns once it waits for the catch-up that holds the room.
func startWaiting[T any](t *testing.T, workers *sync.WaitGroup, what string, call func() T) (answered <-chan T) {
	t.Helper()
	started, answers := make(chan uint64, 1), make(chan T, 1)
	workers.Go(func() {
		started <- goroutinetest.ID()
		answers <- call()
	})
	caller := testwait.Receive(t, what+" to start", started)
	testwait.UntilBeforeAnswer(t, what+" to wait for the room's catch-up", what, answers, func() (string, bool) {
		trace, _ := goroutinetest.Trace(caller)
		return trace, strings.Contains(trace, "docs.awaitCatchUp(")
	})
	return answers
}

func TestASettlementFinishesWhileItsRoomsCatchUpWaitsForAConnection(t *testing.T) {
	t.Parallel()
	for _, waiter := range []struct {
		name    string
		catchUp func(lagging laggingRoom) error
	}{
		{"a background catch-up", func(lagging laggingRoom) error {
			lagging.service.catchUps.catchUp(context.Background(), lagging.room)
			return nil
		}},
		{"a published write's loss check", laggingRoom.judgePublishedLoss},
	} {
		t.Run(waiter.name, func(t *testing.T) {
			t.Parallel()
			lagging := newLaggingRoom(t)
			service, room := lagging.service, lagging.room

			var workers sync.WaitGroup
			release := holdRoomsPool(t, service.persistence.pgVersioned())
			testcleanup.Add(t, func() {
				release()
				workers.Wait()
			})
			for len(lagging.requests.asked) > 0 {
				<-lagging.requests.asked
			}
			caughtUp := make(chan error, 1)
			workers.Go(func() { caughtUp <- waiter.catchUp(lagging) })
			testwait.Receive(t, waiter.name+" to ask for a connection of the rooms pool", lagging.requests.asked)

			settled := make(chan settleOutcome, 1)
			workers.Go(func() { settled <- lagging.settle(context.Background(), room) })
			if outcome := testwait.Receive(t, "the settlement to finish while every rooms connection is held", settled); outcome.err != nil {
				t.Fatalf("settle the room: %v", outcome.err)
			}
			if roomBehind(t, service, room) {
				t.Fatal("the settlement left the room behind its stored head")
			}
			select {
			case err := <-caughtUp:
				t.Fatalf("%s ended (%v) before a rooms connection was free, so nothing here is tested", waiter.name, err)
			default:
			}

			release()
			if err := testwait.Receive(t, waiter.name+" to finish once a rooms connection is free", caughtUp); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestABusyRoomsCatchUpLeavesTheRoomsConnectionsToOtherDocuments(t *testing.T) {
	t.Parallel()
	for _, waiter := range []struct {
		name    string
		catchUp func(lagging laggingRoom) error
	}{
		{"a background catch-up", func(lagging laggingRoom) error {
			lagging.service.catchUps.catchUp(context.Background(), lagging.room)
			return nil
		}},
		{"a published write's loss check", laggingRoom.judgePublishedLoss},
	} {
		t.Run(waiter.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			lagging := newLaggingRoom(t)
			service, room := lagging.service, lagging.room
			settled := createIssueDocument(t, lagging.database, 2, "Settled elsewhere.\n")
			seedServiceText(t, lagging.other, settled, "Settled elsewhere.\n")

			var workers sync.WaitGroup
			release := lagging.holdCatchUp(t, &workers)
			var waiting []<-chan error
			for range lagging.requests.rooms.Load().Config().MaxConns {
				waiting = append(waiting, startWaiting(t, &workers, waiter.name, func() error { return waiter.catchUp(lagging) }))
			}

			for len(lagging.requests.taken) > 0 {
				<-lagging.requests.taken
			}
			elsewhere := make(chan settleOutcome, 1)
			workers.Go(func() { elsewhere <- lagging.settle(ctx, settled) })
			if outcome := testwait.Receive(t, "the settlement of another document while the room is busy", elsewhere); outcome.err != nil {
				t.Fatalf("settle another document while the room is busy: %v", outcome.err)
			}
			if len(lagging.requests.taken) == 0 {
				t.Fatal("the settlement of the other document took no rooms connection, so nothing here is tested")
			}

			release()
			for _, answered := range waiting {
				if err := testwait.Receive(t, waiter.name+" to end once the room is free", answered); err != nil {
					t.Fatal(err)
				}
			}
			if roomBehind(t, service, room) {
				t.Fatalf("%s left the room behind its stored head", waiter.name)
			}
		})
	}
}

func TestAnEditAnswersWithinItsTimeWhileACatchUpHoldsItsRoom(t *testing.T) {
	t.Parallel()
	lagging := newLaggingRoom(t)
	var published *liveWrite
	lagging.service.beforePublish = func(write *liveWrite) { published = write }
	var workers sync.WaitGroup
	lagging.holdCatchUp(t, &workers)
	answered := startWaiting(t, &workers, "the edit", func() error {
		_, err := joinedApplyOps(lagging.service, lagging.room, []model.EditOp{{Op: "replace", Find: "First.", With: "First, edited."}},
			model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
		return err
	})

	requireDueAt(t, lagging.clock, "the edit's check for lost text", lagging.clock.Now().Add(publishedLossTimeout))
	lagging.clock.Advance(time.Nanosecond)
	if err := testwait.Receive(t, "the edit to answer while the catch-up holds the room", answered); err != nil {
		t.Fatalf("edit a document whose room is busy: %v", err)
	}
	if published.lostVerdict {
		t.Errorf("the edit says that it lost %v, want no verdict from a room that it could not read", published.lost)
	}
}

func TestASettlementEndsWithItsCallerWhileACatchUpHoldsItsRoom(t *testing.T) {
	t.Parallel()
	const limit = 5 * time.Second
	lagging := newLaggingRoom(t)
	ctx, cancel := lagging.clock.WithTimeout(context.Background(), limit)
	defer cancel()
	var workers sync.WaitGroup
	release := lagging.holdCatchUp(t, &workers)
	settled := startWaiting(t, &workers, "the settlement", func() settleOutcome { return lagging.settle(ctx, lagging.room) })

	lagging.clock.Advance(limit)
	outcome := testwait.Receive(t, "the settlement to end while the catch-up holds the room", settled)
	if !errors.Is(outcome.err, context.DeadlineExceeded) || outcome.next != settleOutOfBudget {
		t.Fatalf("the settlement ended with %v and next step %v, want the end of its caller's time", outcome.err, outcome.next)
	}

	release()
	if outcome := lagging.settle(testwait.Context(t), lagging.room); outcome.err != nil {
		t.Fatalf("settle the room once it is free: %v", outcome.err)
	}
	if roomBehind(t, lagging.service, lagging.room) {
		t.Fatal("the settlement left the room behind its stored head")
	}
}
