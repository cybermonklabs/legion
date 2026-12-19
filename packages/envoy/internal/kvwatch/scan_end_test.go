package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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

// natsContextWaits counts the subscribing goroutine's children waiting on the watch context.
func natsContextWaits(creator uint64) int {
	n := 0
	for _, trace := range startedIn(creator, "") {
		if strings.Contains(trace, ".(*js).subscribe.func") && strings.Contains(trace, "/js.go:") {
			n++
		}
	}
	return n
}

// A watcher's subscription can end while its scan is under way and its idle wait armed: a watch
// that replaces it stops it, the connection it reads through closes, or End stops it at shutdown.
// Each is done here at the worst moment for nats.go's legacy watcher, with the cache holding the
// scan's first record, so the 256-entry updates buffer is full and nats.go's delivery is parked on
// it holding the watcher's lock. None may panic the process; the idle wait of that scan is
// disarmed, and its callback, run late as an already-started time.AfterFunc callback can be, ends
// nothing: no timed-out warm-up, no re-read; and the goroutine nats.go parks on the watch's context
// is released once the watcher has been stopped or has ended.
func TestASubscriptionEndingMidScanDisarmsTheIdleWaitAndReleasesItsContext(t *testing.T) {
	t.Parallel()
	const records = 600
	for _, test := range []struct {
		name string
		// end ends the subscription of w, whose scan is held, and returns once it has asked for
		// that end. release lets the held record go. client is the bus client whose connection w
		// reads through.
		end func(t *testing.T, w *kvwatch.Watcher, client *bus.Client, uri string, release func())
		// stopped is the terminal error the end leaves, "" for none.
		stopped string
	}{
		{name: "a replacing watch stops it", end: func(t *testing.T, w *kvwatch.Watcher, _ *bus.Client, uri string, release func()) {
			_, other := bucket(t, uri)
			done := make(chan error, 1)
			watching := make(chan uint64, 1)
			// The switch waits for the held apply (applyMu), so the release comes once the watch is
			// parked on it, and the watch stops the replaced watcher while its scan is under way.
			go func() {
				watching <- goroutinetest.ID()
				done <- kvwatch.WatchOn(w, other)
			}()
			id := testwait.Receive(t, "the replacing watch's goroutine id", watching)
			eventually(t, "the replacing watch waiting for the held apply", func() bool { return parkedOnTheApplyLock(id) })
			release()
			if err := testwait.Receive(t, "the replacing watch to return", done); err != nil {
				t.Fatalf("the replacing watch: %v", err)
			}
		}},
		{name: "its connection closes", stopped: "test cache watcher stopped", end: func(t *testing.T, _ *kvwatch.Watcher, client *bus.Client, _ string, release func()) {
			bustest.Close(t, client)
			release()
		}},
		{name: "End stops it at shutdown", end: func(t *testing.T, w *kvwatch.Watcher, _ *bus.Client, _ string, release func()) {
			w.End(testwait.Context(t))
			release()
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			_, seed := bucket(t, uri)
			for i := range records {
				if _, err := seed.Put(fmt.Sprintf("k%04d", i), []byte("v")); err != nil {
					t.Fatalf("put: %v", err)
				}
			}
			client, kv := clientBucket(t, uri)
			ids := make(chan uint64, 1)
			consume := make(chan uint64, 1)
			holdCtx := testwait.Context(t)

			released := make(chan struct{})
			var holdOnce, releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(released) }) }
			into := withApply{seen: newSeen(), before: func(natsgo.KeyValueEntry) {
				holdOnce.Do(func() {
					consume <- goroutinetest.ID()
					select {
					case <-released:
					case <-holdCtx.Done():
					}
				})
			}}
			timers := &pending{}
			now := newClock()
			logger, logged := jsonLogger(t)
			w := kvwatch.New("test cache", scripted(kv, subscribing(ids)).handle(), into, kvwatch.WithAfterFunc(timers.afterFunc()),
				kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatch.WithNow(now.Now), kvwatch.WithStreamProbeInterval(0),
				kvwatch.WithLogger(logger))
			t.Cleanup(w.Stop)
			t.Cleanup(release)
			w.Start()
			creator := testwait.Receive(t, "the subscribing goroutine id", ids)
			consumeID := testwait.Receive(t, "the scan's first record", consume)
			idle := timers.lastIdle(t)
			eventually(t, "nats.go's delivery to park on the full updates buffer", func() bool {
				_, blocked := deliveryBlocked(creator, "")
				return blocked
			})
			if natsContextWaits(creator) == 0 {
				t.Fatal("no goroutine of nats.go's waits on the running watch's context: the release checked below would prove nothing")
			}

			test.end(t, w, client, uri, release)

			testwait.Until(t, "nats.go's goroutine on the ended watch's context to be released", func() (int, bool) {
				n := natsContextWaits(creator)
				return n, n == 0
			})
			if test.stopped != "" {
				testwait.Until(t, "the ended watcher's error", func() (error, bool) {
					err := w.Err()
					return err, err != nil
				})
			}
			if !idle.stopped.Load() {
				t.Fatal("the ended scan's idle wait was left armed")
			}

			// The idle wait's callback runs late, past the timeout, as a time.AfterFunc callback
			// already started when its Stop came would.
			rereads := len(timers.armed(5 * time.Second))
			now.advance(2 * kvwatch.ScanIdleTimeout)
			idle.fire()
			returned(t, "the ended watcher to finish consuming", consumeID)
			if timedOut := matching(logged(), "WARN", "test cache cache warm-up"); len(timedOut) != 0 {
				t.Fatalf("the late idle callback timed the ended scan out: %v", timedOut)
			}
			if got := len(timers.armed(5 * time.Second)); got != rereads {
				t.Fatalf("the late idle callback armed %d re-reads, want none", got-rereads)
			}
			var recorded string
			if err := w.Err(); err != nil {
				recorded = err.Error()
			}
			if recorded != test.stopped {
				t.Fatalf("Err after the end = %q, want %q", recorded, test.stopped)
			}
		})
	}
}

