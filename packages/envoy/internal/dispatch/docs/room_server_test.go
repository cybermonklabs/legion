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

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A room's close gate leaves with the last close or repair that held it: the server keeps none
// for a room nothing is closing or repairing, however many documents were repaired, evicted, or
// closed with their issue without ever loading.
func TestCloseGatesDoNotOutliveTheirRooms(t *testing.T) {
	t.Parallel()
	service, first := newTestService(t)
	service.settle = stagedAhead
	ctx := context.Background()
	generation := owedStamp(t, service, first)
	service.settleRoom(first, generation) // a repair (applySuppressed)
	if err := closeRoomJoined(t, service, first, true); err != nil {
		t.Fatalf("close the settled room: %v", err)
	}
	var evicted []string
	for number := 2; number <= 26; number++ { // rooms the service evicts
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
	for number := 27; number <= 51; number++ { // closed issues, documents never loaded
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
		t.Fatalf("%d close gates kept for %d live rooms after 51 documents were repaired, evicted or closed", gates, live)
	}
}

// A repair that meets a close of its room under way writes nothing and returns rather than waiting
// for the close: the close waits for repairs already committing, and a settlement writing a repair
// holds the document's lock, which a failed room's close compacts under (roomServer).
func TestARepairRefusesRatherThanWaitsForACloseUnderWay(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	generation := owedStamp(t, service, artifactID)

	closing := service.srv.acquireGate(artifactID)
	closing.Lock()
	released := false
	release := func() {
		if !released {
			released = true
			closing.Unlock()
			service.srv.releaseGate(artifactID, closing)
		}
	}
	testcleanup.Add(t, release)
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(artifactID, generation)
	}()
	// The wait has no span of its own. A settlement that waits for the close never returns, since
	// the close goes on until the test releases it, so it fails here by name at the test binary's
	// deadline less testwait's margin, while one a loaded machine is slow to run passes; the
	// cleanup registered above with testcleanup.Add releases the gate when the wait gives up.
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

// A repair holds the exact document Server.Apply found. Once its room has retired that document,
// holdOpen refuses and releases the gate it acquired for the check.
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

// A close whose caller stopped waiting must not still take a free room. Evict receives its
// context from an API caller, and a cancellation before the close begins leaves the resident
// editor connected for the next request rather than reporting a close that happened after its
// caller gave up.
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

func TestACancelledEvictionLeavesTheFailedRoomForItsOwnEviction(t *testing.T) {
	t.Parallel()
	server := websocket.NewServer()
	// Only to keep ygo's idle sweep away from the room the test holds open: that sweep reads the
	// wall clock inside ygo (provider/websocket's idle sweep), so no clock of the test's reaches it.
	server.RoomIdleTimeout = stagedAhead
	service := &Service{srv: newRoomServer(server)}
	// tried closes at the first close of the room the service tries (roomServer.closeHeld runs
	// beforeClose ahead of each attempt, a refused one included).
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
		testwait.Returns(t, "the failed room's eviction goroutine to return", service.evictWG.Wait)
		// testwait.Context registers its cancel as a cleanup of its own, which testing runs after
		// this one, so the context is live for the shutdown.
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

	// The eviction's deadline is a fake clock's, which the test moves only once the eviction has
	// tried to close the room the Apply is inside, which ygo refuses while the Apply is there. So
	// the deadline ends the eviction's wait for the room to come free, and not its first look at
	// its context, however long the machine takes to reach the close.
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
			service.rooms.Store("room", state)
			var closed bool
			service.afterRoomClosed = func(string) { closed = true }
			err := service.forgetEvicted("room", state, test.err)
			if test.closed && err != nil || !test.closed && !errors.Is(err, test.err) {
				t.Fatalf("eviction error = %v, close error = %v", err, test.err)
			}
			if state.released != test.closed || closed != test.closed || service.roomFailed("room") == test.closed {
				t.Fatalf("released=%v afterRoomClosed=%v failure=%v, want closed=%v", state.released, closed, service.roomFailed("room"), test.closed)
			}
		})
	}
}

// closeGates counts the close gates service's server holds.
func closeGates(service *Service) int {
	service.srv.gatesMu.Lock()
	defer service.srv.gatesMu.Unlock()
	return len(service.srv.gates)
}

// closeRoomJoined closes room on service's server (roomServer.CloseRoom) and answers the close's
// error. CloseRoom waits on no context for the room's close gate and then for ygo's close - the
// peers' read loops, the persistence worker's flush and drain, the unload hook - so the call runs
// through the shared wait (testwait.Returns), and a close that never returns fails the test naming
// it instead of hanging the binary to its timeout.
func closeRoomJoined(t testing.TB, service *Service, room string, force bool) error {
	t.Helper()
	var err error
	testwait.Returns(t, "the room's close to return", func() { err = service.srv.CloseRoom(room, force) })
	return err
}
