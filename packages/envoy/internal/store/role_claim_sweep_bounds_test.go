package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A deregistration whose role claim view cannot be served falls back to a scan of the whole role
// bucket, and that scan has an idle bound of its own measured in seconds (kvwatch.ScanIdleTimeout,
// 10 s, on the registry's timer clock). The request waiting for it has a budget measured in
// hundreds of milliseconds, and the fallback must answer within the request's: an HTTP handler
// that waits out the scan's instead is the 503 this issue was filed on, and the answer the caller
// is still owed is the one the route reports.
//
// The watch here delivers no entry at all, which is what makes this case about bus.Bounded and
// nothing else: the scan sits inside kvwatch.scanFirstDelivery, through drainScan, with an empty
// channel, so roleClaimsUntil's visit function never runs and the scan's own stop cannot fire. Nor
// does its idle bound end it during the case: that bound runs on the registry's timer clock, which
// unreadableRoleBucketRegistry's registry (coldRegistry) holds still. So the only thing that can answer
// this deregistration is the bound its caller holds, on the request's deadline, which is on the
// case's own fake. Run the listing as r.roleClaimsUntil(ctx) with no bus.Bounded around it and
// Remove does not answer at all, so the case's wait for its answer gives up (testwait.Receive); in
// production it would answer after the scan's 10 s, with the scan's timeout rather than the
// request's deadline, and only once the scan had ended, which stops its watch. So the case moves
// its fake clock past the request's deadline once the listing has made its watch, and the answer
// must come with that watch still running. The stalled scan does not outlive the test: the
// registry's connection closes at cleanup (unreadableRoleBucketRegistry), which closes the real
// watcher's updates, so the stalled watcher closes its own (earlyEndKV) and the scan ends on that.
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

// A listing whose request has ended must stop reading the bucket, not finish the scan for a
// caller that is gone. The scan has a context of its own (kvwatch.ScanExistingKeys builds one),
// so nothing outside it ends it: roleClaimsUntil's visit function returns ctx.Err() at the first
// key it is handed once the request is over, which ends the scan and has it stop and drain its
// watcher. Left running, it holds an ordered consumer and appends to a map nobody reads until
// the bucket's last key arrives or its 10 s idle bound elapses - against a bucket already too far
// behind to serve the claim view, which is the only reason this listing runs at all - while the
// client's retry starts a second scan of the whole thing.
//
// The watch here hands the scan the bucket one claim at a time, each only once the case has let
// it (pacedWatchKV): walkedAwayHanded claims while the request runs, and, once the case has moved
// the request past its deadline on the case's fake clock, the rest of the bucket. So the scan's
// visit function runs on every entry it reads, and a scan that stops itself reads at most one
// more claim once its request has ended, the one it refuses, where one that does not reads the
// whole bucket. Its retirement can still take a few more entries from the fake while its stop
// runs, and drops them unread, so the fake counts what the scan read apart from what it forwarded
// (pacedWatchKV).
//
// The two subtests hold the two halves of that, and each is driven the only way that can hold
// its half. Called directly, roleClaimsUntil answers its own caller, so the answer is the half a
// direct call holds - the request's error and no claims - and the listing's scan is over by the
// time that call returns. Retirement may still read and drop raw entries without processing
// them, so the ceiling counts claims the scan read, not entries forwarded during retirement.
// Through a deregistration, which is the production shape, the listing runs inside
// bus.Bounded, which answers its caller at the request's end and leaves the listing's goroutine
// running behind that answer: there the answer says nothing about the bucket, and what the scan
// reads after it is the whole question the scan's own stop exists for. That is read once the
// fake's forwarding has ended, which it does only as the listing's scan ends: stopped by the
// scan's own stop, or at the bucket's end for a listing that read it all.
//
// Delete the ctx.Err() check in roleClaimsUntil and each subtest fails on its own half. The
// direct call reads the bucket to its end and answers all walkedAwayClaims claims and no error,
// so its error, its claims and its ceiling all fail. The deregistration still answers at its
// deadline, because bus.Bounded answers it, and its listing goes on reading the bucket behind
// that answer, so what fails there is the check after the answer.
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
