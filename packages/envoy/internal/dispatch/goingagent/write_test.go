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
	last  bool
	named string
}

func carriedOut(t *testing.T, refusals []*agentwire.Error, rows int, lastClaim bool) ([]rowWrite, []agentwire.EndRequest) {
	t.Helper()
	clock := newClock()
	var mu sync.Mutex
	next := 0
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		mu.Lock()
		defer mu.Unlock()
		if next == len(refusals) {
			t.Errorf("write %d past the %d the test answers", next+1, len(refusals))
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.InternalError.Name(), Message: "unanswered"}
		}
		refusal := refusals[next]
		next++
		clock.advance(40 * time.Second)
		if refusal != nil {
			return agentwire.CallAnswer{}, refusal
		}
		return agentwire.CallAnswer{Status: 200}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-rows", LeaseToken: "lease-rows", Person: "person@example.com", LastClaim: lastClaim}
	for row := range rows {
		run.Rows = append(run.Rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: 7, Row: row},
			Tool: "dispatch_issue", Arguments: json.RawMessage(`{"issue":"DEMO-1","status":"done"}`)})
	}
	(&Agent{Wire: wire, Now: clock.Now}).Work(t.Context(), run)
	var writes []rowWrite
	var ends []agentwire.EndRequest
	for _, e := range wire.seen() {
		switch {
		case e.call != nil && e.call.Row != nil:
			named := ""
			if e.call.Named != nil {
				named = e.call.Named.Reason
			}
			writes = append(writes, rowWrite{row: e.call.Row.Row, last: e.call.Last, named: named})
		case e.end != nil:
			ends = append(ends, *e.end)
		}
	}
	return writes, ends
}

func TestAWriteTriesLastOnceItsRowTimePassesAndNamesItsRefusal(t *testing.T) {
	t.Parallel()
	newer := &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "the document is newer", Reason: "DOC_NEWER_CONTENT"}
	contended := &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "the parent is contended", Reason: "PARENT_CONTENDED"}
	unavailable := &agentwire.Error{Code: apicode.AgentSignInUnavailable.FrameName(), Message: "sign-in is unavailable"}
	t.Run("each change of the last claim gets its retries before its final call", func(t *testing.T) {
		t.Parallel()
		writes, ends := carriedOut(t, []*agentwire.Error{newer, unavailable, nil, contended, nil}, 2, true)
		want := []rowWrite{
			{row: 0},
			{row: 0, named: "DOC_NEWER_CONTENT"},
			{row: 0, last: true, named: "DOC_NEWER_CONTENT"},
			{row: 1},
			{row: 1, named: "PARENT_CONTENDED"},
		}
		if len(writes) != len(want) {
			t.Fatalf("writes = %+v, want %+v", writes, want)
		}
		for i := range want {
			if writes[i] != want[i] {
				t.Errorf("write %d = %+v, want %+v", i+1, writes[i], want[i])
			}
		}
		if len(ends) != 1 || ends[0].State != agentwire.StateDone {
			t.Errorf("ends = %+v, want one done", ends)
		}
	})
	t.Run("a claim before the last makes no final call once its row time passes", func(t *testing.T) {
		t.Parallel()
		writes, ends := carriedOut(t, []*agentwire.Error{unavailable, unavailable}, 2, false)
		want := []rowWrite{{row: 0}, {row: 0}}
		if len(writes) != len(want) {
			t.Fatalf("writes = %+v, want %+v", writes, want)
		}
		for i := range want {
			if writes[i] != want[i] {
				t.Errorf("write %d = %+v, want %+v", i+1, writes[i], want[i])
			}
		}
		if len(ends) != 1 || ends[0].State != agentwire.StateUnfinished || ends[0].Reason != "" {
			t.Errorf("ends = %+v, want one unfinished", ends)
		}
	})
	t.Run("a last try refused again leaves the run unfinished", func(t *testing.T) {
		t.Parallel()
		writes, ends := carriedOut(t, []*agentwire.Error{unavailable, unavailable, unavailable}, 2, true)
		want := []rowWrite{{row: 0}, {row: 0}, {row: 0, last: true}}
		if len(writes) != len(want) {
			t.Fatalf("writes = %+v, want %+v", writes, want)
		}
		for i := range want {
			if writes[i] != want[i] {
				t.Errorf("write %d = %+v, want %+v", i+1, writes[i], want[i])
			}
		}
		if len(ends) != 1 || ends[0].State != agentwire.StateUnfinished || ends[0].Reason != "" {
			t.Errorf("ends = %+v, want one unfinished", ends)
		}
	})
}

func TestALastTryWhoseTimeRanOutLeavesEachChangeLeftUntried(t *testing.T) {
	t.Parallel()
	wire := &fakeWire{}
	wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
		return agentwire.CallAnswer{Status: 500}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-late", LeaseToken: "lease-late", Person: "person@example.com", LastClaim: true}
	for row := range 3 {
		run.Rows = append(run.Rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: 7, Row: row},
			Tool: "dispatch_issue", Arguments: json.RawMessage(`{"issue":"DEMO-1","status":"done"}`)})
	}
	(&Agent{Wire: wire, LastClaimTime: time.Nanosecond}).Work(t.Context(), run)
	var untried []int
	var ends []agentwire.EndRequest
	for _, e := range wire.seen() {
		switch {
		case e.call != nil && e.call.Row != nil:
			if !e.call.Last || !e.call.Untried || e.call.WithinMS != 0 {
				t.Errorf("change %d was called with last=%t untried=%t within_ms=%d, want one untried last call and no try", e.call.Row.Row+1, e.call.Last, e.call.Untried, e.call.WithinMS)
			}
			untried = append(untried, e.call.Row.Row)
		case e.end != nil:
			ends = append(ends, *e.end)
		}
	}
	if !slices.Equal(untried, []int{0, 1, 2}) {
		t.Errorf("the untried calls named changes %v, want each change once in order: [0 1 2]", untried)
	}
	if len(ends) != 1 || ends[0].State != agentwire.StateDone {
		t.Errorf("the run ended %+v, want done once each change is kept", ends)
	}
}
