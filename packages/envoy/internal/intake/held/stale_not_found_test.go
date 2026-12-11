//go:build unix

package held

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Like heldReadBarrier, this holds actual leader replies, including a delete
// marker that GetFromLeader will report as not found. Other reads keep running.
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
			l, err := lease.New(lease.Config{State: state.Legacy(), Name: LeaseName, Holder: t.Name(), Term: LeaseTerm, Clock: clk})
			if err != nil {
				t.Fatal(err)
			}
			published := make(chan delivery.Delivery, 2)
			publicationRelease := make(chan struct{})
			releasePublication := sync.OnceFunc(func() { close(publicationRelease) })
			defer releasePublication()
			admissionEntered := make(chan struct{})
			admissionRelease := make(chan struct{})
			releaseAdmission := sync.OnceFunc(func() { close(admissionRelease) })
			defer releaseAdmission()
			var admitted sync.Once
			timer, err := NewTimer(TimerConfig{Store: store, Lease: l, Clock: clk, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
				Admit: func(ctx context.Context, route delivery.Route, due time.Time, gotKey string) (func(), error) {
					if route != d.Route || due.Before(original.NextTry) || gotKey != key {
						return nil, errors.New("admission received the wrong held claim")
					}
					admitted.Do(func() { close(admissionEntered) })
					select {
					case <-admissionRelease:
						return nil, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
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
}
