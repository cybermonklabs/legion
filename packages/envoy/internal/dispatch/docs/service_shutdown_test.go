package docs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests here drive a service's admission of settles and evictions and its shutdown's waits for
// them (settles, evictions, stopAccepting, admit, waitSettles, waitEvictions) on a service of the
// parts those use: a ygo server, which a failed room's eviction closes the room on, and the
// settlement timers' register on a fake clock, which only the test moves. No New built it and no
// database is open: the settle admitted before the stop is a settlement timer armed through the
// service's own admission (scheduleSettleAfterLocked) on a record the service does not hold, so its
// callback, once the fake reaches it, finds the record gone and settles nothing; and the settle
// asked for after the stop asks the gate itself (admit on settles), the call settleOwedNow makes,
// since settleOwedNow reads the pending-settlement row before it asks and no database holds one.

// A settle and an eviction admitted before the stop keep the shutdown's waits waiting until each
// is let go, and the gate refuses a settle and an eviction asked for after the stop: stopAccepting
// stops both groups at one moment, under gateMu. The settle asked for is the count settleOwedNow
// asks admit for on settles, with no read of stopping before it, so only settles' stop refuses it;
// the eviction is the gated one a replaced history starts (closeRoomOnReplacedHistory), which asks
// admit on evictions the same way. A settle scheduled after the stop (scheduleSettleAfterLocked)
// arms no timer either, but it returns at its advisory read of stopping before it asks the gate.
// The admitted settle is held by its timer, which only the fake's move fires; the admitted
// eviction by its stand-in (beforeFailedEviction). A close of the replaced history, had the stop
// admitted one, would wait at its stand-in (beforeCloseBehindHeadLock) on the room the test keeps
// resident, counted, and the wait for evictions would never return.
func TestAServiceThatStoppedAcceptingAdmitsNoSettleOrEvictionAndWaitsForTheAdmittedOnes(t *testing.T) {
	t.Parallel()
	settleClock := clocktest.New(time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC))
	server := websocket.NewServer()
	// Only to keep ygo's idle sweep away from the room the test keeps resident: that sweep reads
	// the wall clock inside ygo, so no clock of the test's reaches it.
	server.RoomIdleTimeout = stagedAhead
	service := &Service{srv: newRoomServer(server), clock: settleClock, timers: make(map[uint64]clock.Timer)}
	stopped := make(chan struct{})
	var stopOnce sync.Once
	letStandInsGo := func() { stopOnce.Do(func() { close(stopped) }) }
	testcleanup.Add(t, func() {
		letStandInsGo()
		// testwait.Context registers its cancel as a cleanup of its own, which testing runs after
		// this one, so the context is live for the shutdown.
		if err := server.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shut ygo's server down: %v", err)
		}
	})

	settled := newRoomState()
	settled.mu.Lock()
	service.scheduleSettleAfterLocked("settled", settled, time.Hour)
	settled.mu.Unlock()
	settleClock.AwaitArmed(t, "the admitted settle's timer", 1)

	evicting, evict := make(chan struct{}), make(chan struct{})
	var evictOnce sync.Once
	letEvictionGo := func() { evictOnce.Do(func() { close(evict) }) }
	testcleanup.Add(t, letEvictionGo)
	service.beforeFailedEviction = func(room string) {
		if room != "evicted" {
			return
		}
		close(evicting)
		<-evict
	}
	service.failRoom("evicted", errors.New("test: the room failed before the stop"))
	testwait.Receive(t, "the admitted eviction to reach its stand-in", evicting)

	if err := server.Apply(context.Background(), "replaced", func(*crdt.Doc, func(func(*crdt.Transaction))) {}); err != nil &&
		!errors.Is(err, websocket.ErrNoChanges) {
		t.Fatalf("load the room of the replaced history: %v", err)
	}
	if server.GetDoc("replaced") == nil {
		t.Fatal("the room of the replaced history is not resident, so a close of it would have nothing to wait on")
	}
	closing := make(chan struct{})
	var closingOnce sync.Once
	service.beforeCloseBehindHeadLock = func(string) {
		closingOnce.Do(func() { close(closing) })
		<-stopped
	}

	service.stopAccepting()

	// settleOwedNow asks the gate for a settle count of its own with no read of stopping before
	// it, so settles' stop alone refuses it. A count the gate gave is released before the test
	// fails, so no wait of the test's or of its cleanups holds on a count nobody releases.
	if service.admit(&service.settles) {
		service.settles.Done()
		t.Fatal("the gate admitted a settle asked for after the stop, want settles to refuse it")
	}
	// A settle scheduled after the stop returns at scheduleSettleAfterLocked's advisory read of
	// stopping, which stopAccepting stored, and never asks the gate: this shows that read arms no
	// timer, and would pass were settles not stopped.
	late := newRoomState()
	late.mu.Lock()
	service.scheduleSettleAfterLocked("late", late, time.Hour)
	late.mu.Unlock()
	if late.settle != nil || len(settleClock.Armed()) != 1 {
		t.Fatalf("a settle scheduled after the stop armed a timer (%d armed on the fake), want none", len(settleClock.Armed()))
	}
	service.closeRoomOnReplacedHistory("replaced", nil)

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if service.settles.WaitContext(ended) == nil {
		t.Fatal("no settle runs, though the one admitted before the stop is still armed")
	}
	if service.evictions.WaitContext(ended) == nil {
		t.Fatal("no eviction runs, though the one admitted before the stop is held at its stand-in")
	}
	settlesWaited, evictionsWaited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(settlesWaited)
		service.waitSettles(context.Background())
	}()
	go func() {
		defer close(evictionsWaited)
		service.waitEvictions(context.Background())
	}()

	settleClock.Advance(time.Hour)
	testwait.Receive(t, "the shutdown's wait for settles to return once the admitted settle ran", settlesWaited)
	select {
	case <-evictionsWaited:
		t.Fatal("the shutdown's wait for evictions returned while the admitted eviction was held")
	default:
	}
	letEvictionGo()
	testwait.Receive(t, "the shutdown's wait for evictions to return once the admitted eviction was let go", evictionsWaited)
	select {
	case <-closing:
		t.Fatal("a close of the replaced history began after the stop")
	default:
	}
}

