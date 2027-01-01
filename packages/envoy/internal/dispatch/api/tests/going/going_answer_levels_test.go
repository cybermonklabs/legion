//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/testwait"
)

// answerProse stands in for the chat model of a panel answer and keeps the bound of each call.
type answerProse struct {
	fault  agentloop.Fault
	bounds chan going.Bound
	calls  atomic.Int64
}

func (p *answerProse) Run(context.Context, going.Request, func(going.Event) error) error { return nil }

func (p *answerProse) Prose(_ context.Context, bound going.Bound, _, _ string, onText func(string) error) (going.Prosed, error) {
	p.calls.Add(1)
	p.bounds <- bound
	if p.fault != "" {
		_ = onText("The ferry leaves")
		return going.Prosed{Tokens: apitest.ProseTokens}, going.ProseFault{Fault: p.fault, Status: http.StatusOK}
	}
	return going.Prosed{Words: "The winter ferry timetable is the subject of an issue of this project.", Tokens: apitest.ProseTokens}, nil
}

var _ goingagent.Proser = (*answerProse)(nil)

// TestEachLevelBoundsTheCallsOfAnAnswer reads the prose call of a panel answer at each level: it
// takes the output tokens and effort of the run's level, it is one of the run's model calls, an
// answer that the model cut at those tokens stops the run at that bound, with Continue, and an
// answer whose model sends nothing more for its time (going.ProseTime) stops the run at
// MODEL_CALL_TIME, with Continue.
func TestEachLevelBoundsTheCallsOfAnAnswer(t *testing.T) {
	t.Parallel()
	for level, want := range map[string]going.Bound{
		"fast": {OutputTokens: 4000, Effort: "low"}, "standard": {OutputTokens: 8000, Effort: "medium"}, "deep": {OutputTokens: 16000, Effort: "high"},
	} {
		t.Run(level, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
			var made atomic.Int64
			testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Seen: func([]byte) { made.Add(1) }})
			prose := &answerProse{bounds: make(chan going.Bound, 8)}
			api.ServerDepsForTest(w.Server).Answerer, api.ServerDepsForTest(w.Server).ChangeWriter = prose, apitest.ScriptedTitles("")
			testserver.RunPlanner(t, w.Server)
			run := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "when does the winter ferry leave", Line: "ask", Level: level}))
			if got := testwait.Receive(t, "the answer's prose call", prose.bounds); got != want {
				t.Fatalf("a %s answer's prose call may write %d tokens at %q effort; want %d at %q", level, got.OutputTokens, got.Effort, want.OutputTokens, want.Effort)
			}
			if run.State != "done" {
				t.Fatalf("the answer ended %s %q; want it done", run.State, testserver.StopReason(run))
			}
			if used := testserver.RunUsedOf(t, w, run.ID); prose.calls.Load() != 1 || used.Calls != int(made.Load())+1 {
				t.Fatalf("an answer of %d decisions and %d prose calls saved %d model calls; want one prose call and each counted", made.Load(), prose.calls.Load(), used.Calls)
			}
		})
	}
	t.Run("cut at its output tokens", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
		testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{})
		api.ServerDepsForTest(w.Server).Answerer = &answerProse{fault: agentloop.FaultLength, bounds: make(chan going.Bound, 8)}
		api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
		testserver.RunPlanner(t, w.Server)
		run := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "when does the winter ferry leave", Line: "ask", Level: "fast"}))
		testserver.RequireStoppedAtBound(t, w, run, "OUTPUT_TOKEN_BUDGET")
	})
	t.Run("quiet past its time", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
		testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{})
		api.ServerDepsForTest(w.Server).Answerer = &answerProse{fault: agentloop.FaultTime, bounds: make(chan going.Bound, 8)}
		api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
		testserver.RunPlanner(t, w.Server)
		run := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "when does the winter ferry leave", Line: "ask", Level: "fast"}))
		testserver.RequireStoppedAtBound(t, w, run, "MODEL_CALL_TIME")
		if !strings.HasSuffix(testserver.StopReason(run), core.GoingBoundContinueForTest) {
			t.Errorf("the quiet answer's run says %q; want it to say %q", testserver.StopReason(run), core.GoingBoundContinueForTest)
		}
	})
}

// slowProse writes an answer in pieces, apart pieces of time, as a model that keeps writing does.
// bounded says whether its call's context had a deadline.
type slowProse struct {
	answerProse
	pieces  []string
	apart   time.Duration
	bounded atomic.Bool
}

func (p *slowProse) Prose(ctx context.Context, _ going.Bound, _, _ string, onText func(string) error) (going.Prosed, error) {
	_, bounded := ctx.Deadline()
	p.bounded.Store(bounded)
	for _, piece := range p.pieces {
		select {
		case <-ctx.Done():
			return going.Prosed{Tokens: apitest.ProseTokens}, context.Cause(ctx)
		case <-time.After(p.apart):
		}
		if err := onText(piece); err != nil {
			return going.Prosed{Tokens: apitest.ProseTokens}, err
		}
	}
	return going.Prosed{Words: strings.Join(p.pieces, ""), Tokens: apitest.ProseTokens}, nil
}

// TestAnAnswerThatKeepsWritingHasNoTimeLimit holds a panel answer whose prose call writes in
// pieces: the agent gives the call no deadline of its own, since the model's client gives up only
// on a call that sends no piece for its time, so a call that keeps sending pieces is not cut, and
// the answer is done.
func TestAnAnswerThatKeepsWritingHasNoTimeLimit(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{})
	prose := &slowProse{pieces: []string{"The winter ferry ", "leaves at noon ", "and again ", "at four."}, apart: 100 * time.Millisecond}
	api.ServerDepsForTest(w.Server).Answerer, api.ServerDepsForTest(w.Server).ChangeWriter = prose, apitest.ScriptedTitles("")
	testserver.RunPlanner(t, w.Server)
	run := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "when does the winter ferry leave", Line: "ask", Level: "fast"}))
	if run.State != "done" {
		t.Fatalf("an answer that kept writing for %v ended %s %q; want it done",
			time.Duration(len(prose.pieces))*prose.apart, run.State, testserver.StopReason(run))
	}
	if prose.bounded.Load() {
		t.Fatal("the answer's prose call worked under a deadline of the agent's; want none, as a run has no time limit")
	}
}
