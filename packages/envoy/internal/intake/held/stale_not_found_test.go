//go:build unix

package held

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Like heldReadBarrier, this holds actual leader replies, including a delete
// marker that GetFromLeader will report as not found and that a refresh scan
// reads as the message NextFromLeader answers. Other reads keep running.
type heldMissingReplyBarrier struct {
	nats.KeyValue
	kv                                 bus.KeyValue
	key                                string
	missing, preparation               chan struct{}
	releaseMissing, releasePreparation chan struct{}
	heldMissing, heldPreparation       atomic.Bool
}

func (b *heldMissingReplyBarrier) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	entry, err := b.kv.NewestFromLeader(ctx, key)
	if key != b.key {
		return entry, err
	}
	var release <-chan struct{}
	if (errors.Is(err, nats.ErrKeyNotFound) || err == nil && entry.Operation() != nats.KeyValuePut) && b.heldMissing.CompareAndSwap(false, true) {
		close(b.missing)
		release = b.releaseMissing
	} else if err == nil && entry.Operation() == nats.KeyValuePut && b.heldMissing.Load() && b.heldPreparation.CompareAndSwap(false, true) {
		close(b.preparation)
		release = b.releasePreparation
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return entry, err
}

func (b *heldMissingReplyBarrier) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	entry, err := b.kv.NextFromLeader(ctx, filter, seq)
	if err != nil || entry.Key() != b.key || entry.Operation() == nats.KeyValuePut || !b.heldMissing.CompareAndSwap(false, true) {
		return entry, err
	}
	close(b.missing)
	select {
	case <-b.releaseMissing:
		return entry, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestStaleNotFoundPreservesNewerHeldScheduling(t *testing.T) {
	for _, row := range []string{"refresh during publication", "refresh after completed write", "prepare after newer refresh"} {
		t.Run(row, func(t *testing.T) {
			rig := intaketest.NewRig(t)
			client := bustest.HeldClient(t, rig.URL, bus.WithStreamMessageReads(),
				bus.WithEnvironment(func(string) (string, bool) { return "", false }))
			kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
			if err != nil {
				t.Fatal(err)
			}
			clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			d := intaketest.Delivery(delivery.GitHub, "stale-not-found", nil)
			key := Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest))
			id, _ := identify(key)
			barrier := &heldMissingReplyBarrier{KeyValue: kv.Legacy(), kv: kv, key: key,
				missing: make(chan struct{}), preparation: make(chan struct{}),
				releaseMissing: make(chan struct{}), releasePreparation: make(chan struct{})}
			store, err := Open(bus.NewKeyValue(barrier, kv.WatchHandle(), kv.Streams()), clk)
			if err != nil {
				t.Fatal(err)
			}
			if written, err := store.Hold(t.Context(), d, ReasonRefused); err != nil || !written {
				t.Fatalf("initial hold: written=%v, %v", written, err)
			}
			original, err := store.read(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			// A peer deletes the durable record without touching this store's
			// local mutation epoch. Its marker remains in the subject listing.
			if err := kv.DeleteExact(key, original.revision); err != nil {
				t.Fatal(err)
			}
			clk.Advance(Backoff(0) + time.Nanosecond)
			ctx, cancel := context.WithCancel(t.Context())
			releaseMissing := sync.OnceFunc(func() { close(barrier.releaseMissing) })
			releasePreparation := sync.OnceFunc(func() { close(barrier.releasePreparation) })
			var tasks sync.WaitGroup
			defer func() {
				cancel()
				releaseMissing()
				releasePreparation()
				testwait.Returns(t, "all held interleavings joined", tasks.Wait)
			}()

			assertHint := func(revision uint64, due time.Time, state uint8) {
				t.Helper()
				store.mu.Lock()
				h, live := store.index.find(id)
				var got indexEntry
				if live {
					got = *store.index.entry(h)
				}
				store.mu.Unlock()
				if !live || got.revision != revision || got.due != exact(due) || got.state != state || (got.position != 0) != (state == queued) {
					t.Fatalf("newer revision/state/due lost: live=%v revision=%d state=%d due=%v position=%d; want revision=%d state=%d due=%v",
						live, got.revision, got.state, got.due.time(), got.position, revision, state, due)
				}
			}
			writeSuccessor := func() storedRecord {
				t.Helper()
				peer, err := Open(kv, clk)
				if err != nil {
					t.Fatal(err)
				}
				if written, err := peer.Hold(ctx, d, ReasonPublishDenied); err != nil || !written {
					t.Fatalf("peer successor: written=%v, %v", written, err)
				}
				receipt := intaketest.Identity(t, d.Route, d.SenderID, d.Digest)
				if err := peer.SetNextTry(ctx, receipt, original.NextTry.Add(time.Nanosecond)); err != nil {
					t.Fatal(err)
				}
				r, err := peer.read(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if r.revision <= original.revision || r.NextTry.Equal(original.NextTry) {
					t.Fatal("the peer did not install a distinct newer revision and due time")
				}
				return r
			}

			if row == "prepare after newer refresh" {
				owner, err := store.beginOwner()
				if err != nil {
					t.Fatal(err)
				}
				defer store.endOwner(owner)
				c, ok := store.claimNext(owner, id.route, clk.Now())
				if !ok {
					t.Fatal("the original due hint was not claimable")
				}
				done := make(chan error, 1)
				tasks.Go(func() {
					_, ready, err := store.prepare(ctx, c, clk)
					if ready {
						err = errors.New("a not-found preparation was credited as started")
					}
					done <- err
				})
				testwait.Receive(t, "the preparation's actual not-found leader result", barrier.missing)
				assertHint(original.revision, original.NextTry, claimed)
				successor := writeSuccessor()
				releasePreparation()
				if err := store.refreshRoute(ctx, id.route); err != nil {
					t.Fatal(err)
				}
				assertHint(successor.revision, successor.NextTry, claimed)
				releaseMissing()
				if err := testwait.Receive(t, "the stale preparation reconciled", done); err != nil {
					t.Fatal(err)
				}
				assertHint(successor.revision, successor.NextTry, claimed)
				store.releaseClaim(c)
				assertHint(successor.revision, successor.NextTry, queued)
				next, ok := store.claimNext(owner, id.route, clk.Now())
				if !ok {
					t.Fatal("the successor was no longer eligible after the stale preparation")
				}
				r, ready, err := store.prepare(ctx, next, clk)
				if err != nil || !ready || r.revision != successor.revision || !r.NextTry.Equal(successor.NextTry) {
					t.Fatalf("successor preparation: ready=%v revision=%d due=%v, %v", ready, r.revision, r.NextTry, err)
				}
				assertHint(successor.revision, successor.NextTry, started)
				store.releaseClaim(next)
				return
			}

			refreshDone := make(chan error, 1)
			tasks.Go(func() { refreshDone <- store.refreshRoute(ctx, id.route) })
			testwait.Receive(t, "the refresh's actual not-found leader result", barrier.missing)
			successor := writeSuccessor()
			state, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.IntakeStateBucket)
			if err != nil {
				t.Fatal(err)
			}
			l, err := lease.New(lease.Config{State: state, Name: LeaseName, Holder: t.Name(), Term: LeaseTerm, Clock: clk})
			if err != nil {
				t.Fatal(err)
			}
			published := make(chan delivery.Delivery, 2)
			publicationRelease := make(chan struct{})
			releasePublication := sync.OnceFunc(func() { close(publicationRelease) })
			defer releasePublication()
			admissionEntered := make(chan struct{})
			admissionGate := admission.NewGate(1)
			admissionGate.Pause()
			releaseAdmission := sync.OnceFunc(admissionGate.Resume)
			defer releaseAdmission()
			var admitted sync.Once
			timer, err := NewTimer(TimerConfig{Store: store, Lease: l, Clock: clk, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
				Admit: func(ctx context.Context, route delivery.Route, due time.Time, gotKey string) (Admission, error) {
					if route != d.Route || due.Before(original.NextTry) || gotKey != key {
						return nil, errors.New("admission received the wrong held claim")
					}
					ticket, err := admissionGate.Queue(ctx, due, gotKey)
					if err == nil {
						admitted.Do(func() { close(admissionEntered) })
					}
					return ticket, err
				},
				Publish: func(ctx context.Context, d delivery.Delivery) error {
					published <- d
					select {
					case <-publicationRelease:
						return bus.ErrRefused
					case <-ctx.Done():
						return ctx.Err()
					}
				}})
			if err != nil {
				t.Fatal(err)
			}
			// The separately running scan is the refresh under test. Do not
			// let Pass replace it with a fresh scan that could hide a lost hint.
			ProofMarkRefreshed(timer, clk.Now())
			type passResult struct {
				report Report
				err    error
			}
			passDone := make(chan passResult, 1)
			tasks.Go(func() { report, err := timer.Pass(ctx); passDone <- passResult{report, err} })
			testwait.Receive(t, "the successor reached admission", admissionEntered)
			assertHint(original.revision, original.NextTry, claimed)
			if waiting := timer.Waiting(d.Route); len(waiting) != 1 || waiting[0].Key != key {
				t.Fatalf("an admission-blocked claim was credited as started: %v", waiting)
			}
			select {
			case <-published:
				t.Fatal("publication started before admission")
			default:
			}
			releaseAdmission()
			testwait.Receive(t, "the successor's actual preparation read", barrier.preparation)
			assertHint(original.revision, original.NextTry, claimed)
			if waiting := timer.Waiting(d.Route); len(waiting) != 1 || waiting[0].Key != key {
				t.Fatalf("a preparation still awaiting its leader result was credited as started: %v", waiting)
			}
			select {
			case <-published:
				t.Fatal("publication started before preparation finished")
			default:
			}
			releasePreparation()
			if got := testwait.Receive(t, "the successor reached publication", published); got.SenderID != d.SenderID {
				t.Fatal("publication received the wrong delivery")
			}
			assertHint(successor.revision, successor.NextTry, started)
			if waiting := timer.Waiting(d.Route); len(waiting) != 0 {
				t.Fatalf("a started publication was still waiting: %v", waiting)
			}
			finishPass := func() storedRecord {
				t.Helper()
				releasePublication()
				result := testwait.Receive(t, "the publication and retry write completed", passDone)
				if result.err != nil || !result.report.Leased || result.report.Tried != 1 || result.report.Published != 0 {
					t.Fatalf("first pass: %+v, %v", result.report, result.err)
				}
				r, err := store.read(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if r.revision <= successor.revision || !r.NextTry.Equal(clk.Now().Add(Backoff(1))) {
					t.Fatalf("retry did not complete its newer write: revision=%d due=%v", r.revision, r.NextTry)
				}
				return r
			}
			expected := successor
			wantState := started
			if row == "refresh after completed write" {
				expected = finishPass()
				wantState = queued
			}
			releaseMissing()
			if err := testwait.Receive(t, "the stale refresh reconciled", refreshDone); err != nil {
				t.Fatal(err)
			}
			assertHint(expected.revision, expected.NextTry, wantState)
			if wantState == started {
				expected = finishPass()
			}
			assertHint(expected.revision, expected.NextTry, queued)
			clk.Advance(expected.NextTry.Sub(clk.Now()) - time.Nanosecond)
			if report, err := timer.Pass(ctx); err != nil || report.Tried != 0 {
				t.Fatalf("successor started before its due time: %+v, %v", report, err)
			}
			clk.Advance(time.Nanosecond)
			if report, err := timer.Pass(ctx); err != nil || report.Tried != 1 {
				t.Fatalf("successor was not eligible at its due time without another refresh: %+v, %v", report, err)
			}
			testwait.Receive(t, "the next due attempt actually published", published)
		})
	}

	for _, row := range []string{
		"refresh read released after prepare absence",
		"prepare read released after refresh absence",
		"out-of-order refresh completions",
		"pending local retry racing late refresh",
		"completed local retry racing late refresh",
		"pending local remove racing late refresh",
		"completed local remove racing late refresh",
	} {
		t.Run(row, func(t *testing.T) {
			rig := intaketest.NewRig(t)
			client := bustest.HeldClient(t, rig.URL, bus.WithStreamMessageReads(),
				bus.WithEnvironment(func(string) (string, bool) { return "", false }))
			kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
			if err != nil {
				t.Fatal(err)
			}
			clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			d := intaketest.Delivery(delivery.GitHub, "fence-"+row, nil)
			key := Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest))
			id, _ := identify(key)
			barrier := &heldOperationBarrier{
				KeyValue:      kv.Legacy(),
				kv:            kv,
				key:           key,
				putPaused:     make(chan struct{}),
				releasePut:    make(chan struct{}),
				updatePaused:  make(chan struct{}),
				releaseUpdate: make(chan struct{}),
				deletePaused:  make(chan struct{}),
				releaseDelete: make(chan struct{}),
			}
			store, err := Open(bus.NewKeyValue(barrier, barrier.watching(kv.WatchHandle()), kv.Streams()), clk)
			if err != nil {
				t.Fatal(err)
			}
			if written, err := store.Hold(t.Context(), d, ReasonRefused); err != nil || !written {
				t.Fatalf("initial hold: written=%v, %v", written, err)
			}
			original, err := store.read(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			releasePut := sync.OnceFunc(func() { close(barrier.releasePut) })
			releaseUpdate := sync.OnceFunc(func() { close(barrier.releaseUpdate) })
			releaseDelete := sync.OnceFunc(func() { close(barrier.releaseDelete) })
			var tasks sync.WaitGroup
			defer func() {
				cancel()
				releasePut()
				releaseUpdate()
				releaseDelete()
				testwait.Returns(t, "all fence interleavings joined", tasks.Wait)
			}()

			assertHint := func(revision uint64, due time.Time, state uint8, wantReason string) {
				t.Helper()
				store.mu.Lock()
				h, live := store.index.find(id)
				var got indexEntry
				if live {
					got = *store.index.entry(h)
				}
				store.mu.Unlock()
				if !live || got.revision != revision || got.due != exact(due) || got.state != state || (got.position != 0) != (state == queued) || got.reason != reasonClass(wantReason) {
					t.Fatalf("hint mismatch: live=%v revision=%d state=%d reason=%d due=%v position=%d; want revision=%d state=%d reason=%d due=%v",
						live, got.revision, got.state, got.reason, got.due.time(), got.position, revision, state, reasonClass(wantReason), due)
				}
			}
			assertAbsent := func() {
				t.Helper()
				store.mu.Lock()
				h, live := store.index.find(id)
				var got indexEntry
				if live {
					got = *store.index.entry(h)
				}
				total := store.index.live
				store.mu.Unlock()
				if live || total != 0 {
					t.Fatalf("deleted/pending key must stay absent: live=%v total=%d revision=%d state=%d due=%v",
						live, total, got.revision, got.state, got.due.time())
				}
			}
			newTimer := func() (*Timer, chan delivery.Delivery) {
				t.Helper()
				stateKV, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.IntakeStateBucket)
				if err != nil {
					t.Fatal(err)
				}
				l, err := lease.New(lease.Config{State: stateKV, Name: LeaseName, Holder: t.Name(), Term: LeaseTerm, Clock: clk})
				if err != nil {
					t.Fatal(err)
				}
				published := make(chan delivery.Delivery, 4)
				timer, err := NewTimer(TimerConfig{
					Store:  store,
					Lease:  l,
					Clock:  clk,
					Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
					Publish: func(_ context.Context, d delivery.Delivery) error {
						published <- d
						return bus.ErrRefused
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				ProofMarkRefreshed(timer, clk.Now())
				return timer, published
			}
			assertDueBoundary := func(timer *Timer, published chan delivery.Delivery, due time.Time) {
				t.Helper()
				clk.Set(due.Add(-time.Nanosecond))
				ProofMarkRefreshed(timer, clk.Now())
				if report, err := timer.Pass(ctx); err != nil || report.Tried != 0 {
					t.Fatalf("record fired before its due time (%v): %+v, %v", due, report, err)
				}
				clk.Set(due)
				ProofMarkRefreshed(timer, clk.Now())
				if report, err := timer.Pass(ctx); err != nil || report.Tried != 1 {
					t.Fatalf("record did not fire at its due time (%v): %+v, %v", due, report, err)
				}
				if got := testwait.Receive(t, "due publication", published); got.SenderID != d.SenderID {
					t.Fatalf("published wrong delivery %q, want %q", got.SenderID, d.SenderID)
				}
			}

			switch row {
			case "refresh read released after prepare absence":
				clk.Advance(Backoff(0) + time.Nanosecond)
				barrier.pauseFirstPut.Store(true)
				refreshDone := make(chan error, 1)
				tasks.Go(func() { refreshDone <- store.refreshRoute(ctx, id.route) })
				testwait.Receive(t, "refresh paused after reading put", barrier.putPaused)
				// A peer deletes the durable key without touching this store's local write epoch.
				if err := kv.DeleteExact(key, original.revision); err != nil {
					t.Fatal(err)
				}
				owner, err := store.beginOwner()
				if err != nil {
					t.Fatal(err)
				}
				c, ok := store.claimNext(owner, id.route, clk.Now())
				if !ok {
					t.Fatal("original hint was not claimable")
				}
				_, ready, err := store.prepare(ctx, c, clk)
				if err != nil || ready {
					t.Fatalf("prepare on deleted key: ready=%v, err=%v", ready, err)
				}
				store.releaseClaim(c)
				assertAbsent()
				releasePut()
				if err := testwait.Receive(t, "paused refresh completed", refreshDone); err != nil {
					t.Fatal(err)
				}
				assertAbsent()
				if _, ok := store.claimNext(owner, id.route, clk.Now()); ok {
					t.Fatal("deleted key became claimable after stale refresh resumed")
				}
				store.endOwner(owner)
				timer, published := newTimer()
				if report, err := timer.Pass(ctx); err != nil || report.Tried != 0 {
					t.Fatalf("deleted key was tried after stale refresh resumed: %+v, %v", report, err)
				}
				if waiting := timer.Waiting(d.Route); len(waiting) != 0 {
					t.Fatalf("deleted key remained waiting: %v", waiting)
				}
				select {
				case got := <-published:
					t.Fatalf("deleted key published %q", got.SenderID)
				default:
				}

			case "prepare read released after refresh absence":
				clk.Advance(Backoff(0) + time.Nanosecond)
				owner, err := store.beginOwner()
				if err != nil {
					t.Fatal(err)
				}
				c, ok := store.claimNext(owner, id.route, clk.Now())
				if !ok {
					t.Fatal("original hint was not claimable")
				}
				barrier.pauseFirstPut.Store(true)
				type prepResult struct {
					ready bool
					err   error
				}
				prepDone := make(chan prepResult, 1)
				tasks.Go(func() {
					_, ready, err := store.prepare(ctx, c, clk)
					prepDone <- prepResult{ready: ready, err: err}
				})
				testwait.Receive(t, "prepare paused after reading put", barrier.putPaused)
				if err := kv.DeleteExact(key, original.revision); err != nil {
					t.Fatal(err)
				}
				if err := store.refreshRoute(ctx, id.route); err != nil {
					t.Fatal(err)
				}
				assertAbsent()
				releasePut()
				res := testwait.Receive(t, "paused prepare completed", prepDone)
				if res.err != nil {
					t.Fatal(res.err)
				}
				if res.ready {
					t.Fatal("stale prepare started publication after refresh observed absence")
				}
				store.releaseClaim(c)
				assertAbsent()
				if _, ok := store.claimNext(owner, id.route, clk.Now()); ok {
					t.Fatal("deleted key became claimable after stale prepare resumed")
				}
				store.endOwner(owner)
				timer, published := newTimer()
				if report, err := timer.Pass(ctx); err != nil || report.Tried != 0 {
					t.Fatalf("deleted key was tried after stale prepare resumed: %+v, %v", report, err)
				}
				if waiting := timer.Waiting(d.Route); len(waiting) != 0 {
					t.Fatalf("deleted key remained waiting: %v", waiting)
				}
				select {
				case got := <-published:
					t.Fatalf("deleted key published %q", got.SenderID)
				default:
				}

			case "out-of-order refresh completions":
				barrier.pauseFirstPut.Store(true)
				refreshDone := make(chan error, 1)
				tasks.Go(func() { refreshDone <- store.refreshRoute(ctx, id.route) })
				testwait.Receive(t, "older refresh read paused after put", barrier.putPaused)
				// A peer replaces the key with a newer revision, different reason, and
				// later due time without touching this store's local write epoch.
				if err := kv.DeleteExact(key, original.revision); err != nil {
					t.Fatal(err)
				}
				peer, err := Open(kv, clk)
				if err != nil {
					t.Fatal(err)
				}
				if written, err := peer.Hold(ctx, d, ReasonPublishDenied); err != nil || !written {
					t.Fatalf("peer successor: written=%v, %v", written, err)
				}
				receipt := intaketest.Identity(t, d.Route, d.SenderID, d.Digest)
				newerDue := original.NextTry.Add(5 * time.Second)
				if err := peer.SetNextTry(ctx, receipt, newerDue); err != nil {
					t.Fatal(err)
				}
				newer, err := peer.read(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				// Merge the newer revision first via prepare (at original.NextTry + 1ns,
				// so original is due, newer is NOT due, and epoch stays unchanged).
				clk.Set(original.NextTry.Add(time.Nanosecond))
				owner, err := store.beginOwner()
				if err != nil {
					t.Fatal(err)
				}
				c, ok := store.claimNext(owner, id.route, clk.Now())
				if !ok {
					t.Fatal("original hint was not claimable")
				}
				_, ready, err := store.prepare(ctx, c, clk)
				if err != nil || ready {
					t.Fatalf("prepare of newer non-due record: ready=%v, err=%v", ready, err)
				}
				store.releaseClaim(c)
				store.endOwner(owner)
				assertHint(newer.revision, newer.NextTry, queued, ReasonPublishDenied)
				// Now release the older refresh completion (original revision).
				releasePut()
				if err := testwait.Receive(t, "older refresh completion reconciled", refreshDone); err != nil {
					t.Fatal(err)
				}
				assertHint(newer.revision, newer.NextTry, queued, ReasonPublishDenied)
				timer, published := newTimer()
				assertDueBoundary(timer, published, newer.NextTry)

			case "pending local retry racing late refresh":
				// Discard the index via a cancelled refresh so the slot is absent
				// while the durable record still exists at original.revision.
				cancelled, stopCancelled := context.WithCancel(ctx)
				stopCancelled()
				if err := store.refreshRoute(cancelled, id.route); !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled refresh: %v", err)
				}
				assertAbsent()
				clk.Set(original.NextTry.Add(time.Nanosecond))
				barrier.pauseUpdate.Store(true)
				retryDone := make(chan error, 1)
				tasks.Go(func() { retryDone <- store.retry(ctx, original) })
				testwait.Receive(t, "local retry paused inside beginWrite/Update", barrier.updatePaused)
				// While local retry is pending (odd shard epoch), refresh reads the old
				// durable revision and must NOT insert it into the index.
				if err := store.refreshRoute(ctx, id.route); err != nil {
					t.Fatal(err)
				}
				assertAbsent()
				timer, published := newTimer()
				if report, err := timer.Pass(ctx); err != nil || report.Tried != 0 {
					t.Fatalf("stale record fired while local retry was pending: %+v, %v", report, err)
				}
				releaseUpdate()
				if err := testwait.Receive(t, "local retry finished", retryDone); err != nil {
					t.Fatal(err)
				}
				retried, err := store.read(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				assertHint(retried.revision, retried.NextTry, queued, ReasonRefused)
				assertDueBoundary(timer, published, retried.NextTry)

			case "completed local retry racing late refresh":
				barrier.pauseFirstPut.Store(true)
				refreshDone := make(chan error, 1)
				tasks.Go(func() { refreshDone <- store.refreshRoute(ctx, id.route) })
				testwait.Receive(t, "refresh paused after reading original put", barrier.putPaused)
				clk.Set(original.NextTry.Add(time.Nanosecond))
				if err := store.retry(ctx, original); err != nil {
					t.Fatal(err)
				}
				retried, err := store.read(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				assertHint(retried.revision, retried.NextTry, queued, ReasonRefused)
				releasePut()
				if err := testwait.Receive(t, "late refresh completed after local retry", refreshDone); err != nil {
					t.Fatal(err)
				}
				assertHint(retried.revision, retried.NextTry, queued, ReasonRefused)
				timer, published := newTimer()
				assertDueBoundary(timer, published, retried.NextTry)

			case "pending local remove racing late refresh":
				clk.Advance(Backoff(0) + time.Nanosecond)
				barrier.pauseDelete.Store(true)
				removeDone := make(chan error, 1)
				tasks.Go(func() { removeDone <- store.remove(ctx, key, original.revision) })
				testwait.Receive(t, "local remove paused inside beginWrite/Delete", barrier.deletePaused)
				// Start refresh while local remove is pending (odd shard epoch). Refresh
				// still reads the durable put before Delete hits NATS, then pauses.
				barrier.pauseFirstPut.Store(true)
				refreshDone := make(chan error, 1)
				tasks.Go(func() { refreshDone <- store.refreshRoute(ctx, id.route) })
				testwait.Receive(t, "refresh paused after reading put during pending remove", barrier.putPaused)
				releaseDelete()
				if err := testwait.Receive(t, "local remove completed", removeDone); err != nil {
					t.Fatal(err)
				}
				assertAbsent()
				releasePut()
				if err := testwait.Receive(t, "late refresh completed after pending remove", refreshDone); err != nil {
					t.Fatal(err)
				}
				assertAbsent()
				timer, published := newTimer()
				if report, err := timer.Pass(ctx); err != nil || report.Tried != 0 {
					t.Fatalf("removed record fired after late refresh: %+v, %v", report, err)
				}
				select {
				case got := <-published:
					t.Fatalf("removed record published %q", got.SenderID)
				default:
				}

			case "completed local remove racing late refresh":
				clk.Advance(Backoff(0) + time.Nanosecond)
				barrier.pauseFirstPut.Store(true)
				refreshDone := make(chan error, 1)
				tasks.Go(func() { refreshDone <- store.refreshRoute(ctx, id.route) })
				testwait.Receive(t, "refresh paused after reading original put", barrier.putPaused)
				if err := store.remove(ctx, key, original.revision); err != nil {
					t.Fatal(err)
				}
				assertAbsent()
				releasePut()
				if err := testwait.Receive(t, "late refresh completed after local remove", refreshDone); err != nil {
					t.Fatal(err)
				}
				assertAbsent()
				timer, published := newTimer()
				if report, err := timer.Pass(ctx); err != nil || report.Tried != 0 {
					t.Fatalf("removed record fired after late refresh: %+v, %v", report, err)
				}
				select {
				case got := <-published:
					t.Fatalf("removed record published %q", got.SenderID)
				default:
				}
			}
		})
	}
}

type heldOperationBarrier struct {
	nats.KeyValue
	kv            bus.KeyValue
	key           string
	pauseFirstPut atomic.Bool
	pausedPut     atomic.Bool
	putPaused     chan struct{}
	releasePut    chan struct{}

	pauseUpdate   atomic.Bool
	pausedUpdate  atomic.Bool
	updatePaused  chan struct{}
	releaseUpdate chan struct{}

	pauseDelete   atomic.Bool
	pausedDelete  atomic.Bool
	deletePaused  chan struct{}
	releaseDelete chan struct{}
}

func (b *heldOperationBarrier) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	entry, err := b.kv.NewestFromLeader(ctx, key)
	return b.pausePut(ctx, entry, err)
}

func (b *heldOperationBarrier) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	entry, err := b.kv.NextFromLeader(ctx, filter, seq)
	return b.pausePut(ctx, entry, err)
}

// pausePut holds the first put of the barrier's key any leader read answers,
// once pauseFirstPut is set, until releasePut.
func (b *heldOperationBarrier) pausePut(ctx context.Context, entry nats.KeyValueEntry, err error) (nats.KeyValueEntry, error) {
	if err == nil && entry.Key() == b.key && entry.Operation() == nats.KeyValuePut && b.pauseFirstPut.Load() && b.pausedPut.CompareAndSwap(false, true) {
		close(b.putPaused)
		select {
		case <-b.releasePut:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return entry, err
}

func (b *heldOperationBarrier) Update(key string, value []byte, last uint64) (uint64, error) {
	b.holdUpdate(context.Background(), key)
	return b.KeyValue.Update(key, value, last)
}

func (b *heldOperationBarrier) Delete(key string, opts ...nats.DeleteOpt) error {
	b.holdDelete(context.Background(), key)
	return b.KeyValue.Delete(key, opts...)
}

// holdUpdate holds the first update of the barrier's key, through either handle, once pauseUpdate
// is set, until releaseUpdate or ctx's end.
func (b *heldOperationBarrier) holdUpdate(ctx context.Context, key string) {
	if key == b.key && b.pauseUpdate.Load() && b.pausedUpdate.CompareAndSwap(false, true) {
		close(b.updatePaused)
		select {
		case <-b.releaseUpdate:
		case <-ctx.Done():
		}
	}
}

// holdDelete holds the first delete of the barrier's key, through either handle, once pauseDelete
// is set, until releaseDelete or ctx's end.
func (b *heldOperationBarrier) holdDelete(ctx context.Context, key string) {
	if key == b.key && b.pauseDelete.Load() && b.pausedDelete.CompareAndSwap(false, true) {
		close(b.deletePaused)
		select {
		case <-b.releaseDelete:
		case <-ctx.Done():
		}
	}
}

// watching wraps inner, the bucket's jetstream handle, so that the store's writes, which it sends
// under its caller's context (bus.KeyValue.UpdateWithin, DeleteExactWithin) through that handle,
// pause as the legacy handle's do: a row installs both.
func (b *heldOperationBarrier) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return heldOperationBarrierJS{KeyValue: inner, barrier: b}
}

// heldOperationBarrierJS is heldOperationBarrier's jetstream twin.
type heldOperationBarrierJS struct {
	jetstream.KeyValue
	barrier *heldOperationBarrier
}

func (j heldOperationBarrierJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	j.barrier.holdUpdate(ctx, key)
	return j.KeyValue.Update(ctx, key, value, last)
}

func (j heldOperationBarrierJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.barrier.holdDelete(ctx, key)
	return j.KeyValue.Delete(ctx, key, opts...)
}

type heldConcurrencyBarrier struct {
	nats.KeyValue
	kv           bus.KeyValue
	want         int64
	located      atomic.Bool
	active       atomic.Int64
	peak         atomic.Int64
	reachedOnce  sync.Once
	reachedLimit chan struct{}
	release      chan struct{}
}

func (b *heldConcurrencyBarrier) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	entry, err := b.kv.NewestFromLeader(ctx, key)
	if err != nil {
		return nil, err
	}
	return b.hold(ctx, entry)
}

// NextFromLeader passes the scan's first read unheld: it locates the route's
// first message alone, before the scan's workers start, and the bound under
// test is on the workers' reads.
func (b *heldConcurrencyBarrier) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	entry, err := b.kv.NextFromLeader(ctx, filter, seq)
	if b.located.CompareAndSwap(false, true) || err != nil {
		return entry, err
	}
	return b.hold(ctx, entry)
}

// hold counts a read that answered entry as in flight until release.
func (b *heldConcurrencyBarrier) hold(ctx context.Context, entry nats.KeyValueEntry) (nats.KeyValueEntry, error) {
	cur := b.active.Add(1)
	defer b.active.Add(-1)
	for {
		prev := b.peak.Load()
		if cur <= prev || b.peak.CompareAndSwap(prev, cur) {
			break
		}
	}
	if cur >= b.want {
		b.reachedOnce.Do(func() { close(b.reachedLimit) })
	}
	select {
	case <-b.release:
		return entry, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestRefreshPoolBoundsInFlightReadsAndGoroutines(t *testing.T) {
	rig := intaketest.NewRig(t)
	client := bustest.HeldClient(t, rig.URL, bus.WithStreamMessageReads(),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	populate, err := Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	n := 8 * RefreshReadsPerRoute
	for i := range n {
		d := intaketest.Delivery(delivery.GitHub, fmt.Sprintf("bounded-handoff-%04d", i), nil)
		if written, err := populate.Hold(t.Context(), d, ReasonRefused); err != nil || !written {
			t.Fatalf("hold %d: written=%v, %v", i, written, err)
		}
	}

	runCase := func(t *testing.T, limit int, override bool) {
		t.Helper()
		barrier := &heldConcurrencyBarrier{
			KeyValue:     kv.Legacy(),
			kv:           kv,
			want:         int64(limit),
			reachedLimit: make(chan struct{}),
			release:      make(chan struct{}),
		}
		store, err := Open(bus.NewKeyValue(barrier, kv.WatchHandle(), kv.Streams()), clk)
		if err != nil {
			t.Fatal(err)
		}
		if override {
			ProofRefreshReads(store, limit)
		}
		ctx, cancel := context.WithCancel(t.Context())
		release := sync.OnceFunc(func() { close(barrier.release) })
		done := make(chan error, 1)
		joined := false
		defer func() {
			cancel()
			release()
			if !joined {
				<-done
			}
		}()
		runtime.GC()
		beforeGoroutines := runtime.NumGoroutine()
		go func() { done <- store.refreshRoute(ctx, routeNumber(delivery.GitHub)) }()
		waitTimer := time.NewTimer(5 * time.Second)
		defer waitTimer.Stop()
		select {
		case <-barrier.reachedLimit:
		case err := <-done:
			joined = true
			t.Fatalf("refresh finished early (%v) with peak in-flight reads %d, want %d", err, barrier.peak.Load(), limit)
		case <-waitTimer.C:
			t.Fatalf("in-flight reads reached %d (peak %d), want %d (RefreshReadsPerRoute=%d)",
				barrier.active.Load(), barrier.peak.Load(), limit, RefreshReadsPerRoute)
		}
		// Hold the barrier briefly to catch any unbounded producer or per-key goroutine growth.
		time.Sleep(20 * time.Millisecond)
		if got := barrier.active.Load(); got != int64(limit) {
			t.Fatalf("active in-flight reads while blocked = %d, want %d", got, limit)
		}
		if got := barrier.peak.Load(); got != int64(limit) {
			t.Fatalf("peak in-flight reads while blocked = %d, want %d", got, limit)
		}
		addedGoroutines := runtime.NumGoroutine() - beforeGoroutines
		if maxAllowed := limit + 16; addedGoroutines > maxAllowed || addedGoroutines >= n {
			t.Fatalf("refresh added %d goroutines for %d keys at limit %d (max allowed %d)", addedGoroutines, n, limit, maxAllowed)
		}
		release()
		err = testwait.Receive(t, "bounded refresh completed", done)
		joined = true
		if err != nil {
			t.Fatal(err)
		}
		if got := barrier.peak.Load(); got != int64(limit) {
			t.Fatalf("peak in-flight reads over full scan = %d, want %d", got, limit)
		}
		if got := barrier.active.Load(); got != 0 {
			t.Fatalf("in-flight reads remained active after scan returned: %d", got)
		}
		if got := ProofIndexEntries(store); got != n {
			t.Fatalf("indexed %d entries, want %d", got, n)
		}
	}

	t.Run("default RefreshReadsPerRoute limit", func(t *testing.T) {
		runCase(t, RefreshReadsPerRoute, false)
	})
	t.Run("test-only override seam", func(t *testing.T) {
		custom := max(RefreshReadsPerRoute/4, 2)
		if custom == RefreshReadsPerRoute {
			custom = 1
		}
		runCase(t, custom, true)
	})
}
