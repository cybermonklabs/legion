//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARunKeepsItsBoundsAndItsRecord holds check c11 on the server's planner: a run keeps the
// bounds of its level, its record and its credential, and survives a restart. The History and
// the Inbox halves of c11 are held where those reads are built.
func TestARunKeepsItsBoundsAndItsRecord(t *testing.T) {
	t.Parallel()

	t.Run("a fast run stops before its seventh model call", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		words, yes := w.ChildrenToRaise(t, 7)
		var made atomic.Int64
		testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: yes, Seen: func([]byte) { made.Add(1) }})
		api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
		testserver.RunPlanner(t, w.Server)

		standard := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do", Level: "standard"}))
		if strings.HasPrefix(testserver.StopReason(standard), "CALL_BUDGET") || made.Load() <= 6 {
			t.Fatalf("the request at Standard made %d decisions and ended %s %q; want it to need more than a fast run's 6 calls",
				made.Load(), standard.State, testserver.StopReason(standard))
		}
		made.Store(0)
		fast := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do", Level: "fast"}))
		testserver.RequireStoppedAtBound(t, w, fast, "CALL_BUDGET")
		if got := made.Load(); got != 6 {
			t.Fatalf("a fast run made %d decisions; want 6, and no seventh", got)
		}
	})

	t.Run("a plan that waits gets a new period when it is approved", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}})
		api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
		testserver.RunPlanner(t, w.Server)
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close " + issue, Line: "do", Level: "fast"})
		w.Reaches(t, path, "waiting")
		planned := testserver.RunUsedOf(t, w, apitest.RunIDOf(path))
		facts.Exec(t, w.Db.Pool, `update going_runs set created_at = created_at - interval '10 minutes',
			first_step_at = first_step_at - interval '10 minutes', first_text_at = first_text_at - interval '10 minutes'
			where id = $1::uuid`, apitest.RunIDOf(path))
		w.Approve(t, path)
		run := w.Settled(t, path)
		if run.State != "done" {
			t.Fatalf("a plan approved after 10 minutes of waiting ended %s %q; want its change made in a new period", run.State, testserver.StopReason(run))
		}
		w.RequireRowsDone(t, run, 1)
		if used := testserver.RunUsedOf(t, w, run.ID); used.WorkingMS-planned.WorkingMS >= time.Minute.Milliseconds() {
			t.Fatalf("carrying out the plan added %d ms of work; the time it waited is in no period", used.WorkingMS-planned.WorkingMS)
		}
	})

	t.Run("a restart during a judgment plans the run again from the start", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		var intents atomic.Int64
		counted := func(body []byte) {
			if bytes.Contains(body, []byte(`"op:status"`)) {
				intents.Add(1)
			}
		}
		held := make(chan struct{}, 4)
		script := testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Held: held, Left: make(chan struct{}), HoldOn: `"op:status"`, Seen: counted})
		api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
		stop := testserver.StartPausedPlanner(t, w.Server)
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
		testwait.Receive(t, "the planner's first judgment", held)
		stop()
		if lease := testserver.ReadRunLease(t, w, apitest.RunIDOf(path)); lease.State != "working" || lease.Owner != apitest.PlannerInstance {
			t.Fatalf("the run whose planner stopped in a judgment is %+v; want it left under the stopped planner's lease", lease)
		}
		testserver.EndLeases(t, w, apitest.RunIDOf(path))
		script.Store(&apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}, Seen: counted})
		testserver.RunPlanner(t, w.Server)
		if plan := w.Reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) != 1 {
			t.Fatalf("the run planned again under its id holds %+v; want the close", plan)
		}
		if got := intents.Load(); got != 2 {
			t.Fatalf("the run asked what the words ask for %d times; want twice, once in each period", got)
		}
	})

	t.Run("a restart between two writes makes each change once", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		titles := []string{"Paint the hull", "Check the anchor chain"}
		var changes []agentwire.PlanChange
		for _, title := range titles {
			changes = append(changes, apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{
				"project": apitest.CommandWitnessProject, "title": title}))
		}
		path, _ := w.Propose(t, "file the ship's work", changes...)
		plan := w.ReadPlan(t, path)
		apitest.RequireCommandStatus(t, "approve the two changes", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
		process, restart := context.WithCancel(t.Context())
		defer restart()
		routes, writes, stopping := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32), http.NewServeMux()
		stopping.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
			if writes.Add(1) != 1 {
				routes.ServeHTTP(out, r)
				return
			}
			routes.ServeHTTP(httptest.NewRecorder(), r)
			restart()
			core.WriteJSON(out, http.StatusInternalServerError, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "internal server error"})
		})
		testserver.GoingWritesOf(w.Server).Put(stopping)
		agent, first := testserver.AgentOf(w.Server, process)
		agent.Instance, agent.RowTime = "first-owner", time.Hour
		claim, refusal := apiMoveGoing.AgentListenerClaimForTest(first, process, agentwire.ClaimRequest{Instance: agent.Instance})
		if refusal != nil || claim.Run == nil {
			t.Fatalf("the first planner claims the approved run: %+v, %v", claim.Run, refusal)
		}
		agent.Work(process, *claim.Run)
		made := func() map[string]int {
			counts := map[string]int{}
			for _, issue := range w.Issues(t) {
				counts[issue.Title]++
			}
			return counts
		}
		if before := made(); before[titles[0]] != 1 || before[titles[1]] != 0 {
			t.Fatalf("at the restart the changes were made %v; want the first once and the second not yet", before)
		}
		testserver.EndLeases(t, w, apitest.RunIDOf(path))
		w.PlannerCarriesOut(t, time.Hour)
		w.RequireRowsDone(t, w.Reaches(t, path, "done"), len(titles))
		after := made()
		for _, title := range titles {
			if after[title] != 1 {
				t.Errorf("%q was made %d times across the restart, want once", title, after[title])
			}
		}
	})

	t.Run("a run goes on when its bar closes", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
		prose := &apitest.HeldProse{Entered: make(chan string, 4), Release: make(chan struct{}), Titles: `{"issues":[{"title":"Test the navigation beacon"}]}`}
		api.ServerDepsForTest(w.Server).ChangeWriter = prose
		testserver.RunPlanner(t, w.Server)
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test for " + apitest.CommandWitnessProject, Line: "do"})

		page := httptest.NewServer(w.Alice)
		testcleanup.Add(t, page.Close)
		bar, closeBar := context.WithCancel(t.Context())
		request, err := http.NewRequestWithContext(bar, http.MethodGet, page.URL+path+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		stream, err := page.Client().Do(request)
		if err != nil || stream.StatusCode != http.StatusOK {
			t.Fatalf("the bar opens the run's events: %v %v", stream, err)
		}
		testwait.Receive(t, "the run's prose call while the bar is open", prose.Entered)
		closeBar()
		_ = stream.Body.Close()
		close(prose.Release)
		if plan := w.Reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) == 0 {
			t.Fatalf("the run whose bar closed planned %+v; want its plan", plan)
		}
	})

	t.Run("a second person reads none of the run", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}})
		api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
		testserver.RunPlanner(t, w.Server)
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
		w.Reaches(t, path, "waiting")
		for _, read := range []struct{ method, path string }{
			{http.MethodGet, path}, {http.MethodGet, path + "/plan"}, {http.MethodGet, path + "/events"},
		} {
			if res := apitest.DispatchRequest(t, w.Bob, read.method, read.path, nil, ""); res.Code != http.StatusNotFound {
				t.Errorf("a second person's %s %s answered %d %s; want 404", read.method, read.path, res.Code, res.Body)
			}
		}
		follow := apitest.DispatchRequest(t, w.Bob, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "and the hull", Line: "do", Continues: apitest.RunIDOf(path)}, "")
		if follow.Code != http.StatusNotFound {
			t.Errorf("a second person's follow-up of the first's conversation answered %d %s; want 404", follow.Code, follow.Body)
		}
	})

	t.Run("a revoked token stops the run at its next call", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		token := apitest.MintPersonalToken(t, w.Alice, "", "command starter", nil)
		var revoke sync.Once
		testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"},
			Seen: func([]byte) {
				revoke.Do(func() {
					apitest.RequireCommandStatus(t, "revoke the token", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, nil, ""), http.StatusNoContent)
				})
			}})
		api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
		testserver.RunPlanner(t, w.Server)
		started := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "close " + issue, Line: "do"}, token.Token)
		apitest.RequireCommandStatus(t, "start a run with a personal token", started, http.StatusCreated)
		run := w.Settled(t, apitest.CommandBarRuns+"/"+apitest.DecodeBody[struct{ ID string }](t, started).ID)
		if run.State != "stopped" || !strings.HasPrefix(testserver.StopReason(run), "TOKEN_REVOKED") {
			t.Fatalf("the run whose token was revoked is %s %q; want it stopped, naming the revoked token", run.State, testserver.StopReason(run))
		}
		if run.Plan != nil && len(run.Plan.Rows) > 0 {
			t.Fatalf("the run planned %+v after its token was revoked", run.Plan.Rows)
		}
	})
}
