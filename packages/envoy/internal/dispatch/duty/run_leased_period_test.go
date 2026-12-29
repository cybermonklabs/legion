package duty_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

type periodGate struct {
	mu     sync.Mutex
	served []time.Time
}

func (g *periodGate) exclusive(ctx context.Context, _ *slog.Logger, _ duty.Leases, _ string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	boundary := duty.PeriodBoundary(due, period)
	g.mu.Lock()
	refused := len(g.served) > 0 && g.served[len(g.served)-1].Equal(boundary)
	g.mu.Unlock()
	if refused {
		return false
	}
	pass(ctx)
	g.mu.Lock()
	g.served = append(g.served, boundary)
	g.mu.Unlock()
	return true
}

func (g *periodGate) periods() []time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]time.Time(nil), g.served...)
}

func TestRunLeasedServesEveryPeriodOfALoneLoopWhosePassesTakeTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const name = "document-compaction"
		const interval, passTime = time.Second, 400 * time.Millisecond
		const periods = 7

		gate := &periodGate{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		booted := time.Now()
		go func() {
			defer close(done)
			duty.RunLeasedUnderGate(ctx, name, interval, duty.TickAtStart, gate.exclusive, func(ctx context.Context) {
				_ = clock.Real().Sleep(ctx, passTime)
			})
		}()
		synctest.Sleep((periods-1)*interval + interval/2)
		stop(t, "RunLeasedUnderGate", cancel, done)

		served := gate.periods()
		first := duty.PeriodBoundary(booted, interval)
		for i, boundary := range served {
			want := first.Add(time.Duration(i) * interval)
			if boundary.Equal(want) {
				continue
			}
			if i == 0 {
				t.Errorf("the first pass served the period %v past the one the loop booted in, want that one: the tick at start is due at the moment the loop starts",
					boundary.Sub(first))
				continue
			}
			t.Errorf("pass %d served the period %v after the boot period and the pass before it the period %v after it, %v apart: %d period(s) between them got no pass (each pass takes %v of the %v interval)",
				i+1, boundary.Sub(first), served[i-1].Sub(first), boundary.Sub(served[i-1]), int(boundary.Sub(served[i-1])/interval)-1, passTime, interval)
		}
		if len(served) != periods {
			t.Errorf("the loop served %d periods in %v with an interval of %v (each pass takes %v of it); want %d, one per period it ran through",
				len(served), time.Since(booted), interval, passTime, periods)
		}
	})
}
