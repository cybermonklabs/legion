//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
		requests: &roomsPoolRequests{asked: make(chan struct{}, 1), taken: make(chan struct{}, store.RoomsPoolSize)},
		room:     createDocument(t, database, "First.\n"),
	}
	lagging.service, _ = newTestServiceInstanceOnClock(t, storetest.TracedStore(t, database, lagging.requests), nil, lagging.clock)
	lagging.service.catchUps.now = lagging.clock.Now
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
	return rooms
}

func (l laggingRoom) settle(ctx context.Context, room string) settleOutcome {
	state := l.service.lockState(room)
	generation := state.roomGeneration
	l.service.unlockState(room, state)
	return l.service.settleRoomWithin(ctx, room, generation, false)
}

func (l laggingRoom) judgePublishedLoss(loss *lossCheck, want []int) error {
	write := &liveWrite{
		artifactID: l.room,
		generation: l.service.cursorOf(l.service.srv.GetDoc(l.room)).historyGeneration(),
		loss:       loss,
	}
	l.service.recordPublishedLoss(write)
	if !write.lostVerdict || !slices.Equal(write.lost, want) {
		return fmt.Errorf("the loss check = lost %v, verdict %t; want lost %v", write.lost, write.lostVerdict, want)
	}
	return nil
}

func (l laggingRoom) holdCatchUp(t *testing.T, workers *sync.WaitGroup) (release func()) {
	t.Helper()
	instance := l.service.instanceOf(l.service.srv.GetDoc(l.room))
	instance.catchUp.Lock()
	release = sync.OnceFunc(instance.catchUp.Unlock)
	testcleanup.Add(t, func() {
		release()
		workers.Wait()
	})
	return release
}

const neverStoredBlock = "never-stored"