// A key scan returns its completed listing at the nil entry, even under a live caller, or its
// caller's cancellation before that entry, without waiting for the watcher's consumer delete.
// Each row owns a real bucket and stream, a client clock and an abandonKV watch whose Stop is
// held. The completed listing includes a key only the stream's list and leader read can supply.
func TestAScanReturnsWhileItsWatcherStopIsHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		complete bool
	}{
		{name: "a nil entry returns the completed keys under a live caller", complete: true},
		{name: "an ended caller returns cancellation and no partial result"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake, _, kv := requestWaitBucket(t)
			want := putScanKeys(t, kv, "watched", "listed")
			ctx := testwait.Context(t)
			held := len(testConsumers(t, ctx, kv))
			run, end := context.WithCancel(ctx)
			abandon := &abandonKV{
				KeyValue: kv.WatchHandle(),
				stopping: make(chan struct{}),
				release:  make(chan struct{}),
				stopped:  make(chan struct{}),
				reading:  make(chan uint64, 1),
				updates:  make(chan jetstream.KeyValueEntry),
			}
			var releasing sync.Once
			release := func() { releasing.Do(func() { close(abandon.release) }) }
			t.Cleanup(func() {
				end()
				release()
				close(abandon.updates)
			})
			handle := bus.NewKeyValue(kv.Legacy(), abandon, kv.Streams())
			logger, logged := jsonLogger(t)
			visits := make(scanVisits)
			type answer struct {
				scan kvwatch.KeyScan
				err  error
			}
			read := make(chan answer, 1)
			go func() {
				scan, err := kvwatch.ScanExistingKeysOn(run, handle, jetstream.AllKeys, "visit held-stop keys",
					kvwatch.ScanIdleTimeout, fake, logger, visits.visit)
				read <- answer{scan, err}
			}()
			reader := testwait.Receive(t, "the key scan to take its watcher's updates", abandon.reading)
			// Unbuffered sends deliver each entry to the scan itself, before retirement takes over.
			for _, entry := range [...]jetstream.KeyValueEntry{
				revisionEntry{fakeEntry: fakeEntry{key: "watched"}, revision: want["watched"]},
				nil,
			} {
				if entry == nil && !row.complete {
					break
				}
				testwait.Until(t, "the key scan to take each entry of its watch's first delivery", func() (jetstream.KeyValueEntry, bool) {
					select {
					case abandon.updates <- entry:
						return entry, true
					default:
						return entry, false
					}
				})
			}
			if !row.complete {
				end()
			}
			got := testwait.Receive(t, "the key scan to return its result while its watcher's stop is held", read)
			if row.complete {
				if err := run.Err(); err != nil {
					t.Fatalf("the completed scan's caller ended before its result returned: %v", err)
				}
				if got.err != nil || got.scan != (kvwatch.KeyScan{Puts: 2}) || !maps.Equal(visits, want) {
					t.Fatalf("the completed scan returned %+v, %v and visited %v, want 2 puts, 0 markers, no error and %v", got.scan, got.err, visits, want)
				}
			} else {
				if !errors.Is(got.err, context.Canceled) || got.scan != (kvwatch.KeyScan{}) ||
					len(visits) != 1 || visits["watched"] != want["watched"] {
					t.Fatalf("the cancelled scan returned %+v, %v and visited %v, want no completed result, context.Canceled and only watched at revision %d", got.scan, got.err, visits, want["watched"])
				}
			}
			testwait.Receive(t, "the key scan's watcher's stop to start", abandon.stopping)
			select {
			case <-abandon.stopped:
				t.Fatal("the key scan's watcher's stop returned before its release")
			default:
			}
			bound := fake.Now().Add(bus.AbandonedWatcherDrain)
			if slices.ContainsFunc(fake.Armed(), bound.Equal) {
				t.Fatalf("the drain armed its bound at %v while the key scan's watcher's stop was held, want it armed once the stop returns", bound)
			}
			testwait.Until(t, "the key scan's watcher to be read while its stop is held", func() (bool, bool) {
				select {
				case abandon.updates <- fakeEntry{key: "after-the-scan"}:
					return true, true
				default:
					return false, false
				}
			})
			release()
			testwait.Receive(t, "the key scan's watcher's stop to return", abandon.stopped)
			fake.AwaitArmedAt(t, "the key scan's drain bound, armed once its stop returned", bound)
			// Nothing closes these updates until cleanup, so only the existing bound ends the drain.
			fake.Advance(bus.AbandonedWatcherDrain)
			returned(t, "the key scan's caller goroutine to return", reader)
			testwait.Until(t, "the key scan's retirement to join its stop and return", func() ([]string, bool) {
				children := startedIn(reader, "")
				return children, len(children) == 0
			})
			select {
			case abandon.updates <- fakeEntry{key: "after-retirement"}:
				t.Fatal("the key scan's watcher was still read once its drain bound passed")
			default:
			}
			select {
			case again := <-abandon.reading:
				t.Fatalf("goroutine %d took the key scan's watcher's updates a second time", again)
			default:
			}
			testwait.Until(t, "the key scan's consumer to be gone", func() (int, bool) {
				got := len(testConsumers(t, ctx, kv))
				return got, got <= held
			})
			if warnings := matching(logged(), "WARN", "could not stop the visit held-stop keys watch of the bucket"); len(warnings) != 0 {
				t.Fatalf("the key scan logged a stop warning after cleanup: %v", warnings)
			}
		})
	}
}

