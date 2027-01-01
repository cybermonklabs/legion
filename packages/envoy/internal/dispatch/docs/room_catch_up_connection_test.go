//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type roomsPoolRequests struct {
	storetest.StatementCounter
	rooms atomic.Pointer[pgxpool.Pool]
	count atomic.Int64
	asked chan struct{}
	taken chan struct{}
}

func (r *roomsPoolRequests) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if pool == r.rooms.Load() {
		r.count.Add(1)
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

type laggingRoom struct {
	database *store.Store
	service  *Service
	logs     *storetest.LockedLog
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
	logs, logger := testLogger(slog.LevelWarn)
	lagging.logs = logs
	lagging.service, _ = newTestServiceInstanceOnClock(t, storetest.TracedStore(t, database, lagging.requests), logger, lagging.clock)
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
	return lagging
}

func (l laggingRoom) roomsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	rooms, err := l.service.store.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	return rooms.PgxPoolForTest()
}

func (l laggingRoom) judgePublishedLoss() error {
	write := &liveWrite{
		artifactID: l.room,
		generation: l.service.cursorOf(l.service.srv.GetDoc(l.room)).historyGeneration(),
		loss:       &lossCheck{},
	}
	l.service.recordPublishedLoss(write, nil)
	if !write.lostVerdict || len(write.lost) != 0 {
		return fmt.Errorf("the loss check = lost %v, verdict %t; want nothing lost", write.lost, write.lostVerdict)
	}
	return nil
}

func (l laggingRoom) holdCatchUp(t *testing.T, workers *sync.WaitGroup) (release func()) {
	t.Helper()
	release = holdCatchUpLock(t, l.service, l.room)
	testcleanup.Add(t, func() {
		release()
		workers.Wait()
	})
	return release
}

func holdCatchUpLock(t *testing.T, service *Service, room string) (release func()) {
	t.Helper()
	instance := service.instanceOf(service.srv.GetDoc(room))
	if err := lockCatchUp(testwait.Context(t), instance.catchUp); err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { instance.catchUp.Release(1) })
	testcleanup.Add(t, release)
	return release
}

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
		return trace, strings.Contains(trace, "docs.lockCatchUp(")
	})
	return answers
}

var poolCatchUps = map[string]func(lagging laggingRoom) error{
	"a background catch-up": func(lagging laggingRoom) error {
		lagging.service.catchUps.catchUp(context.Background(), lagging.room)
		return nil
	},
	"a published write's loss check": laggingRoom.judgePublishedLoss,
}

