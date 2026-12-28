package store

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openOnScanClock(t testing.TB, ctx context.Context, conn *natsgo.Conn, options ...OpenOption) (*Registry, error) {
	t.Helper()
	fake := clocktest.New(registryClockStart)
	pace := &scanPace{}
	type opened struct {
		registry *Registry
		err      error
	}
	done := make(chan opened, 1)
	wait := untilGiveUp(t)
	go func() {
		withTimers := append([]OpenOption{WithTimerClock(clocktest.New(registryClockStart)), WithRequestWait(wait)}, options...)
		registry, err := Open(ctx, conn, append(withTimers, withRoleScanSeams(pace.seams(fake)))...)
		done <- opened{registry: registry, err: err}
	}()
	var result opened
	returned := false
	defer func() {
		if !returned {
			go func() {
				if late := <-done; late.registry != nil {
					late.registry.StopWatch()
				}
			}()
		}
	}()
	testwait.Until(t, "Open to return, its role claim scan's fake clock moved past each connection poll the scan waits for between its runs", func() (string, bool) {
		select {
		case result = <-done:
			returned = true
			return "Open returned", true
		default:
		}
		armed, moved := fake.SetWhen(pace.nextPoll)
		return pace.reading(armed, moved), false
	})
	if result.registry != nil {
		t.Cleanup(result.registry.StopWatch)
	}
	return result.registry, result.err
}

type scanPace struct {
	mu      sync.Mutex
	runs    int
	watched int
	start   time.Time
}

func (p *scanPace) seams(c *clocktest.Fake) roleScanSeams {
	watch := func(kv bus.KeyValue) bus.KeyValue {
		return p.counted(bus.NewKeyValue(kv.Legacy(), kvwatchtest.MarkerFirst(kv), kv.Streams()))
	}
	return roleScanSeams{clock: c, watch: watch, run: p.began}
}

func (p *scanPace) began(n int, started time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs = n
	p.start = started
}

func (p *scanPace) started() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.start
}

func (p *scanPace) deadlineLocked() time.Time {
	if p.runs == 0 {
		return time.Time{}
	}
	return p.start.Add(roleClaimScanDeadline)
}

func (p *scanPace) counted(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), watchCountedKV{KeyValue: kv.WatchHandle(), pace: p}, kv.Streams())
}

func (p *scanPace) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runs
}

func (p *scanPace) between() (bool, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runs > 0 && p.watched >= p.runs, p.deadlineLocked()
}

func (p *scanPace) nextPoll(now time.Time, armed []time.Time) (time.Time, bool) {
	between, deadline := p.between()
	if !between {
		return now, false
	}
	return scanPollDue(now, armed, deadline, deadline)
}

func (p *scanPace) anyPoll(now time.Time, armed []time.Time) (time.Time, bool) {
	between, deadline := p.between()
	if !between {
		return now, false
	}
	return scanPollDue(now, armed, deadline, time.Time{})
}

func (p *scanPace) reading(armed []time.Time, moved bool) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprintf("%d runs begun, %d watches made or refused, deadline %v; armed %v, moved %t", p.runs, p.watched, p.deadlineLocked(), armed, moved)
}

type watchCountedKV struct {
	jetstream.KeyValue

	pace *scanPace
}

func (k watchCountedKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	k.pace.mu.Lock()
	k.pace.watched++
	k.pace.mu.Unlock()
	return watcher, err
}

func scanPollDue(now time.Time, armed []time.Time, deadline, limit time.Time) (time.Time, bool) {
	if idle := now.Add(kvwatch.ScanIdleTimeout); slices.ContainsFunc(armed, idle.Equal) {
		return now, false
	}
	for _, due := range armed {
		if !due.After(now) || due.Equal(deadline) {
			continue
		}
		if due.After(now.Add(roleClaimScanPoll)) || !limit.IsZero() && !due.Before(limit) {
			return now, false
		}
		return due, true
	}
	return now, false
}
