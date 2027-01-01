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
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// TestAContinueCarriesNoWordsOfADocumentItsPersonLost: the first run reads a document of VAULT, a
// private project, and proposes a rename and a comment that holds the document's words. Its person
// approves both, and the run stops before the comment. Once the person leaves VAULT, before the
// Continue or between the Continue and its approval, the Continue's plan holds none of the
// document's words and no comment is written; so too for a Continue of a Continue. A Continue
// that carries nothing says why, in words that name nothing of the document. While the person
// stays in VAULT, the Continue carries the comment on and writes it.
func TestAContinueCarriesNoWordsOfADocumentItsPersonLost(t *testing.T) {
	t.Parallel()
	const (
		words  = "rename the rota and tell the timetable what the vault notes say"
		secret = "the brass key under the tide bell"
		note   = "The east gate opens with " + secret + "."
	)
	for _, tc := range []struct {
		name  string
		chain bool
		loss  string
	}{
		{"never lost", false, ""},
		{"lost before the Continue", false, "before"},
		{"lost between the Continue and its approval", false, "between"},
		{"a Continue of a Continue, never lost", true, ""},
		{"a Continue of a Continue, lost before it", true, "before"},
		{"a Continue of a Continue, lost between it and its approval", true, "between"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			alice := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true}
			timetable := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			rota := apitest.CreatedIssue(t, "Harbour rota", apitest.CreateIssueUnder(t, w.Alice, apitest.CommandWitnessProject, "Harbour rota", "", nil)).Key
			vault := w.VaultIssue(t)
			notes := apitest.CreateSpecIssue(t, w.Alice, "VAULT", note+"\n")
			claim := func(t *testing.T) {
				t.Helper()
				agent, listener := testserver.AgentOf(w.Server, ctx)
				agent.Instance, agent.RowTime = apitest.PlannerWitness, time.Hour
				claimed, refusal := going.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: agent.Instance})
				if refusal == nil && claimed.Run != nil {
					agent.Work(ctx, *claimed.Run)
				}
			}
			approve := func(t *testing.T, path string) int {
				t.Helper()
				read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
				if read.Code != http.StatusOK {
					return read.Code
				}
				plan := apitest.DecodeBody[goingplan.Plan](t, read)
				ticks := make([]apitest.CommandTick, len(plan.Rows))
				for row := range plan.Rows {
					ticks[row] = apitest.CommandTick{Row: row, Tick: true}
				}
				return w.Review(t, path, plan, ticks...).Code
			}
			stopBefore := func(t *testing.T, path string, row int) {
				t.Helper()
				agent, run := w.PlannerClaims(t, time.Hour)
				if run.ID != apitest.RunIDOf(path) {
					t.Fatalf("the planner claimed run %s, want %s", run.ID, apitest.RunIDOf(path))
				}
				agent.Wire = &stoppedBeforeRow{Wire: agent.Wire, row: row, stop: func() {
					res := apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "")
					if res.Code != http.StatusOK {
						t.Errorf("stop the run before the comment: %d %s", res.Code, res.Body)
					}
				}}
				agent.Work(ctx, run)
			}
			continued := func(t *testing.T, from string) string {
				t.Helper()
				res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
					going.GoingRunInputForTest{Words: words, Continues: apitest.RunIDOf(from)}, "")
				apitest.RequireCommandStatus(t, "Continue", res, http.StatusCreated)
				return apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, res).ID
			}
			comments := func(t *testing.T) int {
				t.Helper()
				var count int
				if err := w.Db.Pool.QueryRow(ctx, `select count(*) from comments where issue_key = $1 and body = $2 and deleted_at is null`,
					timetable, note).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}

			first, _ := w.ProposeFrom(t, words, []string{"/api/v2/artifacts/" + notes.PrimaryArtifactID + "?include=text"},
				apitest.E4Rename(t, rota, "Renamed Harbour rota"),
				apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+timetable+"/comments", map[string]any{"body": note}))
			if code := approve(t, first); code != http.StatusOK {
				t.Fatalf("approve the first plan: %d", code)
			}
			stopBefore(t, first, 1)
			path := first
			if tc.chain {
				path = continued(t, first)
				claim(t)
				if code := approve(t, path); code != http.StatusOK {
					t.Fatalf("approve the first Continue's plan: %d", code)
				}
				stopBefore(t, path, 0)
			}
			if count := comments(t); count != 0 {
				t.Fatalf("control: the comment stands %d times before the last Continue, want none", count)
			}
			if tc.loss == "before" {
				w.LeaveVault(t, vault)
			}
			last := continued(t, path)
			claim(t)
			if tc.loss == "between" {
				w.LeaveVault(t, vault)
			}
			if hidden, err := api.ServerHidesRunWordsForTest(w.Server, ctx, alice, apitest.RunIDOf(first)); err != nil || hidden != (tc.loss != "") {
				t.Fatalf("control: the first run hides its words from alice: %t (%v), want %t", hidden, err, tc.loss != "")
			}
			read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, last+"/plan", nil, "")
			switch shown := strings.Contains(read.Body.String(), secret); {
			case tc.loss == "" && (read.Code != http.StatusOK || !shown):
				t.Fatalf("control: while alice reads VAULT, the last Continue's plan is %d %s, want the comment with the document's words", read.Code, read.Body)
			case tc.loss != "" && shown:
				t.Errorf("alice left VAULT %s the last Continue, and its plan holds the document's words: %s", tc.loss, read.Body)
			}
			if approve(t, last) == http.StatusOK {
				claim(t)
			}
			want := 0
			if tc.loss == "" {
				want = 1
			}
			if count := comments(t); count != want {
				t.Errorf("the comment stands %d times after the last Continue, want %d", count, want)
			}
			if tc.loss == "" {
				return
			}
			for _, part := range []string{"", "/plan"} {
				if said := apitest.DispatchRequest(t, w.Alice, http.MethodGet, last+part, nil, "").Body.String(); strings.Contains(said, secret) {
					t.Errorf("after alice left VAULT, GET %s holds the document's words: %s", last+part, said)
				}
			}
			if tc.loss != "before" {
				return
			}
			ended := apitest.DecodeBody[struct {
				State      string
				StopReason string `json:"stop_reason"`
			}](t, apitest.DispatchRequest(t, w.Alice, http.MethodGet, last, nil, ""))
			if ended.State != "stopped" || ended.StopReason == "" || strings.Contains(ended.StopReason, secret) ||
				strings.Contains(ended.StopReason, notes.Key) || strings.Contains(ended.StopReason, "VAULT") {
				t.Errorf("the Continue that carries nothing ended %s with %q, want it stopped with why, naming nothing of the document", ended.State, ended.StopReason)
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
