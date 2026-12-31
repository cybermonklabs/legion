package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRoomTeardownEndsWithItsContext(t *testing.T) {
	t.Parallel()
	t.Run("close gate", func(t *testing.T) {
		server := newRoomServer(nil)
		gate := server.acquireGate("room")
		if !gate.TryAcquire(1) {
			t.Fatal("the test could not hold the room gate for reading")
		}
		defer server.releaseGate("room", gate)
		defer gate.Release(1)

		waiting := make(chan struct{})
		var observed sync.Once
		server.awaitingCloseGate = func(string) { observed.Do(func() { close(waiting) }) }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		returned := make(chan error, 1)
		go func() {
			returned <- server.closeWhenFree(ctx, "room", func() error {
				return errors.New("closing a room while its gate is held")
			})
		}()
		testwait.Receive(t, "teardown to reach the held close gate", waiting)
		cancel()
		requireCancelledRoomTeardown(t, returned)
	})
	t.Run("provider persistence drain", testCancelledDeletedRoomDrain)
}

func requireCancelledRoomTeardown(t *testing.T, returned <-chan error) {
	t.Helper()
	select {
	case err := <-returned:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("teardown returned %v, want %v", err, context.Canceled)
		}
	case <-time.After(100 * time.Millisecond):
		t.Error("teardown must return within 100 ms of cancellation while the wait is still blocked")
	}
}

func TestCloseGatesDoNotOutliveTheirRooms(t *testing.T) {
	t.Parallel()
	service, first := newTestService(t)
	service.settle = stagedAhead
	ctx := context.Background()
	generation := owedStamp(t, service, first)
	service.settleRoom(first, generation)
	if err := closeRoomJoined(t, service, first, true); err != nil {
		t.Fatalf("close the settled room: %v", err)
	}
	var evicted []string
	for number := 2; number <= 4; number++ {
		room := createIssueDocument(t, service.store, number, "before")
		seedServiceText(t, service, room, "before")
		liveTree(t, service, room)
		if service.srv.GetDoc(room) == nil {
			t.Fatalf("document %d is not resident after its live read", number)
		}
		if err := service.Evict(ctx, room); err != nil {
			t.Fatalf("evict document %d: %v", number, err)
		}
		evicted = append(evicted, room)
	}
	for number := 5; number <= 7; number++ {
		createIssueDocument(t, service.store, number, "before")
		setIssueClosedHere(t, service, fmt.Sprintf("DOC-%d", number), true)
	}
	live := 0
	for _, room := range append([]string{first}, evicted...) {
		if service.srv.GetDoc(room) != nil {
			live++
		}
	}
	if gates := closeGates(service); gates > live {
		t.Fatalf("%d close gates kept for %d live rooms after 7 documents were repaired, evicted or closed", gates, live)
	}
}

func TestARepairRefusesRatherThanWaitsForACloseUnderWay(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	generation := owedStamp(t, service, artifactID)

	closing := service.srv.acquireGate(artifactID)
	if err := closing.acquire(testwait.Context(t)); err != nil {
		t.Fatalf("hold the room's close gate: %v", err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			closing.Release(wholeCloseGate)
			service.srv.releaseGate(artifactID, closing)
		}
	}
	testcleanup.Add(t, release)
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(artifactID, generation)
	}()
	testwait.Receive(t, "the settlement to refuse its repair rather than wait for the close under way", settled)
	release()
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs == 0 {
		t.Fatal("the refused repair stamped the room")
	}
	requireNoSuppressedSlots(t, service, artifactID, "after the refused repair")
	requireNextSettlementStamps(t, service, artifactID, "before\n\nadded\n")
	if gates := closeGates(service); gates != 0 {
		t.Fatalf("%d close gates kept once nothing closes or repairs the room", gates)
	}
}

// If this test fails because it is brittle, delete it.
func TestHoldOpenRefusesRoomThatNoLongerHoldsItsDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	owedStamp(t, service, artifactID)
	doc := service.srv.GetDoc(artifactID)
	if doc == nil {
		t.Fatal("document room is not resident")
	}
	if err := closeRoomJoined(t, service, artifactID, true); err != nil {
		t.Fatalf("close document room: %v", err)
	}
	if release, open := service.srv.holdOpen(artifactID, doc); open {
		release()
		t.Fatal("a repair was held open on a document its room no longer holds")
	}
	if gates := closeGates(service); gates != 0 {
		t.Fatalf("%d close gates kept after the refusal", gates)
	}
}

func TestEvictWithACancelledContextLeavesTheRoomResident(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load document room: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.Evict(ctx, artifactID); !errors.Is(err, context.Canceled) {
		t.Fatalf("evict with a cancelled context = %v, want %v", err, context.Canceled)
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Fatal("evict with a cancelled context closed the resident room")
	}
}

