package kvwatch_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A watch's consumer create on a connection a bus client owns is held to that client's request
// wait (bus.WithRequestWait), on that client's clock (bus.WithClock), and the wait ends the create
// alone (bus.KeyValue.WatchKeys). Each row's client runs on a fake clock that the row moves itself
// (requestWaitBucket), and each row orders the create against the wait by a fact it reads.
//
// A create the server leaves unanswered ends at the wait, and the watcher's first start fails with
// a timeout. A create that ends with a cancellation of its own before the wait passes answers that
// cancellation, not a timeout. A watcher whose create returned before the wait is still the
// cache's after it: the context its subscription lives in is live once every timer the move fired
// has run, and it delivers a write made after the move. A create that returns its watcher only
// after the wait passed answers a timeout, and the bus retires that watcher; one that returns it
// only after its caller's run ended goes back to that caller, which retires it
// (TestAnAbandonedWatchersDiscardEnds). A late watcher whose updates never close does not hold the
// timeout while its stop is held, and its drain reads it only until the shared drain bound
// (bus.AbandonedWatcherDrain) passes on the client's clock after the stop. A history read whose
// caller ends as its watch hands back such a watcher answers its caller's end without waiting for
// the watcher's stop, and what it leaves reading the watcher ends at that same bound. A history
// read whose watch delivered every revision waits for its watcher's stop while its caller lasts;
// once its caller ends, it answers those revisions with the stop still held, and what it leaves
// reads the watcher while the stop is held, joins the stop, and ends at that same bound after it.
func TestAWatchCreateEndsAtItsClientsRequestWaitAndTheWatcherItBuiltOutlivesIt(t *testing.T) {
	t.Parallel()
	t.Run("a create left unanswered ends at the wait", func(t *testing.T) {
		t.Parallel()
		fake, requestWait, kv := requestWaitBucket(t)
		// The create waits until its context ends and then answers that end, as nats.go's
		// request does when the server sends no answer.
		sent := make(chan struct{})
		unanswered := scripted(kv, func(ctx context.Context, _ jetstream.KeyValue, _ ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
			close(sent)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		logger, _ := jsonLogger(t)
		w := kvwatch.New("test cache", unanswered.handle(), newSeen(), kvwatch.WithLogger(logger))
		t.Cleanup(w.Stop)
		w.Start()
		testwait.Receive(t, "the first start's create to be sent", sent)
		fake.Advance(requestWait)
		if err := w.WaitReady(testwait.Context(t)); err != nil {
			t.Fatalf("WaitReady once the client's clock passed the create's request wait: %v", err)
		}
		if err := w.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the first start whose create the server left unanswered = %v, want a timeout at the client's request wait", err)
		}
	})

	t.Run("a create that cancels itself before the wait passes answers its cancellation", func(t *testing.T) {
		t.Parallel()
		_, _, kv := requestWaitBucket(t)
		// The create ends with a cancellation of its own under the first start's live run, and
		// the client's clock never moves, so the create's wait never passes.
		cancelled := scripted(kv, fails(context.Canceled))
		logger, _ := jsonLogger(t)
		w := kvwatch.New("test cache", cancelled.handle(), newSeen(), kvwatch.WithLogger(logger))
		t.Cleanup(w.Stop)
		w.Start()
		if err := w.WaitReady(testwait.Context(t)); err != nil {
			t.Fatalf("WaitReady once the first start's create cancelled itself: %v", err)
		}
		if err := w.Err(); !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the first start whose create cancelled itself before its request wait passed = %v, want that cancellation and no timeout", err)
		}
	})

	t.Run("a watcher installed before the wait outlives it", func(t *testing.T) {
		t.Parallel()
		fake, requestWait, kv := requestWaitBucket(t)
		// The create hands over the context it runs in, the one nats.go ends the watcher's
		// subscription with (bus.KeyValue.WatchKeys).
		lives := make(chan context.Context, 1)
		installed := scripted(kv, func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
			lives <- ctx
			return kv.WatchAll(ctx, opts...)
		})
		logger, records := jsonLogger(t)
		into := newSeen()
		// The watcher's own waits are held (pending), so no stream probe's read is in flight when
		// the row moves the client's clock and ends that read at its bound.
		w := kvwatch.New("test cache", installed.handle(), into, kvwatch.WithLogger(logger), kvwatch.WithAfterFunc((&pending{}).afterFunc()))
		t.Cleanup(w.Stop)
		w.Start()
		lifetime := testwait.Receive(t, "the first start's create", lives)
		eventually(t, "the first read's completion", w.Following)
		// The fake runs each timer function the move makes due on a goroutine the move starts, and
		// the move waits for it. So once the move and every goroutine it started have returned, a
		// timer armed for the create has done all it does: a context it cancelled, or a deadline of
		// the fake's that the move passed, already reads ended.
		moving := make(chan uint64, 1)
		go func() {
			moving <- goroutinetest.ID()
			fake.Advance(requestWait)
		}()
		mover := testwait.Receive(t, "the goroutine moving the client's clock", moving)
		returned(t, "the move of the client's clock past the create's request wait to return", mover)
		testwait.Until(t, "the timer functions the move started to return", func() ([]string, bool) {
			children := startedIn(mover, "")
			return children, len(children) == 0
		})
		if err := lifetime.Err(); err != nil {
			t.Fatalf("the context the installed watcher lives in ended once the client's clock passed its create's request wait: %v", err)
		}
		if _, err := w.KV().Put("after-the-wait", []byte("1")); err != nil {
			t.Fatalf("put: %v", err)
		}
		eventually(t, "the watcher to deliver a write made after its create's request wait passed", func() bool { return into.has("after-the-wait") })
		if err := w.Err(); err != nil {
			t.Fatalf("the watcher ended once its create's request wait passed: %v", err)
		}
		if !w.Following() {
			t.Fatal("the copy stopped following its bucket once its watcher's create's request wait passed")
		}
		if logged := atError(records()); len(logged) != 0 {
			t.Fatalf("the watcher logged %v after its create's request wait passed, want no ERROR", logged)
		}
		if ended := matching(records(), "WARN", stoppedWarn); len(ended) != 0 {
			t.Fatalf("the watcher logged its end after its create's request wait passed: %v", ended)
		}
	})

	t.Run("a create that returns after the wait passed answers a timeout and its watcher is retired", func(t *testing.T) {
		t.Parallel()
		fake, requestWait, kv := requestWaitBucket(t)
		built := make(chan *lateWatcher, 1)
		late := scripted(kv, heldUntilItsContextEnds(built))
		logger, _ := jsonLogger(t)
		w := kvwatch.New("test cache", late.handle(), newSeen(), kvwatch.WithLogger(logger))
		t.Cleanup(w.Stop)
		w.Start()
		watcher := testwait.Receive(t, "the first start's create to build its watcher", built)
		// The first start's context ends only after its watch returns, so the create's own wait is
		// what ends the create's context, and the create returns its watcher only after the move.
		fake.Advance(requestWait)
		if err := w.WaitReady(testwait.Context(t)); err != nil {
			t.Fatalf("WaitReady once the client's clock passed the create's request wait: %v", err)
		}
		if err := w.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the first start whose create returned its watcher after its request wait passed = %v, want a timeout at the client's request wait", err)
		}
		wait(t, watcher.stopped, "the late watcher to be stopped")
		// The bus's drain of the watcher runs on a goroutine of the create's, beside nats.go's own
		// for the watcher's subscription; the drain's bound is never reached, since the fake does
		// not move again, so the drain ends only once the watcher's updates close.
		testwait.Until(t, "the goroutines the late watcher's create started to return", func() ([]string, bool) {
			children := startedIn(watcher.creator, "")
			return children, len(children) == 0
		})
	})

	t.Run("a late watcher whose updates never close is read until the drain bound passes", func(t *testing.T) {
		t.Parallel()
		fake, requestWait, kv := requestWaitBucket(t)
		abandon := &abandonKV{
			KeyValue: kv.WatchHandle(),
			stopping: make(chan struct{}),
			release:  make(chan struct{}),
			stopped:  make(chan struct{}),
			reading:  make(chan uint64, 1),
			updates:  make(chan jetstream.KeyValueEntry),
		}
		t.Cleanup(func() { close(abandon.updates) })
		// The create builds its watcher and then moves the client's clock past its own wait before
		// it returns the watcher: the fake has run the wait's timer once the move returns.
		abandon.end = func() { fake.Advance(requestWait) }
		var releasing sync.Once
		release := func() { releasing.Do(func() { close(abandon.release) }) }
		t.Cleanup(release)
		logger, _ := jsonLogger(t)
		w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), abandon, kv.Streams()), newSeen(), kvwatch.WithLogger(logger))
		t.Cleanup(w.Stop)
		w.Start()
		// The late watcher's stop is held until release, so a timeout that waited on it would not come.
		if err := w.WaitReady(testwait.Context(t)); err != nil {
			t.Fatalf("WaitReady while the late watcher's stop was held: %v", err)
		}
		if err := w.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the first start whose create returned its watcher after its request wait passed = %v, want a timeout at the client's request wait", err)
		}
		drain := testwait.Receive(t, "the late watcher's drain to start reading it", abandon.reading)
		wait(t, abandon.stopping, "the late watcher's stop to start")
		bound := fake.Now().Add(bus.AbandonedWatcherDrain)
		if slices.ContainsFunc(fake.Armed(), bound.Equal) {
			t.Fatalf("the drain armed its bound at %v while the late watcher's stop was held, want it armed once the stop returns", bound)
		}
		release()
		wait(t, abandon.stopped, "the late watcher's stop to return")
		fake.AwaitArmedAt(t, "the late watcher's drain bound, armed once its stop returned", bound)
		// Nothing ever closes the watcher's updates, so only the bound ends the drain.
		fake.Advance(bus.AbandonedWatcherDrain)
		returned(t, "the late watcher's drain to return at its bound", drain)
		testwait.Until(t, "the goroutines the drain started to return", func() ([]string, bool) {
			children := startedIn(drain, "")
			return children, len(children) == 0
		})
	})

	t.Run("a history read whose caller ends as its watch returns answers that end, and its watcher is read until the drain bound passes", func(t *testing.T) {
		t.Parallel()
		fake, _, kv := requestWaitBucket(t)
		run, end := context.WithCancel(testwait.Context(t))
		t.Cleanup(end)
		// The create is answered and builds its real watcher, and the read's caller ends before the
		// watcher is handed back: nothing ever closes its updates.
		abandon := &abandonKV{
			KeyValue: kv.WatchHandle(),
			end:      end,
			stopping: make(chan struct{}),
			release:  make(chan struct{}),
			stopped:  make(chan struct{}),
			reading:  make(chan uint64, 1),
			updates:  make(chan jetstream.KeyValueEntry),
		}
		t.Cleanup(func() { close(abandon.updates) })
		var releasing sync.Once
		release := func() { releasing.Do(func() { close(abandon.release) }) }
		t.Cleanup(release)
		history := bus.NewKeyValue(kv.Legacy(), abandon, kv.Streams())
		read := make(chan error, 1)
		go func() {
			_, err := history.ReadHistory(run, "history")
			read <- err
		}()
		// The watcher's stop is held until release, so a read that waited on it would not answer.
		if err := testwait.Receive(t, "the history read to answer while its watcher's stop is held", read); !errors.Is(err, context.Canceled) {
			t.Fatalf("a history read whose caller ended as its watch returned = %v, want its caller's end", err)
		}
		reader := testwait.Receive(t, "the history read to take its watcher's updates", abandon.reading)
		wait(t, abandon.stopping, "the history read's watcher's stop to start")
		bound := fake.Now().Add(bus.AbandonedWatcherDrain)
		if slices.ContainsFunc(fake.Armed(), bound.Equal) {
			t.Fatalf("the drain armed its bound at %v while the history read's watcher's stop was held, want it armed once the stop returns", bound)
		}
		testwait.Until(t, "the history read's watcher to be read while its stop is held", func() (bool, bool) {
			select {
			case abandon.updates <- fakeEntry{key: "history"}:
				return true, true
			default:
				return false, false
			}
		})
		release()
		wait(t, abandon.stopped, "the history read's watcher's stop to return")
		fake.AwaitArmedAt(t, "the drain bound of the history read's watcher, armed once its stop returned", bound)
		// Nothing ever closes the watcher's updates, so only the bound ends their read.
		fake.Advance(bus.AbandonedWatcherDrain)
		testwait.Until(t, "the goroutines the history read started to return", func() ([]string, bool) {
			children := startedIn(reader, "")
			return children, len(children) == 0
		})
		select {
		case abandon.updates <- fakeEntry{key: "history"}:
			t.Fatal("the history read's watcher was still read once its drain bound passed")
		default:
		}
		select {
		case again := <-abandon.reading:
			t.Fatalf("goroutine %d took the history read's watcher's updates a second time", again)
		default:
		}
	})

	t.Run("a history read whose caller ends after its watch delivered every revision answers those revisions while its watcher's stop is held", func(t *testing.T) {
		t.Parallel()
		fake, _, kv := requestWaitBucket(t)
		run, end := context.WithCancel(testwait.Context(t))
		t.Cleanup(end)
		// The create is answered and builds its real watcher under the read's live caller, and the
		// row delivers the key's revisions and the nil entry that ends them on the watcher's
		// updates, which nothing ever closes.
		abandon := &abandonKV{
			KeyValue: kv.WatchHandle(),
			stopping: make(chan struct{}),
			release:  make(chan struct{}),
			stopped:  make(chan struct{}),
			reading:  make(chan uint64, 1),
			updates:  make(chan jetstream.KeyValueEntry),
		}
		t.Cleanup(func() { close(abandon.updates) })
		var releasing sync.Once
		release := func() { releasing.Do(func() { close(abandon.release) }) }
		t.Cleanup(release)
		history := bus.NewKeyValue(kv.Legacy(), abandon, kv.Streams())
		type answer struct {
			entries []jetstream.KeyValueEntry
			err     error
		}
		read := make(chan answer, 1)
		go func() {
			entries, err := history.ReadHistory(run, "history")
			read <- answer{entries, err}
		}()
		reader := testwait.Receive(t, "the history read to take its watcher's updates", abandon.reading)
		want := []jetstream.KeyValueEntry{
			revisionEntry{fakeEntry: fakeEntry{key: "history"}, revision: 1},
			revisionEntry{fakeEntry: fakeEntry{key: "history"}, revision: 2},
		}
		// The updates are unbuffered and only the read takes them until the nil entry, so each
		// send lands in the read, in order.
		for _, entry := range [...]jetstream.KeyValueEntry{want[0], want[1], nil} {
			testwait.Until(t, "the history read to take each entry of its watch's first delivery", func() (jetstream.KeyValueEntry, bool) {
				select {
				case abandon.updates <- entry:
					return entry, true
				default:
					return entry, false
				}
			})
		}
		wait(t, abandon.stopping, "the completed history read's watcher's stop to start")
		select {
		case got := <-read:
			t.Fatalf("the completed history read answered %+v under its caller's live context while its watcher's stop was held, want it to wait for that stop", got)
		default:
		}
		end()
		// The watcher's stop is held until release, so a read that waited on it would not answer.
		got := testwait.Receive(t, "the completed history read to answer its caller's end while its watcher's stop is held", read)
		if got.err != nil || !slices.Equal(got.entries, want) {
			t.Fatalf("a history read whose caller ended after its watch delivered every revision = %v, %v, want %v and no error", got.entries, got.err, want)
		}
		select {
		case <-abandon.stopped:
			t.Fatal("the completed history read's watcher's stop returned before its release")
		default:
		}
		bound := fake.Now().Add(bus.AbandonedWatcherDrain)
		if slices.ContainsFunc(fake.Armed(), bound.Equal) {
			t.Fatalf("the drain armed its bound at %v while the completed history read's watcher's stop was held, want it armed once the stop returns", bound)
		}
		testwait.Until(t, "the completed history read's watcher to be read while its stop is held", func() (bool, bool) {
			select {
			case abandon.updates <- fakeEntry{key: "history"}:
				return true, true
			default:
				return false, false
			}
		})
		release()
		wait(t, abandon.stopped, "the completed history read's watcher's stop to return")
		fake.AwaitArmedAt(t, "the drain bound of the completed history read's watcher, armed once its stop returned", bound)
		// Nothing ever closes the watcher's updates, so only the bound ends their read.
		fake.Advance(bus.AbandonedWatcherDrain)
		testwait.Until(t, "the goroutines the completed history read started to return", func() ([]string, bool) {
			children := startedIn(reader, "")
			return children, len(children) == 0
		})
		select {
		case abandon.updates <- fakeEntry{key: "history"}:
			t.Fatal("the completed history read's watcher was still read once its drain bound passed")
		default:
		}
		select {
		case again := <-abandon.reading:
			t.Fatalf("goroutine %d took the completed history read's watcher's updates a second time", again)
		default:
		}
	})
}

