//go:build linux && testhooks

package xidwindowtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/trace"
	"slices"
	"strings"
	"sync"
	"time"

	exptrace "golang.org/x/exp/trace"
	"golang.org/x/sys/unix"
)

type xidTrace struct {
	sink     xidTraceSink
	baseTime time.Time
	baseMono int64
}

type xidTraceSink struct {
	mu      sync.Mutex
	data    bytes.Buffer
	want    int
	reached chan struct{}
}

func (s *xidTraceSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Write(p)
	if s.reached != nil && s.data.Len() >= s.want {
		close(s.reached)
		s.reached = nil
	}
	return len(p), nil
}

func (s *xidTraceSink) arrived(n int) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	reached := make(chan struct{})
	if s.data.Len() >= n {
		close(reached)
		return reached
	}
	s.want, s.reached = n, reached
	return reached
}

func startXidTrace() (*xidTrace, error) {
	x := &xidTrace{}
	maps, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		return nil, fmt.Errorf("read /proc/self/maps, against which the hold finds the tracer's memory: %w", err)
	}
	before := xidMappedRanges(maps)
	xidMappedBeforeTrace.Store(&before)
	if err := trace.Start(&x.sink); err != nil {
		xidMappedBeforeTrace.Store(nil)
		return nil, err
	}
	if x.baseTime, x.baseMono, err = xidTieClocks(xidMonotonic, xidTraceNow); err != nil {
		x.stop()
		return nil, err
	}
	x.warm()
	return x, nil
}

var xidTraceNow = time.Now

func xidMonotonic() (int64, error) {
	var mono unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &mono)
	return mono.Nano(), err
}

const xidClockTieBound = 20 * time.Microsecond

const xidClockTieTries = 1000

func xidTieClocks(mono func() (int64, error), now func() time.Time) (time.Time, int64, error) {
	closest := time.Duration(-1)
	for range xidClockTieTries {
		before, err := mono()
		if err != nil {
			return time.Time{}, 0, err
		}
		wall := now()
		after, err := mono()
		if err != nil {
			return time.Time{}, 0, err
		}
		spread := time.Duration(after - before)
		if spread >= 0 && spread <= xidClockTieBound {
			return wall, before + (after-before)/2, nil
		}
		if closest < 0 || (spread >= 0 && spread < closest) {
			closest = spread
		}
	}
	return time.Time{}, 0, fmt.Errorf("could not tie the process's clock to the monotonic clock: in %d reads the two monotonic reads around it never lay within %s, the closest %s apart",
		xidClockTieTries, xidClockTieBound, closest)
}

const xidTraceBatch = 64 << 10

const xidTracePool = 8

var xidTraceWarmMessage = strings.Repeat("x", 1<<10)

func (x *xidTrace) warm() {
	pool := xidTracePool + xidThreadCount()
	reached := x.sink.arrived((pool + 2) * xidTraceBatch)
	ctx := context.Background()
	for range (pool + 4) * (xidTraceBatch / len(xidTraceWarmMessage)) {
		trace.Log(ctx, "xid rig", xidTraceWarmMessage)
	}
	<-reached
}

func xidThreadCount() int {
	threads, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return 0
	}
	return len(threads)
}

type xidGoStateChange struct {
	at    exptrace.Time
	state exptrace.GoState
}

type xidThreadRun struct {
	at exptrace.Time
	g  exptrace.GoID
}

type xidTraceReading struct {
	changes  map[exptrace.GoID][]xidGoStateChange
	runs     map[int][]xidThreadRun
	baseTime time.Time
	baseMono int64
	snapshot exptrace.ClockSnapshot
	syncs    []exptrace.Time
	last     exptrace.Time
}

func (x *xidTrace) stop() {
	trace.Stop()
	xidMappedBeforeTrace.Store(nil)
}

func (x *xidTrace) read() (*xidTraceReading, error) {
	header := bytes.Clone(x.sink.data.Bytes()[:min(x.sink.data.Len(), 16)])
	cannot := func(err error) error {
		return fmt.Errorf("read the execution trace, whose header is %q, written by %s, with golang.org/x/exp %s: %w; a toolchain whose trace format x/exp/trace does not read needs golang.org/x/exp moved to a version that reads it",
			bytes.TrimRight(header, "\x00"), runtime.Version(), xidExpVersion(), err)
	}
	reader, err := exptrace.NewReader(&x.sink.data)
	if err != nil {
		return nil, cannot(err)
	}
	reading := &xidTraceReading{
		changes:  map[exptrace.GoID][]xidGoStateChange{},
		runs:     map[int][]xidThreadRun{},
		baseTime: x.baseTime,
		baseMono: x.baseMono,
	}
	snapped := false
	for {
		event, err := reader.ReadEvent()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, cannot(err)
		}
		reading.last = max(reading.last, event.Time())
		switch event.Kind() {
		case exptrace.EventSync:
			reading.syncs = append(reading.syncs, event.Time())
			if snapshot := event.Sync().ClockSnapshot; snapshot != nil && !snapped {
				reading.snapshot = *snapshot
				snapped = true
			}
		case exptrace.EventStateTransition:
			reading.transition(event.StateTransition(), event.Time(), event.Thread())
		}
	}
	if !snapped {
		return nil, errors.New("the execution trace holds no clock snapshot to tie its clock to the process's")
	}
	return reading, nil
}

func (r *xidTraceReading) transition(change exptrace.StateTransition, at exptrace.Time, thread exptrace.ThreadID) {
	r.last = max(r.last, at)
	if change.Resource.Kind != exptrace.ResourceGoroutine {
		return
	}
	g := change.Resource.Goroutine()
	from, to := change.Goroutine()
	if from == to {
		return
	}
	r.changes[g] = append(r.changes[g], xidGoStateChange{at: at, state: to})
	if to == exptrace.GoRunning && thread != exptrace.NoThread {
		r.runs[int(thread)] = append(r.runs[int(thread)], xidThreadRun{at: at, g: g})
	}
}

func (r *xidTraceReading) pastEnd(moment time.Time) time.Duration {
	return max(time.Duration(r.traceTime(moment)-r.last), 0)
}

func xidExpVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, module := range info.Deps {
			if module.Path == "golang.org/x/exp" {
				return module.Version
			}
		}
	}
	return "(version unrecorded)"
}

func (r *xidTraceReading) traceTime(moment time.Time) exptrace.Time {
	mono := r.baseMono + int64(moment.Sub(r.baseTime))
	return r.snapshot.Trace + exptrace.Time(mono-int64(r.snapshot.Mono))
}

func (r *xidTraceReading) goStates(thread int, from, to time.Time) (xidGoStates, bool) {
	start, end := r.traceTime(from), min(r.traceTime(to), r.last)
	runs := r.runs[thread]
	last := slices.IndexFunc(runs, func(run xidThreadRun) bool { return run.at > start }) - 1
	if last == -2 {
		last = len(runs) - 1
	}
	if last < 0 {
		return xidGoStates{}, false
	}
	var states xidGoStates
	changes := r.changes[runs[last].g]
	for i, change := range changes {
		segmentEnd := end
		if i+1 < len(changes) {
			segmentEnd = min(changes[i+1].at, end)
		}
		segmentStart := max(change.at, start)
		if segmentEnd <= segmentStart {
			continue
		}
		switch change.state {
		case exptrace.GoRunnable:
			states.Runnable += segmentEnd.Sub(segmentStart)
		case exptrace.GoWaiting:
			states.Waiting += segmentEnd.Sub(segmentStart)
		case exptrace.GoSyscall:
			states.Syscall += segmentEnd.Sub(segmentStart)
		}
	}
	return states, true
}