func TestASettlementFinishesWhileItsRoomsCatchUpWaitsForAConnection(t *testing.T) {
	t.Parallel()
	for name, catchUp := range poolCatchUps {
		for when, busy := range map[string]bool{"of a free room": false, "of a room that was busy": true} {
			t.Run(name+" "+when, func(t *testing.T) {
				t.Parallel()
				lagging := newLaggingRoom(t)
				service, room := lagging.service, lagging.room
				call := func() error { return catchUp(lagging) }

				var workers sync.WaitGroup
				var caughtUp <-chan error
				freeRoom := func() {}
				if busy {
					freeRoom = lagging.holdCatchUp(t, &workers)
					caughtUp = startWaiting(t, &workers, name, call)
				}
				release := holdRoomsPool(t, service.persistence.pgVersioned())
				testcleanup.Add(t, func() {
					release()
					workers.Wait()
				})
				lagging.requests.rooms.Store(lagging.roomsPool(t))
				freeRoom()
				if !busy {
					answers := make(chan error, 1)
					workers.Go(func() { answers <- call() })
					caughtUp = answers
				}
				testwait.Receive(t, name+" to ask for a connection of the rooms pool", lagging.requests.asked)

				settled := make(chan settleOutcome, 1)
				workers.Go(func() { settled <- settleAtOnce(context.Background(), service, room) })
				if outcome := testwait.Receive(t, "the settlement to finish while every rooms connection is held", settled); outcome.err != nil {
					t.Fatalf("settle the room: %v", outcome.err)
				}
				if roomBehind(t, service, room) {
					t.Fatal("the settlement left the room behind its stored head")
				}
				select {
				case err := <-caughtUp:
					t.Fatalf("%s ended (%v) before a rooms connection was free, so nothing here is tested", name, err)
				default:
				}

				release()
				if err := testwait.Receive(t, name+" to finish once a rooms connection is free", caughtUp); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestABusyRoomsCatchUpLeavesTheRoomsConnectionsToOtherDocuments(t *testing.T) {
	t.Parallel()
	for name, catchUp := range poolCatchUps {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			lagging := newLaggingRoom(t)
			service, room := lagging.service, lagging.room
			settled := createIssueDocument(t, lagging.database, 2, "Settled elsewhere.\n")
			seedServiceText(t, lagging.other, settled, "Settled elsewhere.\n")

			var workers sync.WaitGroup
			release := lagging.holdCatchUp(t, &workers)
			rooms := lagging.roomsPool(t)
			var waiting []<-chan error
			for range rooms.Config().MaxConns {
				waiting = append(waiting, startWaiting(t, &workers, name, func() error { return catchUp(lagging) }))
			}
			testwait.Eventually(t, "the callers that wait for the busy room to hold no rooms connection", func() bool {
				return rooms.Stat().AcquiredConns() == 0
			})

			lagging.requests.rooms.Store(rooms)
			elsewhere := make(chan settleOutcome, 1)
			workers.Go(func() { elsewhere <- settleAtOnce(ctx, service, settled) })
			if outcome := testwait.Receive(t, "the settlement of another document while the room is busy", elsewhere); outcome.err != nil {
				t.Fatalf("settle another document while the room is busy: %v", outcome.err)
			}
			if len(lagging.requests.taken) == 0 {
				t.Fatal("the settlement of the other document took no rooms connection, so nothing here is tested")
			}

			before := lagging.requests.count.Load()
			release()
			for _, answered := range waiting {
				if err := testwait.Receive(t, name+" to end once the room is free", answered); err != nil {
					t.Fatal(err)
				}
			}
			if asked := lagging.requests.count.Load() - before; asked != int64(len(waiting)) {
				t.Errorf("%d callers asked for a rooms connection %d times once the room was free, want once each", len(waiting), asked)
			}
			if roomBehind(t, service, room) {
				t.Fatalf("%s left the room behind its stored head", name)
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

	requireDueAt(t, lagging.clock, "the edit's wait for its room", lagging.clock.Now().Add(publishedLossRoomTimeout))
	lagging.clock.Advance(time.Nanosecond)
	if err := testwait.Receive(t, "the edit to answer while the catch-up holds the room", answered); err != nil {
		t.Fatalf("edit a document whose room is busy: %v", err)
	}
	if !published.lostVerdict || len(published.lost) != 0 {
		t.Errorf("the edit's check = lost %v, verdict %t; want nothing lost, read from the stored document", published.lost, published.lostVerdict)
	}
	if logged := lagging.logs.String(); !strings.Contains(logged, "wait for the room's other catch-up") {
		t.Errorf("the server's log = %q, want it to name the wait that ended", logged)
	}
}

func TestAReadWaitsForThePublishOfAWriteAndNotForItsCheck(t *testing.T) {
	t.Parallel()
	lagging := newLaggingRoom(t)
	publishing, publish := make(chan *liveWrite, 1), make(chan struct{})
	lagging.service.beforePublish = func(write *liveWrite) {
		publishing <- write
		<-publish
	}
	var workers sync.WaitGroup
	release := lagging.holdCatchUp(t, &workers)
	let := sync.OnceFunc(func() { close(publish) })
	testcleanup.Add(t, let)
	answered, read := make(chan error, 1), make(chan error, 1)
	workers.Go(func() {
		_, err := joinedApplyOps(lagging.service, lagging.room, []model.EditOp{{Op: "replace", Find: "First.", With: "First, edited."}},
			model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
		answered <- err
	})
	write := testwait.Receive(t, "the edit to come to its publish", publishing)
	reading := make(chan uint64, 1)
	workers.Go(func() {
		reading <- goroutinetest.ID()
		read <- lagging.service.awaitLiveWriter(testwait.Context(t), lagging.room)
	})
	reader := testwait.Receive(t, "the read to start", reading)
	testwait.UntilBeforeAnswer(t, "the read to wait for the publish", "the read", read, func() (string, bool) {
		trace, _ := goroutinetest.Trace(reader)
		return trace, strings.Contains(trace, "awaitLiveWriter(") && strings.Contains(trace, "[select")
	})
	let()
	if err := testwait.Receive(t, "the read to go on while the edit's text is checked", read); err != nil {
		t.Fatalf("wait for the publish: %v", err)
	}
	select {
	case <-write.done:
		t.Fatal("the edit's check ended while another read holds the room, so nothing here is tested")
	default:
	}
	release()
	if err := testwait.Receive(t, "the edit to answer", answered); err != nil {
		t.Fatal(err)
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
	settled := startWaiting(t, &workers, "the settlement", func() settleOutcome { return settleAtOnce(ctx, lagging.service, lagging.room) })

	lagging.clock.Advance(limit)
	outcome := testwait.Receive(t, "the settlement to end while the catch-up holds the room", settled)
	if !errors.Is(outcome.err, context.DeadlineExceeded) || outcome.next != settleOutOfBudget {
		t.Fatalf("the settlement ended with %v and next step %v, want the end of its caller's time", outcome.err, outcome.next)
	}

	release()
	if outcome := settleAtOnce(testwait.Context(t), lagging.service, lagging.room); outcome.err != nil {
		t.Fatalf("settle the room once it is free: %v", outcome.err)
	}
	if roomBehind(t, lagging.service, lagging.room) {
		t.Fatal("the settlement left the room behind its stored head")
	}
}
