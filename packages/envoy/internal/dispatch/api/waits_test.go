package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		held := condition()
		return held, held
	})
}

func awaitParked(t *testing.T, what string, id uint64, state, in string, refuted func() string) {
	t.Helper()
	parked := fmt.Sprintf("goroutine %d [%s", id, state)
	testwait.Until(t, what+" parked in "+state+" inside "+in+" (its goroutine's trace)", func() (string, bool) {
		if reason := refuted(); reason != "" {
			t.Fatal(reason)
		}
		trace := goroutineTrace(id)
		return trace, strings.HasPrefix(trace, parked) && strings.Contains(trace, in+"(")
	})
}

const workWaitState = "chan receive"

func waitParkedIn(t *testing.T, what string, wait func(), in, still string) <-chan struct{} {
	t.Helper()
	ids, waited := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(waited)
		ids <- goroutinetest.ID()
		wait()
	}()
	id := testwait.Receive(t, what+"'s goroutine to start", ids)
	awaitParked(t, what, id, workWaitState, in, func() string {
		select {
		case <-waited:
			return what + " returned while " + still
		default:
			return ""
		}
	})
	return waited
}

func goroutineTrace(id uint64) string {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, header) {
			return trace
		}
	}
	return ""
}

func goroutinesStartedBy(parent uint64) []string {
	createdIn := fmt.Sprintf(" in goroutine %d\n", parent)
	var started []string
	for _, trace := range goroutinetest.Traces() {
		for line := range strings.Lines(trace) {
			if strings.HasPrefix(line, "created by ") && strings.HasSuffix(line, createdIn) {
				started = append(started, trace)
				break
			}
		}
	}
	return started
}

func goroutinesParkedIn(state string, frames ...string) int {
	parked := 0
	for _, trace := range goroutinetest.Traces() {
		header, body, _ := strings.Cut(trace, "\n")
		if strings.Contains(header, "["+state) && !slices.ContainsFunc(frames, func(frame string) bool { return !strings.Contains(body, frame) }) {
			parked++
		}
	}
	return parked
}

const pastTheRun = 24 * time.Hour

func runLeft(t *testing.T) time.Duration {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		return time.Until(deadline)
	}
	return pastTheRun
}

type relayAwaitingClock struct {
	clock.Clock
	test *testing.T
}

func (c relayAwaitingClock) NewTimer(bound time.Duration) clock.Timer {
	if bound == relayOutcomeBound {
		bound = runLeft(c.test) - testwait.Margin()
	}
	return c.Clock.NewTimer(bound)
}

func relayWaitClock(t testing.TB, options testServerOptions) clock.Clock {
	test, isTest := t.(*testing.T)
	if !isTest || !options.relay || options.clock != nil || options.boundedRelayWait {
		return options.clock
	}
	return relayAwaitingClock{Clock: clock.Real(), test: test}
}