// A scan run under a ScanStops' Context hands its watcher's Stop to its owner before it returns,
// and the owner's Wait returns once that Stop has returned and the watch's context is cancelled.
// It does not wait for the rest of the retirement, which goes on reading and dropping the stopped
// watcher's updates for up to bus.AbandonedWatcherDrain after the Stop. A scan whose watch closed
// before its end stops nothing, and leaves the owner nothing to wait for.
//
// Each watch is in memory (ownedStopWatch), so the scans and their retirements run whole in a
// testing/synctest bubble, and synctest.Wait says when every other goroutine of the bubble has gone
// as far as it can. The case reads the owner only then, and never waits for a Stop to begin first:
// a retirement that never calls Stop fails at the owner's check, not at a wait. The drain's bound
// runs on the bubble's clock, which moves only while every goroutine of the bubble is blocked, so
// a Wait that returns with the clock where the Stop's release left it did not wait that bound out,
// and the retirement still takes an update after it. The case ends that tail by closing the
// watcher's updates.
func TestAScanStopOwnerJoinsTheStopNotTheDiscardedTail(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		logger := slog.New(slog.DiscardHandler)
		var owner kvwatch.ScanStops
		ctx := owner.Context(context.Background())
		visits := make(scanVisits)

		closed := newOwnedStopWatcher()
		defer closed.end()
		closed.closeUpdates()
		if _, err := kvwatch.ScanWritesSince(ctx, closed.handle(), "owned.>", "read an owned watch that closes early", 1,
			kvwatch.ScanIdleTimeout, logger, visits.visit); err == nil {
			t.Fatal("a scan whose watch closed before its end answered no error")
		}
		if waited := ownerWaited(&owner); !waited {
			t.Fatal("the owner's Wait still waits after its only scan's watch closed before its end, which stops nothing")
		}

		held := newOwnedStopWatcher()
		// Released and closed whether the case passes or fails, a Stop never called included, so
		// no goroutine of the bubble is left blocked.
		defer held.end()
		type answer struct {
			scan kvwatch.KeyScan
			err  error
		}
		scanned := make(chan answer, 1)
		go func() {
			scan, err := kvwatch.ScanWritesSince(ctx, held.handle(), "owned.>", "read an owned watch whose Stop is held", 1,
				kvwatch.ScanIdleTimeout, logger, visits.visit)
			scanned <- answer{scan, err}
		}()
		held.updates <- revisionEntry{fakeEntry: fakeEntry{key: "owned.written"}, revision: 1}
		held.updates <- nil
		got := testwait.Receive(t, "the owned scan to return while its watcher's Stop is held", scanned)
		if got.err != nil || got.scan != (kvwatch.KeyScan{Puts: 1}) || !maps.Equal(visits, scanVisits{"owned.written": 1}) {
			t.Fatalf("the owned scan returned %+v, %v and visited %v, want 1 put, no error and owned.written at revision 1", got.scan, got.err, visits)
		}

		waited := make(chan struct{})
		go func() {
			owner.Wait()
			close(waited)
		}()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatalf("the owner's Wait returned while its scan's watcher's Stop had not returned (that Stop had begun: %t): a caller that drains NATS once Wait returns would race the consumer's delete", held.began())
		default:
		}
		if !held.began() {
			t.Fatal("the owned scan's retirement had not begun its watcher's Stop once every other goroutine of the bubble was blocked")
		}

		released := time.Now()
		held.releaseStop()
		testwait.Receive(t, "the owner's Wait to return once its scan's watcher's Stop returned", waited)
		if late := time.Since(released); late != 0 {
			t.Fatalf("the owner's Wait returned %v after the Stop's release on the bubble's clock, which moves only while every goroutine of the bubble is blocked: it waited out the drain's bound (%v), not the Stop", late, bus.AbandonedWatcherDrain)
		}
		if !held.stopReturned() {
			t.Fatal("the owner's Wait returned before its scan's watcher's Stop returned")
		}
		if held.watchCtx.Err() == nil {
			t.Fatal("the owner's Wait returned before its scan's watch context was cancelled")
		}
		synctest.Wait()
		select {
		case held.updates <- fakeEntry{key: "owned.after-the-stop"}:
		default:
			t.Fatal("the owned scan's retirement no longer read its stopped watcher's updates once the owner's Wait had returned, want it reading them until they close or its drain's bound passes")
		}
		held.closeUpdates()
		synctest.Wait()
		if waited := ownerWaited(&owner); !waited {
			t.Fatal("the owner's Wait waits again once its scan's retirement has ended")
		}
	})
}

