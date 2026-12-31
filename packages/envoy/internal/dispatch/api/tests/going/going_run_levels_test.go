//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/testwait"
)

// boundProse stands in for the command-bar model and keeps the bound of each call it takes.
type boundProse struct {
	titles string
	fault  agentloop.Fault
	bounds chan changeplan.Bound
}

func (p *boundProse) Write(_ context.Context, bound changeplan.Bound, _, _ string) (changeplan.Written, error) {
	p.bounds <- bound
	if p.fault != "" {
		return changeplan.Written{Tokens: apitest.ProseTokens}, changeplan.ModelFault{Fault: p.fault, Detail: "status 200"}
	}
	return changeplan.Written{Words: p.titles, Tokens: apitest.ProseTokens}, nil
}

func newBoundProse() *boundProse {
	return &boundProse{titles: `{"issues":[{"title":"Test the navigation beacon"}]}`, bounds: make(chan changeplan.Bound, 8)}
}

func setRunCalls(t *testing.T, w testserver.CommandWitness, id string, calls int) {
	t.Helper()
	apitest.SeedExec(t, w.Db, "the model calls an earlier period made", `update going_runs set budget_used = budget_used || jsonb_build_object('calls', $2::int)
		where id = $1::uuid`, id, calls)
}

// TestEachLevelBoundsTheModelCallsOfARun gives a run of each level the model calls of its level
// but two, and reads where it stops: after two more decisions, at the call budget, with Continue.
func TestEachLevelBoundsTheModelCallsOfARun(t *testing.T) {
	t.Parallel()
	for level, calls := range map[string]int{"fast": 6, "standard": 24, "deep": 80} {
		t.Run(level, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			words, yes := w.ChildrenToRaise(t, 3)
			var made atomic.Int64
			testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: yes, Seen: func([]byte) { made.Add(1) }})
			api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
			path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do", Level: level})
			setRunCalls(t, w, apitest.RunIDOf(path), calls-2)
			testserver.RunPlanner(t, w.Server)
			run := w.Settled(t, path)
			testserver.RequireStoppedAtBound(t, w, run, "CALL_BUDGET")
			if !strings.Contains(testserver.StopReason(run), fmt.Sprintf("the %d model calls a %s run may", calls, level)) {
				t.Errorf("the run says %q; want the %d calls of a %s run", testserver.StopReason(run), calls, level)
			}
			if got := made.Load(); got != 2 {
				t.Errorf("a %s run with 2 of its %d calls left made %d decisions", level, calls, got)
			}
			if used := testserver.RunUsedOf(t, w, run.ID); used.Calls != calls {
				t.Errorf("the run's record holds %d calls; want %d", used.Calls, calls)
			}
		})
	}
}

// TestEachLevelBoundsTheOutputTokensAndEffortOfEachCall reads the bound of the prose call that a
// run of each level makes.
func TestEachLevelBoundsTheOutputTokensAndEffortOfEachCall(t *testing.T) {
	t.Parallel()
	for level, want := range map[string]changeplan.Bound{
		"fast": {OutputTokens: 4000, Effort: "low"}, "standard": {OutputTokens: 8000, Effort: "medium"}, "deep": {OutputTokens: 16000, Effort: "high"},
	} {
		t.Run(level, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
			prose := newBoundProse()
			api.ServerDepsForTest(w.Server).ChangeWriter = prose
			testserver.RunPlanner(t, w.Server)
			path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test for " + apitest.CommandWitnessProject, Line: "do", Level: level})
			if got := testwait.Receive(t, "the run's prose call", prose.bounds); got != want {
				t.Fatalf("a %s run's prose call may write %d tokens at %q effort; want %d at %q", level, got.OutputTokens, got.Effort, want.OutputTokens, want.Effort)
			}
			w.Reaches(t, path, "waiting")
		})
	}
}

