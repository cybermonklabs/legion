package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	queueCountTable    = "search_items_queue"
	queueCountQuery    = "select count(*) from " + queueCountTable
	queueCountFile     = "queue-count.json"
	queueCountInterval = time.Second
)

var queueCountStatement = regexp.MustCompile(`(?i)^\s*select\s+count\(\s*\*\s*\)\s+from\s+search_items_queue\s*;?\s*$`)

type queueCountSecond struct {
	At    time.Time `json:"at"`
	Count int64     `json:"count"`
}

type pgQueueCount struct {
	Table        string             `json:"table"`
	TableMissing bool               `json:"table_missing"`
	Lost         string             `json:"lost,omitempty"`
	IntervalS    float64            `json:"interval_s"`
	Seconds      []queueCountSecond `json:"seconds"`
	Missed       []time.Time        `json:"missed"`
	Failures     int                `json:"failures"`
}

type pgQueueCountThrough struct {
	pgQueueCount
	WindowEnd time.Time `json:"window_end"`
	EndedAt   time.Time `json:"ended_at"`
}

var pgStatementsSignals = func() (<-chan os.Signal, func()) {
	c := make(chan os.Signal, 2)
	signal.Notify(c, syscall.SIGINT, syscall.SIGTERM)
	return c, func() { signal.Stop(c) }
}

type queueSampler struct {
	clock clock.Clock
	mu    sync.Mutex
	busy  bool
	out   pgQueueCount
}

func (q *queueSampler) clk() clock.Clock {
	if q.clock == nil {
		return clock.Real()
	}
	return q.clock
}

func (q *queueSampler) loop(ctx context.Context, url string, from, to time.Time, lg *log.Logger) pgQueueCount {
	c := q.clk()
	q.mu.Lock()
	q.out = pgQueueCount{Table: queueCountTable, IntervalS: queueCountInterval.Seconds(), Seconds: []queueCountSecond{}, Missed: []time.Time{}}
	q.mu.Unlock()
	db, err := openPGStats(ctx, url)
	if err != nil {
		return q.lose("its connection failed", err, lg)
	}
	defer db.close()
	held, err := db.tableExists(ctx, queueCountTable)
	if err != nil {
		return q.lose("its read of the catalogue failed", err, lg)
	}
	if !held {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.out.TableMissing = true
		return q.out
	}
	counting, stop := c.WithDeadline(ctx, to.Add(queueCountInterval))
	defer stop()
	errs := readErrors{name: "queue count", lg: lg}
	var counts sync.WaitGroup
	for next := from; !next.After(to); next = next.Add(queueCountInterval) {
		if !sleepUntilOn(ctx, c, next) {
			break
		}
		if !q.start(next) {
			continue
		}
		counts.Go(func() {
			n, err := db.queueCount(counting)
			q.record(next, n, err, counting.Err(), &errs)
		})
	}
	counts.Wait()
	errs.done()
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.out
}

func (q *queueSampler) through(end time.Time) pgQueueCount {
	q.mu.Lock()
	defer q.mu.Unlock()
	r := q.out
	if r.Table == "" {
		r = pgQueueCount{Table: queueCountTable, IntervalS: queueCountInterval.Seconds()}
	}
	r.Seconds = slices.DeleteFunc(slices.Clone(r.Seconds), func(s queueCountSecond) bool { return !s.At.Before(end) })
	r.Missed = slices.DeleteFunc(slices.Clone(r.Missed), func(at time.Time) bool { return !at.Before(end) })
	if r.Seconds == nil {
		r.Seconds = []queueCountSecond{}
	}
	if r.Missed == nil {
		r.Missed = []time.Time{}
	}
	return r
}

func (q *queueSampler) lose(what string, err error, lg *log.Logger) pgQueueCount {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.out.Lost = fmt.Sprintf("the count of %s: %s: %v", queueCountTable, what, err)
	lg.Print(q.out.Lost)
	return q.out
}

func (q *queueSampler) start(at time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.busy {
		q.out.Missed = append(q.out.Missed, at.UTC())
		return false
	}
	q.busy = true
	return true
}

func (q *queueSampler) record(at time.Time, n int64, err, over error, errs *readErrors) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.busy = false
	switch {
	case err == nil:
		q.out.Seconds = append(q.out.Seconds, queueCountSecond{At: at.UTC(), Count: n})
	case over == nil:
		errs.add(err)
		q.out.Failures++
	}
}