// ownerWaited reports whether owner's Wait has returned once every other goroutine of the bubble
// has gone as far as it can.
func ownerWaited(owner *kvwatch.ScanStops) bool {
	waited := make(chan struct{})
	go func() {
		owner.Wait()
		close(waited)
	}()
	synctest.Wait()
	select {
	case <-waited:
		return true
	default:
		return false
	}
}

// ownedStopWatcher is the one watcher of an in-memory watch (ownedStopWatch): its updates are the
// case's to send, unbuffered, so a send that does not block is one a reader took, and its Stop
// returns only once the case releases it (releaseStop). watchCtx is the context the scan watched
// under. Unlike nats.go's, a Stop here closes no updates: the case closes them (closeUpdates).
type ownedStopWatcher struct {
	updates  chan jetstream.KeyValueEntry
	watchCtx context.Context

	entered   chan struct{}
	entering  sync.Once
	release   chan struct{}
	releasing sync.Once
	returned  chan struct{}
	closing   sync.Once
}

func newOwnedStopWatcher() *ownedStopWatcher {
	return &ownedStopWatcher{
		updates:  make(chan jetstream.KeyValueEntry),
		entered:  make(chan struct{}),
		release:  make(chan struct{}),
		returned: make(chan struct{}),
	}
}

// handle is a bucket handle whose one watch hands out w, on no connection.
func (w *ownedStopWatcher) handle() bus.KeyValue {
	return bus.NewKeyValue(bucketNameOnly{}, ownedStopWatch{watcher: w}, nil)
}

