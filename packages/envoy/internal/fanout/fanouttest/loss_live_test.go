//go:build natslive

package fanouttest_test

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
)

// TestRequireLivenessReadsEveryRefusesASpacingAboveItsBound reads recorded traces of a surviving
// replica's liveness reads of partition 0's key, each read answered as the key was or as gone, with
// the reads of each second (every 1 s) and so a bound of 1.5 s between two of them.
func TestRequireLivenessReadsEveryRefusesASpacingAboveItsBound(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name string
		// reads are each read's time after start and whether it found the key gone.
		reads []traceRead
		// refused is a part of the refusal, empty where the trace passes.
		refused string
	}{
		{name: "reads at the bound up to the gone read", reads: []traceRead{{0, false}, {time.Second, false}, {2500 * time.Millisecond, false}, {4 * time.Second, true}}},
		{name: "one spacing past the bound", reads: []traceRead{{0, false}, {time.Second, false}, {2600 * time.Millisecond, false}, {3600 * time.Millisecond, true}},
			refused: "reads 2 and 3 of the key 0 1.6s apart, past 1.5s"},
		{name: "a long takeover round after the gone read", reads: []traceRead{{0, false}, {time.Second, false}, {2 * time.Second, true}, {7 * time.Second, false}, {8 * time.Second, false}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := requireLivenessReadsEvery(t, livenessTrace(start, row.reads), time.Second)
			switch {
			case row.refused == "" && got != "":
				t.Fatalf("the check refused a trace that keeps its bound: %s", got)
			case row.refused != "" && !strings.Contains(got, row.refused):
				t.Fatalf("the check answered %q, want a refusal naming %q", got, row.refused)
			}
		})
	}
}

// traceRead is one liveness read of a recorded trace: its time after the trace's start, and whether
// its answer found the key gone.
type traceRead struct {
	after time.Duration
	gone  bool
}

// livenessTrace is a surviving replica's trace of its storage connection holding reads, each a
// direct read of the last message of partition 0's liveness key answered as the key was, or with
// the 404 of a key gone, and between two reads a read of another key, which the check passes over.
func livenessTrace(start time.Time, reads []traceRead) []fanouttest.Exchange {
	subject := fanouttest.DirectLastGet(fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(0)))
	other := fanouttest.DirectLastGet(fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(1)))
	var trace []fanouttest.Exchange
	for i, read := range reads {
		status := "NATS/1.0"
		if read.gone {
			status = "NATS/1.0 404 Message Not Found"
		}
		at := start.Add(read.after)
		trace = append(trace,
			fanouttest.Exchange{Subject: subject, Wrote: 2 * i, WroteAt: at, Replies: []fanouttest.Reply{{Status: status, Read: 2*i + 1, ReadAt: at.Add(time.Millisecond)}}},
			fanouttest.Exchange{Subject: other, Wrote: 2*i + 1, WroteAt: at.Add(10 * time.Millisecond), Replies: []fanouttest.Reply{{Status: "NATS/1.0", ReadAt: at.Add(11 * time.Millisecond)}}})
	}
	return trace
}

// requireLivenessReadsEvery runs fanouttest.RequireLivenessReadsEvery on exchanges for partition 0
// and answers its refusal, empty where it passed.
func requireLivenessReadsEvery(t *testing.T, exchanges []fanouttest.Exchange, every time.Duration) string {
	stopping := &stoppingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fanouttest.RequireLivenessReadsEvery(stopping, exchanges, 0, every)
	}()
	<-done
	return stopping.stop()
}

// stoppingTB is a testing.TB whose Fatal, Fatalf and FailNow record why and stop the goroutine that
// calls them (runtime.Goexit), as a test's own do, without failing the test it wraps.
type stoppingTB struct {
	testing.TB
	mu      sync.Mutex
	stopped string
}

func (s *stoppingTB) Fatalf(format string, args ...any) {
	s.mu.Lock()
	s.stopped = fmt.Sprintf(format, args...)
	s.mu.Unlock()
	runtime.Goexit()
}

func (s *stoppingTB) Fatal(args ...any) { s.Fatalf("%s", fmt.Sprint(args...)) }

func (s *stoppingTB) FailNow() { s.Fatalf("FailNow") }

// stop is why the TB was stopped, empty when it was not.
func (s *stoppingTB) stop() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}