type revisionEntry struct {
	fakeEntry
	revision uint64
}

func (e revisionEntry) Revision() uint64 { return e.revision }

// lateWatcher is a real watcher whose create a row held back until the create's context ended
// (heldUntilItsContextEnds). creator is the goroutine the create ran on, and stopped closes at the
// watcher's first stop.
type lateWatcher struct {
	jetstream.KeyWatcher
	creator uint64
	once    sync.Once
	stopped chan struct{}
}

func (w *lateWatcher) Stop() error {
	w.once.Do(func() { close(w.stopped) })
	return w.KeyWatcher.Stop()
}

// heldUntilItsContextEnds is a watch whose create builds a real watcher, hands it to built, and
// returns it only once the create's context has ended: a create the server answered whose answer
// reached the bus only after its wait passed.
func heldUntilItsContextEnds(built chan<- *lateWatcher) watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		late := &lateWatcher{KeyWatcher: watcher, creator: goroutinetest.ID(), stopped: make(chan struct{})}
		built <- late
		<-ctx.Done()
		return late, nil
	}
}

// requestWaitBucket opens the test bucket as clientBucket does, on the connection of a bus client
// of its own, and returns the client's clock (bus.WithClock), a fake the row moves itself, the
// client's request wait (bus.WithRequestWait) and the bucket. The wait is the time left to the
// test's give-up (bustest.AnsweredWait), so the requests the client sends on the wall clock are
// answered, and the bus's own RequestTimeout under -timeout 0, whose waits have no end. The fake
// stands still until the row moves it, so the create's wait ends wait after the fake's start.
func requestWaitBucket(t *testing.T) (*clocktest.Fake, time.Duration, bus.KeyValue) {
	t.Helper()
	fake := bustest.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
	wait := cmp.Or(bustest.AnsweredWait(t), bus.RequestTimeout)
	client := bustest.Client(t, testnats.URL(t), bustest.Answered(t, bus.WithClock(fake), bus.WithRequestWait(wait))...)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	if err != nil {
		t.Fatalf("bucket: %v", err)
	}
	return fake, wait, kv
}
