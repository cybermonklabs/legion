//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

type stoppedBeforeRow struct {
	goingagent.Wire
	row  int
	once sync.Once
	stop func()
}

func (s *stoppedBeforeRow) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	if request.Row != nil && request.Row.Row == s.row {
		s.once.Do(s.stop)
	}
	return s.Wire.Call(ctx, request)
}

func TestAContinueCarriesOnTheApprovedChangesThatDidNotRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason string
	}{{"after_a_sign_out", "SESSION_ENDED: "}, {"after_a_stop", "STOPPED: "}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			const words = "comment on the timetable and rename the ferry work"
			titles := []string{"Ferry timetable", "Harbour rota", "Tide chart"}
			keys := make([]string, len(titles))
			for i, title := range titles {
				if i == 0 {
					keys[i] = testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, title)
					continue
				}
				keys[i] = apitest.CreatedIssue(t, title, apitest.CreateIssueUnder(t, w.Alice, apitest.CommandWitnessProject, title, "", nil)).Key
			}
			const note = "The timetable moves to the harbour office."
			changes := []agentwire.PlanChange{
				apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+keys[0]+"/comments", map[string]any{"body": note}),
				apitest.E4Rename(t, keys[1], "Renamed "+titles[1]),
				apitest.E4Rename(t, keys[2], "Renamed "+titles[2]),
			}
			path, _ := w.Propose(t, words, changes...)
			ticks := []apitest.CommandTick{{Row: 0, Tick: true}, {Row: 1, Tick: true}, {Row: 2, Tick: true}}
			apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, w.ReadPlan(t, path), ticks...), http.StatusOK)
			agent, run := w.PlannerClaims(t, time.Hour)
			agent.Wire = &stoppedBeforeRow{Wire: agent.Wire, row: 1, stop: func() {
				if tc.name == "after_a_sign_out" {
					if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(context.WithoutCancel(t.Context()), apitest.CommandWitnessAlice); err != nil {
						t.Errorf("sign alice out: %v", err)
					}
					return
				}
				res := apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "")
				if res.Code != http.StatusOK {
					t.Errorf("stop the run after its first change: %d %s", res.Code, res.Body)
				}
			}}
			agent.Work(t.Context(), run)
			stopped := apitest.RunIDOf(path)
			var state, reason string
			if err := w.Db.Pool.QueryRow(t.Context(), `select state, coalesce(stop_reason, '') from going_runs where id = $1::uuid`,
				stopped).Scan(&state, &reason); err != nil {
				t.Fatal(err)
			}
			if state != "stopped" || !strings.HasPrefix(reason, tc.reason) {
				t.Fatalf("the run ended %s %q after its first change, want stopped with %s", state, reason, tc.reason)
			}

			again := testserver.NewCookieCommandWitness(t, w.Db, false)
			moved := "Tide table"
			res := apitest.DispatchRequest(t, again.Alice, http.MethodPatch, "/api/v2/issues/"+keys[2], map[string]string{"title": moved}, "")
			apitest.RequireCommandStatus(t, "rename the third issue by hand", res, http.StatusOK)
			continued := apitest.DispatchRequest(t, again.Alice, http.MethodPost, apitest.CommandBarRuns,
				going.GoingRunInputForTest{Words: words, Continues: stopped}, "")
			apitest.RequireCommandStatus(t, "Continue", continued, http.StatusCreated)
			next := apitest.DecodeBody[struct{ ID string }](t, continued).ID
			again.PlannerCarriesOut(t, time.Hour)
			nextPath := apitest.CommandBarRuns + "/" + next
			read := apitest.DispatchRequest(t, again.Alice, http.MethodGet, nextPath+"/plan", nil, "")
			if read.Code != http.StatusOK {
				t.Fatalf("the Continue holds no plan of the changes that did not run: %d %s", read.Code, read.Body)
			}
			plan := apitest.DecodeBody[goingplan.Plan](t, read)
			type row struct {
				path, state string
				changed     bool
			}
			var got []row
			for _, r := range plan.Rows {
				var call struct{ Path string }
				if err := json.Unmarshal(r.Arguments, &call); err != nil {
					t.Fatal(err)
				}
				got = append(got, row{call.Path, r.State, r.ChangedSinceApproval})
			}
			want := []row{{"/api/v2/issues/" + keys[1], "waiting", false}, {"/api/v2/issues/" + keys[2], "waiting", true}}
			if plan.State != "waiting" || len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
				t.Fatalf("the Continue's plan is %s %+v, want the two changes that did not run, waiting for a new approval, the renamed issue changed since its approval, %+v",
					plan.State, got, want)
			}
			approve := []apitest.CommandTick{{Row: 0, Tick: true}, {Row: 1, Tick: true}}
			apitest.RequireCommandStatus(t, "approve the carried plan", again.Review(t, nextPath, plan, approve...), http.StatusOK)
			again.PlannerCarriesOut(t, time.Hour)

			var notes int
			if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2 and deleted_at is null`, keys[0], note).Scan(&notes); err != nil {
				t.Fatal(err)
			}
			if notes != 1 {
				t.Errorf("the comment stands %d times after the Continue, want once", notes)
			}
			apitest.E4IssueTitle(t, again.Alice, keys[1], "", "Renamed "+titles[1])
			apitest.E4IssueTitle(t, again.Alice, keys[2], "", "Renamed "+titles[2])
			twice := apitest.DispatchRequest(t, again.Alice, http.MethodPost, apitest.CommandBarRuns,
				going.GoingRunInputForTest{Words: words, Continues: stopped}, "")
			if got := apitest.DecodeBody[struct{ ID string }](t, twice).ID; twice.Code != http.StatusOK || got != next {
				t.Fatalf("a second Continue answered %d with run %s, want 200 with the run the first made, %s: %s", twice.Code, got, next, twice.Body)
			}
		})
	}
}

// TestAContinueWithNothingToCarryAsksAgain: the Retry under an answer sends the answer's words
// again as a follow-up of its run, which proposed no plan, so nothing is carried. The follow-up
// is a new run: the model is asked once more, and the new run's reply is its new answer. The
// same follow-up sent again answers 200 with that run and asks the model nothing.
func TestAContinueWithNothingToCarryAsksAgain(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	const words = "when does the winter ferry leave"
	const first, again = "The winter ferry leaves at nine.", "The winter ferry leaves at ten, from the north pier."
	c := w.Converse(t, w.Alice)
	c.Ask(t, words, first, &apitest.ScriptedDecisions{})
	answered := c.Last
	if run := w.Reaches(t, apitest.CommandBarRuns+"/"+answered, "done"); !strings.Contains(run.Reply, first) {
		t.Fatalf("the first run replied %q, want %q", run.Reply, first)
	}
	if plan := apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.CommandBarRuns+"/"+answered+"/plan", nil, ""); !strings.Contains(plan.Body.String(), "GOING_PLAN_NOT_FOUND") {
		t.Fatalf("the answered run has a plan, so a Continue of it carries something: %d %s", plan.Code, plan.Body)
	}
	calls := c.Writer.Count()
	c.Ask(t, words, again, &apitest.ScriptedDecisions{})
	retried := c.Last
	if retried == answered {
		t.Fatalf("the Continue of %s answered that run, want a new one", answered)
	}
	if asked := c.Writer.Count() - calls; asked != 1 {
		t.Errorf("the Continue asked the model %d times, want once", asked)
	}
	if run := w.Reaches(t, apitest.CommandBarRuns+"/"+retried, "done"); !strings.Contains(run.Reply, again) || strings.Contains(run.Reply, first) {
		t.Errorf("the Continue replied %q, want the new answer %q alone", run.Reply, again)
	}
	twice := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		going.GoingRunInputForTest{Words: words, Line: "ask", Continues: answered}, "")
	if got := apitest.DecodeBody[struct{ ID string }](t, twice).ID; twice.Code != http.StatusOK || got != retried {
		t.Fatalf("a second Continue answered %d with run %s, want 200 with the run the first made, %s: %s", twice.Code, got, retried, twice.Body)
	}
	if asked := c.Writer.Count() - calls; asked != 1 {
		t.Errorf("the second Continue asked the model again: %d calls since the first answer, want 1", asked)
	}
}
