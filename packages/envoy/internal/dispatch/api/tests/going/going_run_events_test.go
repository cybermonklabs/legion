//go:build testhooks

package going_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCommandBarTellsTheRunsReaderWhatBecameOfEachApprovedChange(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	made, closed, hidden, after := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"),
		w.FileIssue(t, "Harbour work"), w.FileIssue(t, "Pier work"), w.FileIssue(t, "Hull work")
	needing := apitest.GoingClose(t, after)
	needing.Needs = []int{1}
	path, _ := w.Propose(t, "close all four", apitest.GoingClose(t, made), apitest.GoingClose(t, closed), apitest.GoingClose(t, hidden), needing)
	apitest.RequireCommandStatus(t, "approve the four closes", w.Review(t, path, w.ReadPlan(t, path),
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}, apitest.CommandTick{Row: 2, Tick: true}, apitest.CommandTick{Row: 3, Tick: true}), http.StatusOK)
	w.AnswerWritesTo(closed, apicode.IssueClosed.Status(), core.ErrorBodyForTest{Code: apicode.IssueClosed.Name(), Error: "the issue is closed"})
	w.AnswerWritesTo(hidden, apicode.IssueClosed.Status(), core.ErrorBodyForTest{Code: apicode.IssueClosed.Name(), Error: apitest.CommandWitnessProject + "-9999 holds it"})
	w.PlannerCarriesOut(t, lastTryAtOnce)
	run := w.Reaches(t, path, "done")

	want := []apitest.StreamedRun{
		{Name: "row", Plan: 1, Row: 0, State: "done"},
		{Name: "row", Plan: 1, Row: 1, State: "failed"},
		{Name: "row", Plan: 1, Row: 2, State: "failed"},
		{Name: "row", Plan: 1, Row: 3, State: "skipped"},
		{Name: "end", State: "done"},
	}
	if told := w.RowsAndEnd(t, path); !slices.Equal(told, want) {
		t.Fatalf("the run's events are\n%+v\nwant\n%+v", told, want)
	}
	reasons := []string{"", "the issue is closed", core.GoingRowRefusedWordsForTest, "Change 2 was not made, and this one needs it."}
	for _, row := range run.Plan.Rows {
		if told := want[row.Number]; told.State != row.State || reasons[row.Number] != row.Reason {
			t.Fatalf("change %d reads %s %q, want %s %q", row.Number+1, row.State, row.Reason, told.State, reasons[row.Number])
		}
	}
}

func TestARowEventNamesNoIssueThatAReaderOfTheRunMayNotSee(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	child, grandchild, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Pier work"), w.VaultIssue(t)
	apitest.SeedExec(t, w.Db, "put the vault issue under the ferry issue", `update issues set parent_key = $1 where key = $2`, child, private)
	apitest.SeedExec(t, w.Db, "put the pier issue under the vault issue", `update issues set parent_key = $1 where key = $2`, private, grandchild)
	path, _ := w.Propose(t, "move it", agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]string{"issue": child, "parent": grandchild})})
	apitest.RequireCommandStatus(t, "approve the move", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	w.Reaches(t, path, "done")
	if row := w.ReadPlan(t, path).Rows[0]; row.State != "failed" || !strings.Contains(row.Reason, private) {
		t.Fatalf("control: the plan read gives %s %q, want the refusal that names %s", row.State, row.Reason, private)
	}
	token := w.FerryToken(t)
	apitest.RequireCommandStatus(t, "control: the token cannot read "+private, apitest.AgentRequest(t, w.Handler, http.MethodGet, "/api/v2/issues/"+private, nil, token), http.StatusNotFound)
	if events := apitest.AgentRequest(t, w.Handler, http.MethodGet, path+"/events", nil, token); events.Code != http.StatusOK || strings.Contains(events.Body.String(), private) {
		t.Errorf("a token for %s alone reads the events with %d, and they name %s:\n%s", apitest.CommandWitnessProject, events.Code, private, events.Body)
	}
	w.LeaveVault(t, private)
	if events := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/events", nil, ""); strings.Contains(events.Body.String(), private) {
		t.Errorf("after alice lost VAULT the events still name %s:\n%s", private, events.Body)
	}
}

