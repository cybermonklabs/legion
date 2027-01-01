package goingagent

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type rowWrite struct {
	row   int
	named string
}

// pausingClock ends each pause at once and keeps its length.
type pausingClock struct {
	*fakeClock
	paused []time.Duration
}

func (c *pausingClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paused, c.now = append(c.paused, d), c.now.Add(d)
	return nil
}

// carriedOut carries out rows approved changes, the first of which the server already sent tried
// times, and answers each send with the next of answers: a refusal, or nil for the answer of a
// change the server wrote or kept.
func carriedOut(t *testing.T, answers []*agentwire.Error, rows, tried int) ([]rowWrite, []time.Duration, []agentwire.EndRequest) {
	t.Helper()
	clock := &pausingClock{fakeClock: newClock()}
	var mu sync.Mutex
	next := 0
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		mu.Lock()
		defer mu.Unlock()
		if next == len(answers) {
			t.Errorf("send %d of change %d is past the %d the test answers", next+1, request.Row.Row+1, len(answers))
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentCallRefused.FrameName(), Message: "unanswered"}
		}
		refusal := answers[next]
		next++
		if refusal != nil {
			return agentwire.CallAnswer{}, refusal
		}
		return agentwire.CallAnswer{Status: 200}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-rows", LeaseToken: "lease-rows", Person: "person@example.com"}
	for row := range rows {
		run.Rows = append(run.Rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: 7, Row: row},
			Tool: "dispatch_issue", Arguments: json.RawMessage(`{"issue":"DEMO-1","status":"done"}`)})
	}
	run.Rows[0].Tries = tried
	(&Agent{Wire: wire, Clock: clock}).Work(t.Context(), run)
	var writes []rowWrite
	var ends []agentwire.EndRequest
	for _, e := range wire.seen() {
		switch {
		case e.call != nil && e.call.Row != nil:
			named := ""
			if e.call.Named != nil {
				named = e.call.Named.Reason
			}
			writes = append(writes, rowWrite{row: e.call.Row.Row, named: named})
		case e.end != nil:
			ends = append(ends, *e.end)
		}
	}
	return writes, clock.paused, ends
}

func TestAnApprovedChangeIsSentThreeTimesInAll(t *testing.T) {
	t.Parallel()
	newer := &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "the document is newer", Reason: "DOC_NEWER_CONTENT"}
	contended := &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "the parent is contended", Reason: "PARENT_CONTENDED"}
	unavailable := &agentwire.Error{Code: apicode.AgentSignInUnavailable.FrameName(), Message: "sign-in is unavailable"}
	for _, tc := range []struct {
		name    string
		answers []*agentwire.Error
		tried   int
		writes  []rowWrite
		paused  []time.Duration
		end     string
	}{
		{"the third send names the last refusal, and the next change is carried out",
			[]*agentwire.Error{newer, contended, nil, nil}, 0,
			[]rowWrite{{0, ""}, {0, "DOC_NEWER_CONTENT"}, {0, "PARENT_CONTENDED"}, {1, ""}}, []time.Duration{5 * time.Second, 20 * time.Second}, agentwire.StateDone},
		{"a second send that is answered ends the tries",
			[]*agentwire.Error{unavailable, nil, nil}, 0,
			[]rowWrite{{0, ""}, {0, ""}, {1, ""}}, []time.Duration{5 * time.Second}, agentwire.StateDone},
		{"a third refusal that the server did not keep ends the run with no fourth send",
			[]*agentwire.Error{unavailable, unavailable, unavailable}, 0,
			[]rowWrite{{0, ""}, {0, ""}, {0, ""}}, []time.Duration{5 * time.Second, 20 * time.Second}, agentwire.StateFailed},
		{"a new claim goes on from the tries the server stored",
			[]*agentwire.Error{newer, nil, nil}, 1,
			[]rowWrite{{0, ""}, {0, "DOC_NEWER_CONTENT"}, {1, ""}}, []time.Duration{20 * time.Second}, agentwire.StateDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			writes, paused, ends := carriedOut(t, tc.answers, 2, tc.tried)
			if !slices.Equal(writes, tc.writes) {
				t.Errorf("sends = %+v, want %+v", writes, tc.writes)
			}
			if !slices.Equal(paused, tc.paused) {
				t.Errorf("pauses between the sends = %v, want %v", paused, tc.paused)
			}
			if len(ends) != 1 || ends[0].State != tc.end {
				t.Errorf("ends = %+v, want one %s", ends, tc.end)
			}
		})
	}
}
