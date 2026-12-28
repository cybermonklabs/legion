package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	stalledListingDeadline = 200 * time.Millisecond

	walkedAwayClaims   = 200
	walkedAwayHanded   = 15
	walkedAwayDeadline = 150 * time.Millisecond
	walkedAwayCeiling  = walkedAwayClaims / 2
	walkedAwayDrift    = 2
)

func watchRoleBucketThrough(t *testing.T, reg *Registry, watch jetstream.KeyValue) {
	t.Helper()
	reg.kvMu.Lock()
	previous := reg.roleKV
	reg.roleKV = bus.NewKeyValue(previous.Legacy(), watch, previous.Streams())
	reg.kvMu.Unlock()
	t.Cleanup(func() {
		reg.kvMu.Lock()
		defer reg.kvMu.Unlock()
		reg.roleKV = previous
	})
}

type watchMadeKV struct {
	jetstream.KeyValue

	made chan struct{}
	once *sync.Once
}

func (k watchMadeKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err == nil {
		k.once.Do(func() { close(k.made) })
	}
	return watcher, err
}

// If this test fails because it is brittle, delete it.
func TestTheDeregistrationFallbackAnswersItsRequestWhileItsListingIsStillStalled(t *testing.T) {
	t.Parallel()
	const session = "ses_stalled_listing"
	reg, _ := unreadableRoleBucketRegistry(t, session, nil)
	made, stopped := make(chan struct{}), make(chan struct{})
	watchRoleBucketThrough(t, reg, stopSignalledKV{
		KeyValue: watchMadeKV{KeyValue: earlyEndKV{KeyValue: reg.roles().WatchHandle()}, made: made, once: &sync.Once{}},
		stopped:  stopped,
		once:     &sync.Once{},
	})

	clock := clocktest.New(registryClockStart)
	ctx, cancel := clock.WithTimeout(testwait.Context(t), stalledListingDeadline)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := reg.Remove(ctx, session, nil, releasedByItsProcess, nil)
		answered <- err
	}()
	testwait.Receive(t, "the deregistration's listing to make its watch of the bucket", made)
	clock.Advance(stalledListingDeadline)
	err := testwait.Receive(t, "the deregistration to answer once its request's deadline passed", answered)
	select {
	case <-stopped:
		t.Fatalf("the deregistration answered %v only once its listing's scan had ended and stopped its watch, want it answered while the listing still waits: the scan is delivered nothing and its idle bound runs on the registry's timer clock, which nothing moves, so an answer that waited for the scan's end is the fallback waiting for the listing rather than for its request",
			err)
	default:
	}
	t.Logf("the deregistration answered %v at the request's deadline on the case's fake, with the stalled scan's own idle bound, %s, on the registry's timer clock, held still", err, kvwatch.ScanIdleTimeout)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Remove(%s) over a stalled listing answered %v, want the request's own deadline", session, err)
	}
	want := fmt.Sprintf("list the role bucket's keys to release %s's claims:", session)
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("Remove(%s) answered %q, want it to say %q and carry the deadline", session, err, want)
	}
	if _, err := reg.Get(context.Background(), session); err != nil {
		t.Fatalf("read %s's interest record after the refused deregistration: %v, want the record left for the retry", session, err)
	}
}

type pacedWatchKV struct {
	jetstream.KeyValue

	handed chan struct{}
	ended  chan struct{}
	ending sync.Once

	mu        sync.Mutex
	forwarded int
	read      int
}

func newPacedWatchKV(kv jetstream.KeyValue) *pacedWatchKV {
	return &pacedWatchKV{KeyValue: kv, handed: make(chan struct{}, walkedAwayClaims+1), ended: make(chan struct{})}
}

func (k *pacedWatchKV) hand(n int) {
	for range n {
		k.handed <- struct{}{}
	}
}