func TestACloseThatWaitsForItsGateEndsWithItsContext(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "before")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load document room: %v", err)
	}
	doc := service.srv.GetDoc(artifactID)
	release, open := service.srv.holdOpen(artifactID, doc)
	if !open {
		t.Fatal("the resident room could not be held open")
	}
	release = sync.OnceFunc(release)
	testcleanup.Add(t, release)
	gate := service.srv.acquireGate(artifactID)
	defer service.srv.releaseGate(artifactID, gate)
	refusesReaders := func() bool {
		if !gate.TryAcquire(1) {
			return true
		}
		gate.Release(1)
		return false
	}

	for name, end := range map[string]func(ctx context.Context) error{
		"by name": func(ctx context.Context) error { return service.srv.closeRoom(ctx, artifactID, true) },
		"of an instance": func(ctx context.Context) error {
			target := service.srv.LookupRoom(artifactID)
			return target.WithHold(ctx, func(held *websocket.RoomHold) error {
				_, err := service.srv.closeInstance(ctx, artifactID, target, held)
				return err
			})
		},
		"of a retired instance": func(ctx context.Context) error {
			target := service.srv.LookupRoom(artifactID)
			return target.WithHold(ctx, func(held *websocket.RoomHold) error {
				_, err := service.srv.retireInstance(ctx, artifactID, target, held, func() bool { return true })
				return err
			})
		},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		go func() { ended <- end(ctx) }()
		testwait.Eventually(t, "the close "+name+" to wait for the room's gate", refusesReaders)
		cancel()
		if err := testwait.Receive(t, "the close "+name+" to end with its context", ended); !errors.Is(err, context.Canceled) {
			t.Errorf("the close %s = %v, want %v", name, err, context.Canceled)
		}
		if refusesReaders() {
			t.Errorf("the close %s left its claim on the gate", name)
		}
	}
	if service.srv.GetDoc(artifactID) != doc {
		t.Fatal("a close whose context ended closed the resident room")
	}
}

func TestACancelledEvictionLeavesTheFailedRoomForItsOwnEviction(t *testing.T) {
	t.Parallel()
	server := websocket.NewServer()
	server.RoomIdleTimeout = stagedAhead
	service := &Service{srv: newRoomServer(server)}
	tried := make(chan struct{})
	var triedOnce sync.Once
	service.srv.beforeClose = func(room string) {
		if room == "room" {
			triedOnce.Do(func() { close(tried) })
		}
	}
	entered, release, applied := make(chan struct{}), make(chan struct{}), make(chan struct{})
	evicting, evict := make(chan struct{}), make(chan struct{})
	var released, evicted sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	recoverRoom := func() { evicted.Do(func() { close(evict) }) }
	service.beforeFailedEviction = func(string) {
		close(evicting)
		<-evict
	}
	testcleanup.Add(t, func() {
		letGo()
		recoverRoom()
		testwait.Receive(t, "server.Apply to return once it was released", applied)
		testwait.Returns(t, "the failed room's eviction goroutine to return", service.evictions.Wait)
		if err := server.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	go func() {
		defer close(applied)
		if err := server.Apply(context.Background(), "room", func(*crdt.Doc, func(func(*crdt.Transaction))) {
			close(entered)
			<-release
		}); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			t.Errorf("hold the room open: %v", err)
		}
	}()
	testwait.Receive(t, "server.Apply to run its body", entered)
	service.failRoom("room", errors.New("failed room"))
	testwait.Receive(t, "failRoom's eviction to reach its hook", evicting)
	state := service.lockExistingState("room")
	done := state.failedDone
	service.unlockState("room", state)

	evictClock := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	ctx, cancel := evictClock.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	eviction := make(chan error, 1)
	go func() { eviction <- service.Evict(ctx, "room") }()
	testwait.Receive(t, "the eviction to try the close of the room the Apply is inside", tried)
	evictClock.Advance(10 * time.Millisecond)
	if err := testwait.Receive(t, "the eviction to return once its deadline passed", eviction); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled eviction = %v, want %v", err, context.DeadlineExceeded)
	}
	if !service.roomFailed("room") || server.GetDoc("room") == nil {
		t.Fatal("cancelled eviction must keep the resident room's failure until its own eviction closes it")
	}
	letGo()
	testwait.Receive(t, "server.Apply to return once it was released", applied)
	recoverRoom()
	testwait.Receive(t, "the failed room's eviction to finish", done)
	if server.GetDoc("room") != nil || service.roomFailed("room") {
		t.Fatal("the failed room's eviction must close the room and clear its failure")
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEvictionHandsOverFailureOnlyAfterTheRoomCloses(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		err    error
		closed bool
	}{
		{"closed", nil, true},
		{"already gone", websocket.ErrRoomNotFound, true},
		{"cancelled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"still in use", websocket.ErrRoomInUse, false},
		{"shutdown", websocket.ErrServerShutdown, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &Service{srv: newRoomServer(websocket.NewServer())}
			state := newRoomState()
			state.failed = errors.New("failed room")
			state.failedDone = make(chan struct{})
			service.rooms.Store("room", state)
			var closed bool
			service.afterRoomClosed = func(string) { closed = true }
			err := service.forgetEvicted("room", roomEvictionState{state: state, failedDone: state.failedDone}, test.err)
			if test.closed && err != nil || !test.closed && !errors.Is(err, test.err) {
				t.Fatalf("eviction error = %v, close error = %v", err, test.err)
			}
			if state.released != test.closed || closed != test.closed || service.roomFailed("room") == test.closed {
				t.Fatalf("released=%v afterRoomClosed=%v failure=%v, want closed=%v", state.released, closed, service.roomFailed("room"), test.closed)
			}
		})
	}
}

func closeGates(service *Service) int {
	service.srv.gatesMu.Lock()
	defer service.srv.gatesMu.Unlock()
	return len(service.srv.gates)
}

func closeRoomJoined(t testing.TB, service *Service, room string, force bool) error {
	t.Helper()
	var err error
	testwait.Returns(t, "the room's close to return", func() { err = service.srv.CloseRoom(room, force) })
	return err
}