// A room that fails after the stop still runs its eviction, since awaitRoomRecovery holds every
// reader of a failed room until that eviction ends, but uncounted (failRoomLocked), so the
// shutdown's wait for evictions does not hold for it. The reader here waits until the eviction,
// held at its stand-in (beforeFailedEviction), is let go, and returns then.
func TestAFailedRoomsEvictionAfterTheStopStillRunsAndReleasesItsReaders(t *testing.T) {
	t.Parallel()
	service := &Service{srv: newRoomServer(websocket.NewServer())}
	evicting, evict := make(chan struct{}), make(chan struct{})
	var evictOnce sync.Once
	letEvictionGo := func() { evictOnce.Do(func() { close(evict) }) }
	testcleanup.Add(t, letEvictionGo)
	service.beforeFailedEviction = func(string) {
		close(evicting)
		<-evict
	}

	service.stopAccepting()
	service.failRoom("failed", errors.New("test: the room failed after the stop"))
	testwait.Receive(t, "the failed room's eviction to run, though it began after the stop", evicting)
	testwait.Returns(t, "the shutdown's wait for evictions to return while the failed room's eviction is held", func() {
		service.waitEvictions(context.Background())
	})

	reader := &doneAsked{Context: context.Background(), asked: make(chan struct{})}
	recovered := make(chan error, 1)
	go func() { recovered <- service.awaitRoomRecovery(reader, "failed") }()
	testwait.Receive(t, "the reader to wait for the failed room's eviction", reader.asked)
	select {
	case err := <-recovered:
		t.Fatalf("the reader returned (%v) while the failed room's eviction was held", err)
	default:
	}
	letEvictionGo()
	if err := testwait.Receive(t, "the reader to return once the failed room's eviction ended", recovered); err != nil {
		t.Fatalf("the reader of the failed room: %v", err)
	}
	if service.roomFailed("failed") {
		t.Fatal("the failed room's eviction ended and left the room failed")
	}
}

// The shutdown's wait for settles is bounded by its context: with an admitted settle that never
// ends - a settlement timer the fake never fires - it returns once the context ends, and the
// settle is still running then.
func TestTheServicesShutdownWaitEndsAtItsBound(t *testing.T) {
	t.Parallel()
	settleClock := clocktest.New(time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC))
	service := &Service{clock: settleClock, timers: make(map[uint64]clock.Timer)}
	never := newRoomState()
	never.mu.Lock()
	service.scheduleSettleAfterLocked("never", never, time.Hour)
	never.mu.Unlock()
	settleClock.AwaitArmed(t, "the timer of the settle that never ends", 1)

	ctx, cancel := context.WithCancel(context.Background())
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		service.waitSettles(ctx)
	}()
	select {
	case <-waited:
		t.Fatal("the shutdown's wait for settles returned before its context ended, with a settle running")
	default:
	}
	cancel()
	testwait.Receive(t, "the shutdown's wait for settles to return once its context ended", waited)
	if service.settles.WaitContext(ctx) == nil {
		t.Fatal("no settle runs once the wait returned: it returned for the settle's end, not its context's")
	}
}

// doneAsked is a context that reports the first time its Done channel is asked for: a reader of a
// failed room asks for it only to wait on it, once it has read the room's failure
// (awaitRoomRecovery), so a test reads from it that the reader is waiting.
type doneAsked struct {
	context.Context
	asked chan struct{}
	once  sync.Once
}

func (c *doneAsked) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}
