package goingagent

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

type boundWriter struct {
	clock   *fakeClock
	took    time.Duration
	written changeplan.Written

	mu     sync.Mutex
	bounds []changeplan.Bound
	inputs []string
}

func (b *boundWriter) Write(_ context.Context, bound changeplan.Bound, _, input string) (changeplan.Written, error) {
	b.mu.Lock()
	b.bounds = append(b.bounds, bound)
	b.inputs = append(b.inputs, input)
	b.mu.Unlock()
	if b.clock != nil {
		b.clock.advance(b.took)
	}
	return b.written, nil
}

type boundProser struct {
	clock  *fakeClock
	took   time.Duration
	paced  time.Duration
	tokens int

	mu     sync.Mutex
	bounds []going.Bound
}

func (b *boundProser) Prose(_ context.Context, bound going.Bound, _, _ string, onText func(string) error) (going.Prosed, error) {
	b.mu.Lock()
	b.bounds = append(b.bounds, bound)
	b.mu.Unlock()
	if b.clock != nil {
		b.clock.advance(b.took)
	}
	return going.Prosed{Words: "three", Tokens: b.tokens, Paced: b.paced}, onText("three")
}

// levelWire answers each prose grant with the bound of a Fast run and every other call with 200.
func levelWire(prose *atomic.Int32, bound *agentwire.ProseBound) *fakeWire {
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if request.Kind == agentwire.KindGrant && request.Prose {
			prose.Add(1)
			return agentwire.CallAnswer{Status: 200, Bound: bound}, nil
		}
		return agentwire.CallAnswer{Status: 200}, nil
	}
	return wire
}

func TestEachProseCallIsChargedAtItsGrantAndWrittenWithinItsLevel(t *testing.T) {
	t.Parallel()
	fast := &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"}
	want := changeplan.Bound{OutputTokens: 4000, Effort: "low"}
	t.Run("a plan's words and an answer's", func(t *testing.T) {
		t.Parallel()
		var prose atomic.Int32
		writer, proser := &boundWriter{}, &boundProser{}
		work := NewWork(&Agent{Wire: levelWire(&prose, fast), Writer: writer, Proser: proser},
			agentwire.ClaimedRun{ID: "run-level", LeaseToken: "lease-level", Level: "fast"})
		if _, err := work.Write(t.Context(), "Write a title.", "the export page"); err != nil {
			t.Fatal(err)
		}
		if _, err := work.Question().Write(t.Context(), "Answer.", "How many?", func(string) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if got := prose.Load(); got != 2 {
			t.Errorf("the server was asked to charge %d prose calls, want one for each of the 2 writes", got)
		}
		if len(writer.bounds) != 1 || writer.bounds[0] != want {
			t.Errorf("the plan's writer got bounds %+v, want the run's level %+v once", writer.bounds, want)
		}
		if len(proser.bounds) != 1 || proser.bounds[0] != want {
			t.Errorf("the answer's model got bounds %+v, want the run's level %+v once", proser.bounds, want)
		}
	})
	t.Run("a grant with no bound writes nothing", func(t *testing.T) {
		t.Parallel()
		var prose atomic.Int32
		writer := &boundWriter{}
		work := NewWork(&Agent{Wire: levelWire(&prose, nil), Writer: writer},
			agentwire.ClaimedRun{ID: "run-unbound", LeaseToken: "lease-unbound"})
		_, err := work.Write(t.Context(), "Write a title.", "the export page")
		if refusal := refusalOf(err); refusal == nil || refusal.Code != apicode.AgentCallFailed.FrameName() {
			t.Errorf("Write = %v, want CALL_FAILED for a grant that sent no bound", err)
		}
		if len(writer.bounds) != 0 {
			t.Errorf("the writer was called with %+v, want no call", writer.bounds)
		}
	})
	t.Run("a refused charge writes nothing", func(t *testing.T) {
		t.Parallel()
		writer := &boundWriter{}
		wire := &fakeWire{}
		wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentCallBudget.FrameName(), Message: "the run has spent its model calls"}
		}
		work := NewWork(&Agent{Wire: wire, Writer: writer}, agentwire.ClaimedRun{ID: "run-spent", LeaseToken: "lease-spent"})
		_, err := work.Write(t.Context(), "Write a title.", "the export page")
		if refusal := refusalOf(err); refusal == nil || refusal.Code != apicode.AgentCallBudget.FrameName() {
			t.Errorf("Write = %v, want the server's CALL_BUDGET", err)
		}
		if len(writer.bounds) != 0 {
			t.Errorf("the writer was called with %+v, want no call", writer.bounds)
		}
	})
}

