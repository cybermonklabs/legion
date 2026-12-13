package held_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The barrier wraps a REAL leader read, not a supplied record or publication.
// Other keys, and all subsequent reads of this key, keep reaching the server.
// It counts every read that answers its key: a refresh scan's
// (NextFromLeader) and a reread's or an attempt's (NewestFromLeader) alike.
type heldReadBarrier struct {
	nats.KeyValue
	kv      bus.KeyValue
	key     string
	nth     int64
	reads   atomic.Int64
	entered chan struct{}
	release chan struct{}
}

func (b *heldReadBarrier) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	entry, err := b.kv.NewestFromLeader(ctx, key)
	return b.pause(ctx, entry, err)
}

func (b *heldReadBarrier) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	entry, err := b.kv.NextFromLeader(ctx, filter, seq)
	return b.pause(ctx, entry, err)
}

// pause holds the nth read that answers the barrier's key until release.
func (b *heldReadBarrier) pause(ctx context.Context, entry nats.KeyValueEntry, err error) (nats.KeyValueEntry, error) {
	if err != nil {
		return nil, err
	}
	if entry.Key() == b.key && b.reads.Add(1) == b.nth {
		close(b.entered)
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return entry, nil
}

func exerciseIndependentHeldReads(t *testing.T, server *heldServer) {
	t.Run("the complete 1024-record population is due together", func(t *testing.T) {
		exerciseWholeDuePopulation(t, server)
	})
	t.Run("the attempt reread validates identity", func(t *testing.T) {
		exerciseAttemptIdentityValidation(t, server)
	})
	for _, row := range []string{"attempt read", "admin walk", "lease end during a claim"} {
		t.Run(row, func(t *testing.T) {
			server.control(t, proofCommand{Operation: "fill", Shape: "minimal", Count: 0})
			client, kv := proofClient(t, server.URL)
			clk := clocktest.New(time.Now().UTC())
			barrier := &heldReadBarrier{KeyValue: kv.Legacy(), kv: kv, key: "github." + bus.SenderToken("github"), nth: 2,
				entered: make(chan struct{}), release: make(chan struct{})}
			if row == "admin walk" {
				barrier.nth = 1
			}
			wrapped := bus.NewKeyValue(barrier, kv.WatchHandle(), kv.Streams())
			store, err := held.Open(wrapped, clk)
			if err != nil {
				t.Fatal(err)
			}
			for _, route := range delivery.Routes() {
				if _, err := store.Hold(t.Context(), intaketest.Delivery(route, string(route), nil), held.ReasonRefused); err != nil {
					t.Fatal(err)
				}
			}
			state, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
			if err != nil {
				t.Fatal(err)
			}
			l, err := lease.New(lease.Config{State: state.Legacy(), Name: held.LeaseName + "." + bus.SenderToken(t.Name()), Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
			if err != nil {
				t.Fatal(err)
			}
			published := make(chan delivery.Route, 16)
			timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
				Publish: func(_ context.Context, d delivery.Delivery) error { published <- d.Route; return nil }})
			if err != nil {
				t.Fatal(err)
			}
			letGo := sync.OnceFunc(func() { close(barrier.release) })
			defer letGo()
			admin, cancelAdmin := context.WithCancel(t.Context())
			defer cancelAdmin()
			adminDone := make(chan error, 1)
			if row == "admin walk" {
				go func() { _, err := store.List(admin); adminDone <- err }()
				testwait.Receive(t, "the admin's actual leader read paused", barrier.entered)
			}
			clk.Advance(held.Backoff(0))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- timer.Run(ctx) }()
			stopped := false
			defer func() {
				cancel()
				if !stopped {
					if err := testwait.Receive(t, "the timer joined all reads/workers", done); err != nil {
						t.Error(err)
					}
				}
				if row == "admin walk" {
					cancelAdmin()
					_ = testwait.Receive(t, "the cancelled admin walk ended", adminDone)
				}
			}()
			if row != "admin walk" {
				testwait.Receive(t, "the attempt's actual leader read paused", barrier.entered)
			}
			if row == "admin walk" {
				var seen [2]bool
				for range 2 {
					route := testwait.Receive(t, "both routes publish while admin is stalled", published)
					if route == delivery.GitHub {
						seen[0] = true
					} else if route == delivery.Slack {
						seen[1] = true
					}
				}
				if !seen[0] || !seen[1] {
					t.Fatal("a stalled admin walk prevented a route's refresh/publication")
				}
				return
			}
			if got := testwait.Receive(t, "Slack publication while GitHub's read is stalled", published); got != delivery.Slack {
				t.Fatalf("%s published while the GitHub read was blocked", got)
			}
			waiting := timer.Waiting(delivery.GitHub)
			if len(waiting) != 1 || waiting[0].Key != barrier.key {
				t.Fatalf("a leader-read claim disappeared from not-started waiting: %v", waiting)
			}
			if row == "lease end during a claim" {
				cancel()
				if err := testwait.Receive(t, "cancelled lease joined its claimed read", done); err != nil {
					t.Fatal(err)
				}
				stopped = true
				if len(timer.Waiting(delivery.GitHub)) != 0 {
					t.Fatal("ended owner still reports a queue")
				}
				report, err := timer.Pass(t.Context())
				if err != nil || !report.Leased || report.Published != 1 {
					t.Fatalf("successor owner did not recover the released claim: %+v, %v", report, err)
				}
			} else {
				cancelled, stop := context.WithCancel(t.Context())
				stop()
				if err := held.ProofRefresh(cancelled, store); err == nil {
					t.Fatal("cancelled scan succeeded")
				}
				if err := held.ProofRefresh(t.Context(), store); err != nil {
					t.Fatal(err)
				}
				if got := timer.Waiting(delivery.GitHub); !slices.EqualFunc(got, waiting, func(a, b held.WaitingRecord) bool { return a.Key == b.Key && a.NextTry.Equal(b.NextTry) }) {
					t.Fatalf("discard/recovery lost or duplicated an in-flight not-started claim: %v -> %v", waiting, got)
				}
				select {
				case route := <-published:
					t.Fatalf("a refresh enqueued the blocked claim again: %s", route)
				default:
				}
				letGo()
			}
			if got := testwait.Receive(t, "GitHub's one publication", published); got != delivery.GitHub {
				t.Fatal(got)
			}
			testwait.Until(t, "both published records removed", func() (string, bool) {
				records, err := store.List(t.Context())
				return fmt.Sprintf("%d records, %v", len(records), err), err == nil && len(records) == 0
			})
			select {
			case route := <-published:
				t.Fatalf("claim published twice: %s", route)
			default:
			}
		})
	}
}