func (w *ownedStopWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func (w *ownedStopWatcher) Stop() error {
	w.entering.Do(func() { close(w.entered) })
	<-w.release
	close(w.returned)
	return nil
}

// began reports whether w's Stop has been called.
func (w *ownedStopWatcher) began() bool {
	select {
	case <-w.entered:
		return true
	default:
		return false
	}
}

// stopReturned reports whether w's Stop has returned.
func (w *ownedStopWatcher) stopReturned() bool {
	select {
	case <-w.returned:
		return true
	default:
		return false
	}
}

func (w *ownedStopWatcher) releaseStop() { w.releasing.Do(func() { close(w.release) }) }

func (w *ownedStopWatcher) closeUpdates() { w.closing.Do(func() { close(w.updates) }) }

// end releases w's Stop and closes its updates, which ends any retirement still reading them.
func (w *ownedStopWatcher) end() {
	w.releaseStop()
	w.closeUpdates()
}

// ownedStopWatch is the jetstream side of an ownedStopWatcher's handle: its watch records the
// context it was made under and hands out the watcher.
type ownedStopWatch struct {
	jetstream.KeyValue
	watcher *ownedStopWatcher
}

func (k ownedStopWatch) Watch(ctx context.Context, _ string, _ ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	k.watcher.watchCtx = ctx
	return k.watcher, nil
}

// bucketNameOnly is the legacy side of an ownedStopWatcher's handle, of which a watch asks only
// the bucket's name. Any other call reaches the nil handle it embeds, and panics.
type bucketNameOnly struct {
	natsgo.KeyValue
}

func (bucketNameOnly) Bucket() string { return testBucketName }

// A certified scan ends at its caller's deadline, while its watch context outlives that deadline
// until the explicit Stop its owner joins: a cancelled watch would let nats.go delete the
// consumer outside that join.
func TestACertifiedScanKeepsItsDeadlineWhileItsOwnerJoinsStop(t *testing.T) {
	t.Parallel()
	fake, _, kv := requestWaitBucket(t)
	reference, err := kv.ReadStreamState(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	held := &heldCertifiedScan{KeyValue: kv.WatchHandle(), reading: make(chan struct{}),
		stopping: make(chan struct{}), release: make(chan struct{})}
	handle := bus.NewKeyValue(kv.Legacy(), held, kv.Streams())
	ctx, cancel := fake.WithTimeout(testwait.Context(t), bus.RequestTimeout)
	var owner kvwatch.ScanStops
	type result struct {
		scan kvwatch.KeyScan
		err  error
	}
	returned := make(chan result, 1)
	scanDone := make(chan struct{})
	var released sync.Once
	release := func() { released.Do(func() { close(held.release) }) }
	t.Cleanup(func() {
		cancel()
		release()
		testwait.Receive(t, "the certified scan to return during cleanup", scanDone)
		owner.Wait()
	})
	idle := clocktest.New(fake.Now())
	go func() {
		defer close(scanDone)
		scan, err := kvwatch.ScanExistingRecords(owner.Context(ctx), handle, jetstream.AllKeys,
			"held certified scan", kvwatch.ScanIdleTimeout, idle, slog.New(slog.DiscardHandler),
			func(kvwatch.Entry) error { return nil }, kvwatch.ScanCertified(reference))
		returned <- result{scan: scan, err: err}
	}()
	testwait.Receive(t, "the certified scan's first delivery to wait", held.reading)
	fake.Advance(bus.RequestTimeout)
	answer := testwait.Receive(t, "the scan to end at its original deadline", returned)
	if !errors.Is(answer.err, context.DeadlineExceeded) || answer.scan != (kvwatch.KeyScan{}) {
		t.Fatalf("the expired scan returned %+v (%v), want no completed scan and its original deadline", answer.scan, answer.err)
	}
	testwait.Receive(t, "the expired scan's explicit Stop", held.stopping)
	contexts := held.watchContexts()
	if len(contexts) == 0 {
		t.Fatal("the certified scan opened no watch")
	}
	for i, ctx := range contexts {
		if err := ctx.Err(); err != nil {
			t.Fatalf("watch %d's context ended before its explicit Stop returned: %v", i, err)
		}
	}
	release()
	owner.Wait()
	for i, ctx := range contexts {
		if err := ctx.Err(); err != context.Canceled {
			t.Fatalf("watch %d's context after the owner's join = %v, want canceled", i, err)
		}
	}
}

type heldCertifiedScan struct {
	jetstream.KeyValue
	mu       sync.Mutex
	contexts []context.Context
	reading  chan struct{}
	readOnce sync.Once
	stopping chan struct{}
	stopOnce sync.Once
	release  chan struct{}
}

func (k *heldCertifiedScan) watchContexts() []context.Context {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.contexts)
}

func (k *heldCertifiedScan) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.contexts = append(k.contexts, ctx)
	k.mu.Unlock()
	return &heldCertifiedWatcher{KeyWatcher: watcher, held: k, updates: make(chan jetstream.KeyValueEntry)}, nil
}

type heldCertifiedWatcher struct {
	jetstream.KeyWatcher
	held    *heldCertifiedScan
	updates chan jetstream.KeyValueEntry
}

func (w *heldCertifiedWatcher) Updates() <-chan jetstream.KeyValueEntry {
	w.held.readOnce.Do(func() { close(w.held.reading) })
	return w.updates
}

func (w *heldCertifiedWatcher) Stop() error {
	w.held.stopOnce.Do(func() { close(w.held.stopping) })
	<-w.held.release
	err := w.KeyWatcher.Stop()
	close(w.updates)
	return err
}