func TestAPeriodReportsWhatItSpent(t *testing.T) {
	t.Parallel()
	clock := newClock()
	var prose atomic.Int32
	wire := levelWire(&prose, &agentwire.ProseBound{OutputTokens: 8000, Effort: "medium"})
	answer := wire.answer
	wire.answer = func(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		switch {
		case request.Kind == agentwire.KindDecision:
			clock.advance(2 * time.Second)
			return agentwire.CallAnswer{Status: 200, Decision: &agentwire.DecisionAnswer{Answers: decided(nil, nil, request.Decision).Answers, Tokens: 11}}, nil
		case readOf(request) != "":
			clock.advance(3 * time.Second)
			return agentwire.CallAnswer{Status: 200, Body: []byte(`{"key":"DEMO-1"}`)}, nil
		case request.Row != nil:
			clock.advance(4 * time.Second)
		}
		return answer(ctx, request)
	}
	writer := &boundWriter{clock: clock, took: 5 * time.Second, written: changeplan.Written{Words: "a title", Tokens: 7, Paced: time.Second}}
	proser := &boundProser{clock: clock, took: 6 * time.Second, paced: 2 * time.Second, tokens: 5}
	agent := &Agent{Wire: wire, Writer: writer, Proser: proser, Now: clock.Now}
	started := clock.Now()
	work := NewWork(agent, agentwire.ClaimedRun{ID: "run-spend", LeaseToken: "lease-spend"})
	ctx := t.Context()
	if _, err := work.Decide(ctx, json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := work.Issue(ctx, "DEMO-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := work.Write(ctx, "Write a title.", "the export page"); err != nil {
		t.Fatal(err)
	}
	if _, err := work.Question().Write(ctx, "Answer.", "How many?", func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	row := work.request(agentwire.KindRoute)
	row.Row = &agentwire.PlanRow{Plan: 1, Row: 0}
	if refusal := work.write(ctx, row, time.Time{}, 1); refusal != nil {
		t.Fatal(refusal)
	}
	want := agentwire.Budget{WorkingMS: 20000, Tokens: 23, ModelMS: 10000, PaceMS: 3000, ToolMS: 7000}
	if got := work.used(started); got != want {
		t.Errorf("used = %+v, want %+v", got, want)
	}
}

func TestAnEndReportsWhatItsPeriodSpent(t *testing.T) {
	t.Parallel()
	clock := newClock()
	wire := &fakeWire{}
	wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
		clock.advance(40 * time.Second)
		return agentwire.CallAnswer{Status: 200}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-end", LeaseToken: "lease-end", Rows: []agentwire.PlanRun{
		{PlanRow: agentwire.PlanRow{Plan: 3, Row: 0}, Tool: "dispatch_issue", Arguments: json.RawMessage(`{"issue":"DEMO-1","status":"done"}`)},
		{PlanRow: agentwire.PlanRow{Plan: 3, Row: 1}, Tool: "dispatch_issue", Arguments: json.RawMessage(`{"issue":"DEMO-2","status":"done"}`)},
	}}
	(&Agent{Wire: wire, Now: clock.Now}).Work(t.Context(), run)
	var ends []agentwire.EndRequest
	for _, e := range wire.seen() {
		if e.end != nil {
			ends = append(ends, *e.end)
		}
	}
	want := agentwire.Budget{WorkingMS: 80000, ToolMS: 80000}
	if len(ends) != 1 || ends[0].State != agentwire.StateDone || ends[0].Used != want {
		t.Errorf("ends = %+v, want one done that used %+v", ends, want)
	}
}
