package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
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
