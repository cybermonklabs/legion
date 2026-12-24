//go:build natslive

package router_test

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

func TestLivenessRoundsKeepTheirCadenceWithoutOverlapOrBurst(t *testing.T) {
	for _, row := range []struct {
		name                 string
		readFor, next, third time.Duration
	}{
		{name: "a read consumes part of the interval", readFor: 400 * time.Millisecond, next: time.Second, third: 2 * time.Second},
		{name: "a read consumes several intervals", readFor: 3500 * time.Millisecond, next: 3500 * time.Millisecond, third: 4500 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{LivenessAge: time.Hour})
			liveness, err := w.ops.JetStream(fanouttest.LivenessStream).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
			if err != nil {
				t.Fatal(err)
			}
			value, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: "replica-a", Term: 1})
			if err != nil {
				t.Fatal(err)
			}
			var reads []string
			for _, slot := range []uint32{store.RouterSlot, 0} {
				reads = append(reads, fanouttest.DirectLastGet(fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(slot))))
				if _, err := liveness.Put(testnats.Context(t), store.LivenessKey(slot), value); err != nil {
					t.Fatal(err)
				}
			}

			trace := &fanouttest.SocketTrace{}
			conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
			start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			clk := &cadenceClock{Fake: clocktest.New(start), trace: trace}
			cfg := w.config("replica-b")
			cfg.Clock, cfg.ContendEvery = clk, time.Second
			hold := func() []*testnats.Withheld {
				var held []*testnats.Withheld
				for _, read := range reads {
					held = append(held, proxy.Withhold(read, ""))
				}
				return held
			}
			await := func(held []*testnats.Withheld) {
				t.Helper()
				for _, read := range held {
					testwait.Receive(t, "the round's liveness request", read.Held())
				}
			}
			release := func(held []*testnats.Withheld) {
				for _, read := range held {
					read.Release()
				}
			}
			first := hold()
			arm, _ := w.startArmOn(t, conn, proxy, cfg)
			await(first)

			requests := func(from, through int, answered bool) []fanouttest.Exchange {
				t.Helper()
				found := make([]fanouttest.Exchange, len(reads))
				counts := make([]int, len(reads))
				for _, e := range trace.Exchanges() {
					slot := slices.Index(reads, e.Subject)
					if slot < 0 || e.Wrote < from || e.Wrote >= through {
						continue
					}
					if answered {
						if len(e.Replies) != 1 || e.Replies[0].Read >= through || !bytes.Equal(e.Replies[0].Data, value) {
							t.Fatalf("the liveness request was not successfully answered before the round ended:\n%s", fanouttest.Describe([]fanouttest.Exchange{e}))
						}
					} else if len(e.Replies) != 0 {
						t.Fatalf("the held liveness request already has an answer:\n%s", fanouttest.Describe([]fanouttest.Exchange{e}))
					}
					counts[slot]++
					found[slot] = e
				}
				for i, count := range counts {
					if count != 1 {
						t.Fatalf("the round sent %d requests for %s, want one:\n%s", count, reads[i], fanouttest.Describe(trace.Exchanges()))
					}
				}
				return found
			}
			finish := func(from int) cadenceBoundary {
				t.Helper()
				boundary := testwait.Next(t, "the completed liveness round", &clk.rounds, func(cadenceBoundary) bool { return true })
				requests(from, boundary.through, true)
				return boundary
			}
			resume := func(boundary cadenceBoundary) {
				t.Helper()
				// Only the test moves time; a ready timer must produce its next request without a move.
				if len(boundary.armed) != 0 {
					clk.Set(boundary.armed[0])
				}
			}
			requireStart := func(previous, next []fanouttest.Exchange, want, ended time.Duration) {
				t.Helper()
				for _, current := range next {
					for _, prior := range previous {
						if current.Wrote <= prior.Replies[0].Read {
							t.Fatal("the next liveness round overlapped the previous read")
						}
					}
				}
				if at := clk.Now().Sub(start); at != want {
					t.Fatalf("the next liveness request started at %v, want %v after the first request; the preceding read ended at %v", at, want, ended)
				}
			}

			requests(0, trace.Mark(), false)
			clk.Advance(row.readFor)
			second := hold()
			release(first)
			firstDone := finish(0)
			resume(firstDone)
			await(second)
			requireStart(requests(0, firstDone.through, true), requests(firstDone.through, trace.Mark(), false), row.next, firstDone.at.Sub(start))

			third := hold()
			release(second)
			secondDone := finish(firstDone.through)
			resume(secondDone)
			await(third)
			requireStart(requests(firstDone.through, secondDone.through, true), requests(secondDone.through, trace.Mark(), false), row.third, secondDone.at.Sub(start))
			release(third)
			finish(secondDone.through)
			if owned := arm.Owned(); arm.Routing() || len(owned) != 0 {
				t.Fatalf("the contender runs router %t and partitions %v while another replica's liveness keys remain present", arm.Routing(), owned)
			}
		})
	}
}

// The select boundary proves the preceding reads have returned before the test moves the clock.
// Capturing its pending deadline there also keeps a ready timer's immediate round at the same time.
type cadenceBoundary struct {
	at      time.Time
	armed   []time.Time
	through int
}

type cadenceClock struct {
	*clocktest.Fake
	trace  *fanouttest.SocketTrace
	rounds testwait.Stream[cadenceBoundary]
}

func (c *cadenceClock) boundary() {
	c.rounds.Add(cadenceBoundary{at: c.Now(), armed: c.Armed(), through: c.trace.Mark()})
}

func (c *cadenceClock) After(d time.Duration) <-chan time.Time {
	next := c.Fake.After(d)
	c.boundary()
	return next
}

func (c *cadenceClock) NewTimer(d time.Duration) clock.Timer {
	return cadenceTimer{Timer: c.Fake.NewTimer(d), clock: c}
}

type cadenceTimer struct {
	clock.Timer
	clock *cadenceClock
}

func (t cadenceTimer) C() <-chan time.Time {
	next := t.Timer.C()
	t.clock.boundary()
	return next
}