func (l laggingRoom) lossOfStoredAndUnstoredText(t *testing.T) *lossCheck {
	t.Helper()
	loaded, err := l.service.persistence.Load(context.Background(), l.room)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	stored := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(stored, loaded.Update, nil); err != nil {
		t.Fatalf("decode the stored document: %v", err)
	}
	live := l.service.srv.GetDoc(l.room)
	held := live.StateVector()
	for client, clock := range stored.StateVector() {
		if held[client] >= clock {
			continue
		}
		text, err := pmdoc.AuthoredTextRuns(stored.GetXmlFragment(fragmentName), client, 0, nil)
		if err != nil {
			t.Fatalf("read the stored text the room lacks: %v", err)
		}
		if len(text) == 0 {
			continue
		}
		storedBlocks := make(map[string]struct{}, len(text))
		for block := range text {
			storedBlocks[block] = struct{}{}
		}
		text[neverStoredBlock] = []pmdoc.ClockRun{{From: 0, To: 1}}
		loss := newLossCheck(client, 0, []map[string]struct{}{storedBlocks, {neverStoredBlock: {}}}, text)
		if lost, err := loss.lost(live); err != nil || !slices.Equal(lost, []int{0, 1}) {
			t.Fatalf("the room behind the head lacks the text of operations %v (%v), want both, so nothing here is tested", lost, err)
		}
		return loss
	}
	t.Fatal("the stored document holds no text that the room lacks, so nothing here is tested")
	return nil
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
		{"a published write's loss check", func(lagging laggingRoom) error {
			return lagging.judgePublishedLoss(&lossCheck{}, nil)
		}},
	} {
		t.Run(waiter.name, func(t *testing.T) {
			t.Parallel()
			lagging := newLaggingRoom(t)
			service, room := lagging.service, lagging.room

			rooms := lagging.roomsPool(t)
			var workers sync.WaitGroup
			release := holdRoomsPool(t, service.persistence.pgVersioned())
			testcleanup.Add(t, func() {
				release()
				workers.Wait()
			})
			lagging.requests.rooms.Store(rooms)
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
	for _, caller := range []struct {
		name  string
		busy  func(lagging laggingRoom, loss *lossCheck) error
		again func(lagging laggingRoom, loss *lossCheck) error
	}{
		{
			name: "a background catch-up",
			busy: func(lagging laggingRoom, _ *lossCheck) error {
				lagging.service.catchUps.catchUp(context.Background(), lagging.room)
				if wake := lagging.service.catchUps.wakeIn(); wake <= 0 {
					return fmt.Errorf("the catch-up that found the room busy armed no retry (wakeIn = %s)", wake)
				}
				return nil
			},
			again: func(lagging laggingRoom, _ *lossCheck) error {
				lagging.clock.Advance(lagging.service.catchUps.wakeIn())
				lagging.service.catchUps.woke(context.Background())
				if wake := lagging.service.catchUps.wakeIn(); wake != 0 {
					return fmt.Errorf("the retry of a room no longer busy left another armed (wakeIn = %s)", wake)
				}
				return nil
			},
		},
		{
			name:  "a published write's loss check",
			busy:  func(lagging laggingRoom, loss *lossCheck) error { return lagging.judgePublishedLoss(loss, []int{1}) },
			again: func(lagging laggingRoom, loss *lossCheck) error { return lagging.judgePublishedLoss(loss, []int{1}) },
		},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			lagging := newLaggingRoom(t)
			service, room := lagging.service, lagging.room
			loss := lagging.lossOfStoredAndUnstoredText(t)
			read := createIssueDocument(t, lagging.database, 2, "Read elsewhere.\n")
			settled := createIssueDocument(t, lagging.database, 3, "Settled elsewhere.\n")
			seedServiceText(t, lagging.other, read, "Read elsewhere.\n")
			seedServiceText(t, lagging.other, settled, "Settled elsewhere.\n")

			rooms := lagging.roomsPool(t)
			var workers sync.WaitGroup
			release := lagging.holdCatchUp(t, &workers)
			lagging.requests.rooms.Store(rooms)
			callers := rooms.Config().MaxConns
			ended := make(chan error, callers)
			for range callers {
				workers.Go(func() { ended <- caller.busy(lagging, loss) })
			}
			for range callers {
				testwait.Receive(t, "as many of "+caller.name+" as the rooms pool has connections to take one each", lagging.requests.taken)
			}

			if text, err := service.Text(ctx, read); err != nil || !strings.Contains(text, "Read elsewhere.") {
				t.Fatalf("read another document while the room is busy = %q, %v", text, err)
			}
			if service.srv.GetDoc(settled) != nil {
				t.Fatal("the other document to settle is loaded already, so its settlement needs no rooms connection")
			}
			if outcome := lagging.settle(ctx, settled); outcome.err != nil {
				t.Fatalf("settle another document while the room is busy: %v", outcome.err)
			}
			if service.srv.GetDoc(settled) == nil {
				t.Fatal("the settlement of the other document loaded no room, so nothing here is tested")
			}
			for range callers {
				if err := testwait.Receive(t, caller.name+" to end while the room is busy", ended); err != nil {
					t.Fatal(err)
				}
			}
			if !roomBehind(t, service, room) {
				t.Fatal("the busy room reached its stored head, so nothing here is tested")
			}

			release()
			if err := caller.again(lagging, loss); err != nil {
				t.Fatal(err)
			}
			if roomBehind(t, service, room) {
				t.Fatalf("%s tried again once the room was free left it behind its stored head", caller.name)
			}
		})
	}
}

func TestASettlementWaitsForItsBusyRoom(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	lagging := newLaggingRoom(t)
	var workers sync.WaitGroup
	release := lagging.holdCatchUp(t, &workers)
	settling, settled := make(chan uint64, 1), make(chan settleOutcome, 1)
	workers.Go(func() {
		settling <- goroutinetest.ID()
		settled <- lagging.settle(ctx, lagging.room)
	})
	settler := testwait.Receive(t, "the settlement to start", settling)
	testwait.UntilBeforeAnswer(t, "the settlement to wait for the room's catch-up", "the settlement", settled, func() (string, bool) {
		trace, live := goroutinetest.Trace(settler)
		return trace, live && strings.Contains(trace, "[sync.Mutex.Lock") && strings.Contains(trace, ").catchUpRoom(")
	})

	release()
	if outcome := testwait.Receive(t, "the settlement to finish once the room is free", settled); outcome.err != nil {
		t.Fatalf("settle the room: %v", outcome.err)
	}
	if roomBehind(t, lagging.service, lagging.room) {
		t.Fatal("the settlement left the room behind its stored head")
	}
}