// TestAProseCallIsOneOfTheRunsModelCalls counts the prose call of a run among its model calls,
// and refuses it to a run that has made the calls of its level.
func TestAProseCallIsOneOfTheRunsModelCalls(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	var made, beforeProse atomic.Int64
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject},
		Seen: func([]byte) { made.Add(1) }})
	prose := &countedProse{titles: `{"issues":[{"title":"Test the navigation beacon"}]}`, before: func() { beforeProse.Store(made.Load()) }}
	api.ServerDepsForTest(w.Server).ChangeWriter = prose
	words := "file a beacon test like " + issue + " for " + apitest.CommandWitnessProject

	stop := testserver.StartPausedPlanner(t, w.Server)
	first := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do", Level: "fast"})
	w.Reaches(t, first, "waiting")
	stop()
	if used := testserver.RunUsedOf(t, w, apitest.RunIDOf(first)); used.Calls != int(made.Load())+1 || prose.calls.Load() != 1 {
		t.Fatalf("a run of %d decisions and %d prose calls saved %d model calls; want each counted", made.Load(), prose.calls.Load(), used.Calls)
	}

	const fastCalls = 6
	second := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do", Level: "fast"})
	setRunCalls(t, w, apitest.RunIDOf(second), fastCalls-int(beforeProse.Load()))
	made.Store(0)
	testserver.RunPlanner(t, w.Server)
	testserver.RequireStoppedAtBound(t, w, w.Settled(t, second), "CALL_BUDGET")
	if made.Load() != beforeProse.Load() || prose.calls.Load() != 1 {
		t.Fatalf("a run whose decisions spent its last calls made %d decisions and %d prose calls in all; want %d and no second prose call",
			made.Load(), prose.calls.Load(), beforeProse.Load())
	}
}

type countedProse struct {
	titles string
	before func()
	calls  atomic.Int64
}

func (p *countedProse) Write(context.Context, changeplan.Bound, string, string) (changeplan.Written, error) {
	p.before()
	p.calls.Add(1)
	return changeplan.Written{Words: p.titles, Tokens: apitest.ProseTokens}, nil
}

// TestAModelCallPastItsDeadlineStopsTheRunAtThatBound: a decision call held past its 200 ms
// deadline, and a prose call whose model reports it went past its time, stop the run at
// MODEL_CALL_TIME, as R10 says of a bound: the run is stopped, not failed, keeps its steps and
// offers Continue. The decision held is the one of the new issue's values, which comes after the
// run read the issue its words name: the run's first decision, of its line, comes before any step.
func TestAModelCallPastItsDeadlineStopsTheRunAtThatBound(t *testing.T) {
	t.Parallel()
	for _, late := range []string{"a decision call", "a prose call"} {
		t.Run(late, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			decisions := &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}}
			prose := newBoundProse()
			if late == "a decision call" {
				decisions.Held, decisions.Left, decisions.Release, decisions.HoldOn = make(chan struct{}, 4), make(chan struct{}), make(chan struct{}), `"project:$0"`
			} else {
				prose.fault = agentloop.FaultTime
			}
			testserver.ScriptDecisions(t, w.Server, decisions)
			api.ServerDepsForTest(w.Server).ChangeWriter = prose
			testserver.RunPlanner(t, w.Server, func(_ *goingagent.Agent, a *core.AgentListener) {
				*core.AgentListenerDecisionTimeForTest(a) = 200 * time.Millisecond
			})
			run := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test like " + issue + " for " + apitest.CommandWitnessProject, Line: "do"}))
			testserver.RequireStoppedAtBound(t, w, run, "MODEL_CALL_TIME")
			if !strings.HasSuffix(testserver.StopReason(run), core.GoingBoundContinueForTest) {
				t.Errorf("the run says %q; want it to say %q", testserver.StopReason(run), core.GoingBoundContinueForTest)
			}
		})
	}
}

// TestARunCutAtItsOutputTokensStopsAtThatBound gives a run a prose call that the model cut at its
// output tokens.
func TestARunCutAtItsOutputTokensStopsAtThatBound(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
	prose := newBoundProse()
	prose.fault = agentloop.FaultLength
	api.ServerDepsForTest(w.Server).ChangeWriter = prose
	testserver.RunPlanner(t, w.Server)
	run := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test like " + issue + " for " + apitest.CommandWitnessProject, Line: "do", Level: "fast"}))
	testserver.RequireStoppedAtBound(t, w, run, "OUTPUT_TOKEN_BUDGET")
	if !strings.Contains(testserver.StopReason(run), "the 4000 tokens a call of a fast run may") {
		t.Errorf("the run says %q; want the 4000 tokens of a fast run's call", testserver.StopReason(run))
	}
}