func (k *pacedWatchKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	paced := &pacedWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry), stopped: make(chan struct{})}
	go func() {
		defer k.ending.Do(func() { close(k.ended) })
		defer close(paced.updates)
		defer bus.DrainWatcher(watcher)
		for {
			var entry jetstream.KeyValueEntry
			select {
			case got, open := <-watcher.Updates():
				if !open {
					return
				}
				entry = got
			case <-paced.stopped:
				return
			}
			if paced.halted() {
				return
			}
			select {
			case <-k.handed:
			case <-paced.stopped:
				return
			}
			if paced.halted() {
				return
			}
			select {
			case paced.updates <- k.scanned(entry):
				k.mu.Lock()
				k.forwarded++
				k.mu.Unlock()
			case <-paced.stopped:
				return
			}
		}
	}()
	return paced, nil
}

func (k *pacedWatchKV) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.forwarded
}

func (k *pacedWatchKV) reads() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.read
}

func (k *pacedWatchKV) scanned(entry jetstream.KeyValueEntry) jetstream.KeyValueEntry {
	if entry == nil {
		return nil
	}
	return &scannedEntry{KeyValueEntry: entry, kv: k}
}

type scannedEntry struct {
	jetstream.KeyValueEntry

	kv   *pacedWatchKV
	once sync.Once
}

func (e *scannedEntry) markRead() {
	e.once.Do(func() {
		e.kv.mu.Lock()
		e.kv.read++
		e.kv.mu.Unlock()
	})
}

func (e *scannedEntry) Bucket() string { e.markRead(); return e.KeyValueEntry.Bucket() }

func (e *scannedEntry) Key() string { e.markRead(); return e.KeyValueEntry.Key() }

func (e *scannedEntry) Value() []byte { e.markRead(); return e.KeyValueEntry.Value() }

func (e *scannedEntry) Revision() uint64 { e.markRead(); return e.KeyValueEntry.Revision() }

func (e *scannedEntry) Created() time.Time { e.markRead(); return e.KeyValueEntry.Created() }

func (e *scannedEntry) Delta() uint64 { e.markRead(); return e.KeyValueEntry.Delta() }

func (e *scannedEntry) Operation() jetstream.KeyValueOp {
	e.markRead()
	return e.KeyValueEntry.Operation()
}

func (k *pacedWatchKV) awaitHanded(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listing to be handed %d entries", n), func() (string, bool) {
		handed := k.count()
		return fmt.Sprintf("handed %d", handed), handed == n
	})
}

type pacedWatcher struct {
	jetstream.KeyWatcher

	updates chan jetstream.KeyValueEntry
	stop    sync.Once
	stopped chan struct{}
}