func TestTheReplyInTheReadOfARunNamesNoKeyThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hidden string
		madeFrom     map[string]string
	}{
		{name: "a run that does not say what it read"},
		{name: "a run that says what it read", hidden: core.GoingWordsHiddenForTest, madeFrom: map[string]string{
			"an issue": `{"made_from":{"project":["VAULT"]}}`, "a project": `{"made_from":{"project":["FERRY","VAULT"]}}`,
			"the issue it was asked of": `{"made_from":{}}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			private := w.VaultIssue(t)
			token := w.FerryToken(t)
			replies := map[string]string{
				"an issue":                  "I found nothing to change on " + private + ". What should be different?",
				"a project":                 "I found no issue in VAULT that fits. Which issues do you mean?",
				"the issue it was asked of": "I cannot find " + private + ". Which issue do you mean?",
			}
			words := map[string]string{"an issue": "change this", "a project": "close the login bugs", "the issue it was asked of": "close " + strings.ToLower(private)}
			paths := map[string]string{}
			for name, reply := range replies {
				paths[name] = w.Ask(t, api.GoingRunInputForTest{Words: words[name], Line: "do"})
				data, err := json.Marshal(map[string]string{"text": reply})
				if err != nil {
					t.Fatal(err)
				}
				apitest.SeedExec(t, w.Db, "give the run its reply", `insert into going_run_events (run_id, sequence, name, data, created_at)
					select $1::uuid, coalesce(max(sequence), 0) + 1, 'reply', $2::jsonb, now() from going_run_events where run_id = $1::uuid`,
					strings.TrimPrefix(paths[name], apitest.CommandBarRuns+"/"), string(data))
				if tc.madeFrom != nil {
					apitest.SeedExec(t, w.Db, "save what the reply was made from", `insert into going_run_steps (run_id, step, kind, body, note)
						values ($1::uuid, 1, 'model', $2::jsonb, 'Replied')`, strings.TrimPrefix(paths[name], apitest.CommandBarRuns+"/"), tc.madeFrom[name])
				}
			}
			read := func(name string, res *httptest.ResponseRecorder) string {
				t.Helper()
				apitest.RequireCommandStatus(t, "read the run "+name, res, http.StatusOK)
				return apitest.DecodeBody[struct {
					Reply string `json:"reply"`
				}](t, res).Reply
			}
			for name, reply := range replies {
				if got := read(name, apitest.DispatchRequest(t, w.Alice, http.MethodGet, paths[name], nil, "")); got != reply {
					t.Errorf("control, %s: alice reads the reply %q, want %q", name, got, reply)
				}
				want := tc.hidden
				if name == "the issue it was asked of" || tc.madeFrom == nil && name == "a project" {
					want = reply
				}
				if got := read(name, apitest.AgentRequest(t, w.Handler, http.MethodGet, paths[name], nil, token)); got != want {
					t.Errorf("%s: a token for %s alone reads the reply %q, want %q", name, apitest.CommandWitnessProject, got, want)
				}
			}
			w.LeaveVault(t, private)
			for name, reply := range replies {
				want := tc.hidden
				if name == "the issue it was asked of" || tc.madeFrom == nil && name == "a project" {
					want = reply
				}
				if got := read(name, apitest.DispatchRequest(t, w.Alice, http.MethodGet, paths[name], nil, "")); got != want {
					t.Errorf("%s: after alice lost VAULT she reads the reply %q, want %q", name, got, want)
				}
			}
		})
	}
}

func TestAnUndoTellsTheRunsReaderWhichChangesWentBackAndWhichStayed(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	back, kept := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work")
	path, _ := w.Propose(t, "close both", apitest.GoingClose(t, back), apitest.GoingClose(t, kept))
	apitest.RequireCommandStatus(t, "approve both closes", w.Review(t, path, w.ReadPlan(t, path),
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 2)
	apitest.RequireCommandStatus(t, "Bob opens one again", apitest.DispatchRequest(t, w.Bob, http.MethodPatch, "/api/v2/issues/"+kept,
		map[string]string{"status": "in_progress"}, ""), http.StatusOK)
	apitest.RequireCommandStatus(t, "undo", apitest.ReverseCommand(w.Alice, path), http.StatusOK)

	want := []apitest.StreamedRun{
		{Name: "row", Plan: 1, Row: 0, State: "done"},
		{Name: "row", Plan: 1, Row: 1, State: "done"},
		{Name: "end", State: "done"},
		{Name: "row", Plan: 1, Row: 1, State: "kept", Reason: "kept; the field is no longer the run's change"},
		{Name: "row", Plan: 1, Row: 0, State: "reversed"},
	}
	if told := w.RowsAndEnd(t, path); !slices.Equal(told, want) {
		t.Fatalf("the run's events are\n%+v\nwant\n%+v", told, want)
	}
}

func TestAWorkerCannotTellTheRunsReaderWhatBecameOfAChange(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	id := e4StartRun(t, mux, db, "alice")
	client, req := testserver.E4Lease(t, served, id)
	ctx := testwait.Context(t)
	forged := []agentwire.Frame{
		{Name: "call", Data: json.RawMessage(`{"step":1}`)},
		{Name: "row", Data: json.RawMessage(`{"plan":1,"row":0,"state":"done"}`)},
	}
	stored := func() int {
		t.Helper()
		var count int
		if err := db.Pool.QueryRow(ctx, `select count(*) from going_run_events where run_id = $1::uuid`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	var refusal *agentwire.Error
	if _, err := client.Frames(ctx, agentwire.FramesRequest{Run: id, LeaseToken: req.LeaseToken, Frames: forged}); !errors.As(err, &refusal) {
		t.Errorf("a worker's batch with a row event was taken: %v", err)
	}
	if _, err := client.Step(ctx, agentwire.StepRequest{Run: id, LeaseToken: req.LeaseToken, Step: 1,
		Kind: "model", Body: json.RawMessage(`{}`), Frames: forged}); !errors.As(err, &refusal) {
		t.Errorf("a worker's step with a row event was taken: %v", err)
	}
	if count := stored(); count != 0 {
		t.Fatalf("the run holds %d events after the worker's row events, want none", count)
	}
}

func TestTheReadOfARunHoldsTheRepliesDispatchGaveInIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status", "key:" + apitest.CommandWitnessProject + "-999"},
		Picks: map[string]string{"status:" + issue: "done"}}, "")
	path := w.Ask(t, api.GoingRunInputForTest{Words: "close " + apitest.CommandWitnessProject + "-999", Line: "do"})
	w.Reaches(t, path, "done")
	read := func() string {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		return apitest.DecodeBody[struct {
			Reply string `json:"reply"`
		}](t, res).Reply
	}
	question := "I cannot find " + apitest.CommandWitnessProject + "-999. Which issue do you mean?"
	if got := read(); got != question {
		t.Fatalf("the read holds the reply %q, want the question %q", got, question)
	}
	for _, data := range []string{`{"text":"Later words."}`, `{"text":""}`, `{"label":"Looked it up"}`} {
		name := "reply"
		if strings.Contains(data, "label") {
			name = "call"
		}
		apitest.SeedExec(t, w.Db, "give the run more events", `insert into going_run_events (run_id, sequence, name, data, created_at)
			select $1::uuid, max(sequence) + 1, $2, $3::jsonb, now() from going_run_events where run_id = $1::uuid`,
			strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), name, data)
	}
	if got, want := read(), question+"\n\nLater words."; got != want {
		t.Fatalf("the read holds the reply %q, want both replies %q", got, want)
	}
}

func TestAPersonStopsARunWhileItMakesTheApprovedChanges(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	made, held, left := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work"), w.FileIssue(t, "Pier work")
	path, _ := w.Propose(t, "close all three", apitest.GoingClose(t, made), apitest.GoingClose(t, held), apitest.GoingClose(t, left))
	apitest.RequireCommandStatus(t, "approve the three closes", w.Review(t, path, w.ReadPlan(t, path),
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}, apitest.CommandTick{Row: 2, Tick: true}), http.StatusOK)
	before := w.Issues(t)

	gate, err := w.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if err := store.LockOwner(ctx, gate, store.IssueOwner(held)); err != nil {
		t.Fatal(err)
	}
	done := w.PlannerCarriesOutAside(t, time.Hour)
	apitest.WaitForDatabaseLocks(t, gate, 1)
	apitest.RequireCommandStatus(t, "stop the run while the second change is being made",
		apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the planner to leave the stopped run", done)

	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read the stopped run", read, http.StatusOK)
	run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, read)
	if run.Plan == nil {
		t.Fatalf("the stopped run holds no plan: %s", read.Body)
	}
	var states []string
	for _, row := range run.Plan.Rows {
		states = append(states, row.State)
	}
	if run.State != "stopped" || !slices.Equal(states, []string{"done", "approved", "approved"}) ||
		run.StopReason == nil || *run.StopReason != api.GoingStoppedByPersonForTest {
		t.Fatalf("the run is %s with changes %v and reason %v, want it stopped with the first change done, the rest approved, and %q",
			run.State, states, run.StopReason, api.GoingStoppedByPersonForTest)
	}
	others := func(issues []apitest.CommandIssue) []apitest.CommandIssue {
		return slices.DeleteFunc(slices.Clone(issues), func(i apitest.CommandIssue) bool { return i.Key == made })
	}
	if now := w.Issues(t); !slices.Equal(others(now), others(before)) {
		t.Fatalf("the stopped run changed an issue after the first:\nbefore %+v\nafter  %+v", before, now)
	}
	var closes, landings int
	if err := w.Db.Pool.QueryRow(ctx, `select
		(select count(*) from events where type = 'issue.closed' and actor->'act'->>'run' = $1),
		(select count(*) from going_plan_landings where run_id = $1::uuid)`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&closes, &landings); err != nil {
		t.Fatal(err)
	}
	if closes != 1 || landings != 1 {
		t.Fatalf("the stopped run closed %d issues and kept %d changes, want the first one only", closes, landings)
	}
	want := []apitest.StreamedRun{{Name: "row", Plan: 1, Row: 0, State: "done"}, {Name: "end", State: "stopped"}}
	if told := w.RowsAndEnd(t, path); !slices.Equal(told, want) {
		t.Fatalf("the stopped run's events are %+v, want %+v", told, want)
	}
}