func (w *pacedWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func (w *pacedWatcher) Stop() error {
	w.stop.Do(func() { close(w.stopped) })
	return w.KeyWatcher.Stop()
}

func (w *pacedWatcher) halted() bool {
	select {
	case <-w.stopped:
		return true
	default:
		return false
	}
}

// If this test fails because it is brittle, delete it.
func TestARoleListingTheRequestWalkedAwayFromStopsReadingTheBucket(t *testing.T) {
	t.Parallel()
	const session = "ses_walked_away"
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, rawInterests := coldRegistry(t, conn)
	roles, holderOf := otherSessionsClaims("walked-away", walkedAwayClaims)
	putRoleClaimsInParallel(t, reg.roles().Legacy(), roles, holderOf, reg.now)
	putInterest(t, rawInterests, Interest{SessionID: session, MachineID: "m1", Topics: []string{"notifications.chat"}}, reg.now)
	seeded, err := reg.roleClaimsUntil(context.Background())
	if err != nil {
		t.Fatalf("list the role bucket's keys before the case's own watch is installed: %v", err)
	}
	if len(seeded) != walkedAwayClaims {
		t.Fatalf("the fixture's bucket holds %d claims, want %d", len(seeded), walkedAwayClaims)
	}
	if err := reg.RoleViewErr(); err == nil {
		t.Fatal("the registry's role claim view can be served, so the deregistration below would never reach the listing")
	}

	t.Run("the listing answers its caller the request's error and no claims", func(t *testing.T) {
		watch := newPacedWatchKV(reg.roles().WatchHandle())
		watchRoleBucketThrough(t, reg, watch)

		clock := clocktest.New(registryClockStart)
		ctx, cancel := clock.WithTimeout(testwait.Context(t), walkedAwayDeadline)
		defer cancel()
		type listing struct {
			claims []scannedRoleClaim
			err    error
		}
		listed := make(chan listing, 1)
		go func() {
			claims, err := reg.roleClaimsUntil(ctx)
			listed <- listing{claims: claims, err: err}
		}()
		watch.hand(walkedAwayHanded)
		watch.awaitHanded(t, walkedAwayHanded)
		clock.Advance(walkedAwayDeadline)
		watch.hand(walkedAwayClaims + 1 - walkedAwayHanded)
		got := testwait.Receive(t, "the listing whose request ended to answer", listed)
		handed, read := watch.count(), watch.reads()
		t.Logf("the listing answered %v, having read %d of the bucket's %d claims, of %d entries the fake had handed it", got.err, read, walkedAwayClaims, handed)

		if !errors.Is(got.err, context.DeadlineExceeded) {
			t.Fatalf("a listing whose request ended answered %d claims and %v, want no claims and the request's deadline", len(got.claims), got.err)
		}
		if got.claims != nil {
			t.Fatalf("the refused listing returned %d claims, want none", len(got.claims))
		}
		if read > walkedAwayCeiling {
			t.Fatalf("the stopped listing had read %d of the bucket's %d claims by the time it answered, want no more than %d: a listing that read most of the bucket after a request that ended %d claims in is one that read past its request",
				read, walkedAwayClaims, walkedAwayCeiling, walkedAwayHanded)
		}
	})

	t.Run("the deregistration's listing stops reading the bucket behind its answer", func(t *testing.T) {
		watch := newPacedWatchKV(reg.roles().WatchHandle())
		watchRoleBucketThrough(t, reg, watch)

		clock := clocktest.New(registryClockStart)
		ctx, cancel := clock.WithTimeout(testwait.Context(t), walkedAwayDeadline)
		defer cancel()
		removed := make(chan error, 1)
		go func() {
			_, err := reg.Remove(ctx, session, nil, releasedByItsProcess, nil)
			removed <- err
		}()
		watch.hand(walkedAwayHanded)
		watch.awaitHanded(t, walkedAwayHanded)
		clock.Advance(walkedAwayDeadline)
		err := testwait.Receive(t, "the deregistration to answer once its request's deadline passed", removed)
		answered, answeredRead := watch.count(), watch.reads()
		t.Logf("the deregistration answered %v, its listing having read %d of the bucket's %d claims, of %d entries the fake had handed it", err, answeredRead, walkedAwayClaims, answered)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Remove(%s) over a listing short of the bucket answered %v, want the request's own deadline", session, err)
		}
		want := fmt.Sprintf("list the role bucket's keys to release %s's claims:", session)
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Remove(%s) answered %q, want it to say %q and carry the deadline", session, err, want)
		}

		watch.hand(walkedAwayClaims + 1 - walkedAwayHanded)
		testwait.Receive(t, "the listing's watch to end, stopped by its scan or at the bucket's end", watch.ended)
		after, afterRead := watch.count(), watch.reads()
		t.Logf("once the listing's watch had ended, the bucket had been read for %d claims, up from %d; the fake had handed %d entries, up from %d, %d of them never read",
			afterRead, answeredRead, after, answered, after-afterRead)
		if afterRead > answeredRead+walkedAwayDrift {
			t.Fatalf("the bucket was read for %d more claims after the deregistration answered (%d, up from %d), want no more than %d: the listing went on scanning the bucket for a caller that has its answer",
				afterRead-answeredRead, afterRead, answeredRead, walkedAwayDrift)
		}
	})
}
