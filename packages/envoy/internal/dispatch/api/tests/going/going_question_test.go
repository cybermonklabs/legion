//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFollowUpLeavesOutAnEarlierAnswerWhoseReadsThePersonMayNoLongerMake(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	vault := testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code 4242 opens the east gate")
	writer := &apitest.RecordedWriter{Answer: "[" + vault + "](1) says the harbour code is 4242."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", testserver.AgentWrites(writer))

	first := testserver.AskAndWait(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "what is " + vault + " about", Line: "ask"})
	asked := writer.Count()
	second := testserver.AskAndWait(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "and who wrote it", Line: "ask", Continues: first})
	if input := writer.Since(asked); !strings.Contains(input, "the harbour code is 4242") {
		t.Fatalf("a follow-up while bob may read %s was not given the earlier answer, so this reading sees nothing:\n%s", vault, input)
	}

	apitest.AccessWrite(t, w.Db, "make VAULT private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, "VAULT", model.ProjectPrivate,
			model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice})
		return err
	})
	asked = writer.Count()
	before := apitest.CountRows(t, w.Db, `select count(*) from going_runs`)
	res := apitest.DispatchRequest(t, w.Bob, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: "and when", Line: "ask", Continues: second}, "")
	requireRunNotFoundWithout(t, "bob, who lost "+vault+", follows up the conversation that read it", res, vault, "VAULT", "4242", "east gate")
	if after := apitest.CountRows(t, w.Db, `select count(*) from going_runs`); after != before {
		t.Errorf("%d runs began as follow-ups of a conversation whose project bob lost", after-before)
	}
	if input := writer.Since(asked); input != "" {
		t.Errorf("a follow-up after bob lost %s reached the writer:\n%s", vault, input)
	}
}

func TestEachReadShowsWhenItStartsInThePresentAndWhenItEndsInThePast(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	ferry := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	vault := testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code 4242 opens the east gate")
	apitest.AccessWrite(t, w.Db, "make VAULT private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, "VAULT", model.ProjectPrivate,
			model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice})
		return err
	})
	writer := &apitest.RecordedWriter{Answer: question.NoAnswer + "."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", testserver.AgentWrites(writer))
	id := testserver.AskAndWait(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "what are " + ferry + " and " + vault + " about", Line: "ask"})

	var stored int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1::uuid and name = 'call'
		and data->>'label' = $2 and data->>'state' = $3`, id, "Reading "+vault, question.StepRunning).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 1 {
		t.Fatalf("control: the run stored %d frames that its read of %s started, want one, so this reading sees nothing", stored, vault)
	}
	shownReads(t, w.Bob, id, ferry, vault)
	planned := testserver.AskAndWait(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "close " + ferry, Line: "do"})
	shownReads(t, w.Bob, planned, ferry, vault)
}

func shownReads(t *testing.T, person http.Handler, run, shown, hidden string) {
	t.Helper()
	type call struct {
		Label string `json:"label"`
		Step  int    `json:"step"`
		Call  int    `json:"call"`
		State string `json:"state"`
	}
	var calls []call
	for _, event := range replayEvents(t, person, apitest.CommandBarRuns+"/"+run, "") {
		if strings.Contains(event, hidden) {
			t.Errorf("the person, who may not see %s, is shown %q", hidden, event)
		}
		if data, isCall := strings.CutPrefix(event, "call "); isCall {
			var read call
			if err := json.Unmarshal([]byte(data), &read); err != nil {
				t.Fatalf("a call event is no frame of a read: %q: %v", event, err)
			}
			calls = append(calls, read)
		}
	}
	paired := false
	for at, read := range calls {
		if read.State != question.StepRunning {
			continue
		}
		end := at + 1
		for end < len(calls) && (calls[end].Step != read.Step || calls[end].Call != read.Call) {
			end++
		}
		if end == len(calls) || calls[end].State != question.StepDone {
			t.Errorf("the read %+v that started has no frame of its end after it: %+v", read, calls)
			continue
		}
		if running, _ := question.RunningLabel(calls[end].Label); running != read.Label || running == calls[end].Label {
			t.Errorf("the read that started as %q ended as %q, want it in the present while it runs and in the past when it ends", read.Label, calls[end].Label)
		}
		paired = paired || read.Label == "Reading "+shown && calls[end].Label == "Read "+shown
	}
	if !paired {
		t.Errorf("the read of %s shows no start as %q and end as %q in order: %+v", shown, "Reading "+shown, "Read "+shown, calls)
	}
}

func TestAQuestionThatSaysMeIsAskedForThePersonWhoAsks(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	writer := &apitest.RecordedWriter{Answer: "Dispatch holds no answer to this."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", testserver.AgentWrites(writer))
	testserver.AskAndWait(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "what is assigned to me", Line: "ask"})
	if input := writer.Since(0); !strings.Contains(input, "The person asking is "+apitest.CommandWitnessBob) {
		t.Fatalf("the writer was not told who asks:\n%s", input)
	}
}

func TestCommandBarAnswersNothingFromAProjectThePersonMayNotSee(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	vault := testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code 4242 opens the east gate")
	apitest.AccessWrite(t, w.Db, "make VAULT private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, "VAULT", model.ProjectPrivate,
			model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice})
		return err
	})
	writer := &apitest.RecordedWriter{Answer: question.NoAnswer + "."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"listing", "table"},
		Picks: map[string]string{"scope": "all", "group": "project", "shape": "table", "status": "any", "assignee": "any", "label": "any"}}, "",
		testserver.AgentWrites(writer))

	words := "what is " + vault + " about, and how many issues does each project have"
	for _, reader := range []struct {
		name string
		as   http.Handler
		sees bool
	}{{"bob, who may not see VAULT", w.Bob, false}, {"alice, who owns VAULT", w.Alice, true}} {
		t.Run(reader.name, func(t *testing.T) {
			asked := writer.Count()
			res := apitest.DispatchRequest(t, reader.as, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "ask"}, "")
			apitest.RequireCommandStatus(t, "start a question run", res, http.StatusCreated)
			id := apitest.DecodeBody[struct{ ID string }](t, res).ID
			testwait.Until(t, "the question run to end", func() (string, bool) {
				read := apitest.DispatchRequest(t, reader.as, http.MethodGet, apitest.CommandBarRuns+"/"+id, nil, "")
				apitest.RequireCommandStatus(t, "read the run", read, http.StatusOK)
				state := apitest.DecodeBody[struct{ State string }](t, read).State
				if state == "failed" {
					t.Fatalf("the question run failed: %s", read.Body)
				}
				return state, state == "done"
			})
			var events string
			if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(name || ' ' || data::text, E'\n' order by sequence), '')
				from going_run_events where run_id = $1::uuid`, id).Scan(&events); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(events, `"kind": "table"`) && !strings.Contains(events, `"kind":"table"`) {
				t.Fatalf("the run drew no table, so this reading sees nothing of its counts:\n%s\nthe model was given:\n%s", events, writer.Since(asked))
			}
			input := writer.Since(asked)
			for _, secret := range []string{"4242", "east gate"} {
				if strings.Contains(input, secret) != reader.sees || strings.Contains(events, secret) && !reader.sees {
					t.Errorf("the model's input holds %q: %t, want %t; the run's events hold it: %t", secret, strings.Contains(input, secret), reader.sees, strings.Contains(events, secret))
				}
			}
			if counted := strings.Contains(events, `"VAULT"`); counted != reader.sees {
				t.Errorf("the run's table counts VAULT: %t, want %t:\n%s", counted, reader.sees, events)
			}
		})
	}
}

func TestTheCommandBarReadsOnlyTheRoutesItIsGiven(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	key := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "what is open on the ferry", Line: "ask"})
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := apiMoveGoing.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "mounted-reads"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := goingagent.NewWork(agent, *claim.Run).Question()
	for _, read := range []struct {
		path    string
		mounted bool
	}{
		{"/api/v2/issues/" + key, true},
		{"/api/v2/asks?limit=200&offset=0&state=all", true},
		{"/api/v2/issues/" + key + "/comments?limit=100", true},
		{"/api/v2/going-runs", false},
		{"/api/v2/issues/" + key + "/no-such-read", false},
	} {
		got, err := work.Get(ctx, "Read "+read.path, read.path)
		switch {
		case read.mounted && (err != nil || got.Status != http.StatusOK):
			t.Errorf("the command bar reads %s: status %d, %v; want 200", read.path, got.Status, err)
		case !read.mounted && (err != nil || got.Unread == "" || got.Status == http.StatusOK || len(got.Body) != 0):
			t.Errorf("the command bar reads %s: %+v, %v; want a read that the server refused, with no body, and the run going on", read.path, got, err)
		}
	}
}

const commandBarLines = "/api/v2/going-lines"

func TestTheFirstLineIsWhatTheTypedDecisionsReadInTheWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	script := testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "")
	for _, row := range []struct {
		words   string
		yes     []string
		wants   string
		written string
		line    string
		second  bool
	}{
		{"csv export", nil, question.LineSearch, "name", question.LineSearch, false},
		{"how many open bugs are there", []string{"asks"}, question.LineAsk, "", question.LineAsk, false},
		{"close FERRY-1", []string{"op:status"}, question.LineDo, "", question.LineDo, false},
		{"post a comment that the ramp is fixed", []string{"beyond"}, question.LineDo, "", question.LineDo, false},
		{"draft a release note for FERRY-1", []string{"beyond", question.Drafts}, question.LineAsk, "", question.LineAsk, false},
		{"translate the ramp note into French", []string{question.Drafts}, question.LineAsk, "", question.LineAsk, false},
		{"the ramp sticks in frost, make it a bug", []string{"op:create"}, question.LineFile, "asks", question.LineFile, false},
		{"Ramp: warm the hinge before the first crossing", nil, question.LineDo, "title", question.LineFile, false},
		{"the ramp sticks in frost", nil, question.LineFile, "report", question.LineSearch, true},
		{"why is FERRY-1 late, and close it", []string{"asks", "op:status"}, question.LineDo, "", question.LineDo, false},
		{"FERRY-1", []string{"asks"}, question.LineAsk, "", question.LineSearch, false},
	} {
		script.Store(&apitest.ScriptedDecisions{Yes: row.yes, Picks: map[string]string{"wants": row.wants, "written": row.written}})
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, commandBarLines, apiMoveGoing.GoingLineInputForTest{Words: row.words,
			Context: &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}}, "")
		apitest.RequireCommandStatus(t, "read the first line", res, http.StatusOK)
		if got := apitest.DecodeBody[apiMoveGoing.GoingLineForTest](t, res); got.Line != row.line || !got.Decided || got.FileSecond != row.second {
			t.Errorf("%q gives the line %+v, want %s, decided, File second %v", row.words, got, row.line, row.second)
		}
	}
}

func TestTheFirstLineIsAskWhenTheDecisionsGiveNoAnswerIn500Milliseconds(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	ended := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-ended:
		}
	}))
	testcleanup.Add(t, func() {
		close(ended)
		silent.Close()
	})
	api.ServerDepsForTest(w.Server).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Minute, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: silent.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	started := time.Now()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, commandBarLines, apiMoveGoing.GoingLineInputForTest{Words: "close FERRY-1"}, "")
	apitest.RequireCommandStatus(t, "read the first line", res, http.StatusOK)
	if got, took := apitest.DecodeBody[apiMoveGoing.GoingLineForTest](t, res), time.Since(started); got.Line != question.LineAsk || got.Decided || took > 5*time.Second {
		t.Fatalf("a decision model that never answers gives %+v after %s, want ask, not decided, soon after 500 ms", got, took)
	}
}

func TestTheFirstLineAfterAStartIsDecidedOnceTheBarHasOpened(t *testing.T) { //nolint:paralleltest // a stand-in server that closes beside it closes every idle connection of the shared transport
	const words = "bump the hull survey to P1"
	script := func(warmed chan struct{}) *apitest.ScriptedDecisions {
		return &apitest.ScriptedDecisions{Yes: []string{"op:priority"}, Picks: map[string]string{"wants": question.LineDo},
			Opening: 1500 * time.Millisecond, Warmed: warmed}
	}
	line := func(w testserver.CommandWitness) apiMoveGoing.GoingLineForTest {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, commandBarLines, apiMoveGoing.GoingLineInputForTest{Words: words,
			Context: &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}}, "")
		apitest.RequireCommandStatus(t, "read the first line", res, http.StatusOK)
		return apitest.DecodeBody[apiMoveGoing.GoingLineForTest](t, res)
	}
	cold := testserver.NewCommandWitness(t)
	testserver.ScriptDecisions(t, cold.Server, script(nil))
	if got := line(cold); got.Decided {
		t.Fatalf("control: with no warm-up, the first line over a first connection that opens in 1.5 s is %+v, want ask, not decided", got)
	}
	warm := testserver.NewCommandWitness(t)
	warmed := make(chan struct{}, 1)
	testserver.ScriptDecisions(t, warm.Server, script(warmed))
	apitest.RequireCommandStatus(t, "open the bar", apitest.DispatchRequest(t, warm.Alice, http.MethodGet, "/api/v1/going/capability", nil, ""), http.StatusOK)
	testwait.Receive(t, "the warm-up of the decision model's connection", warmed)
	if got := line(warm); got.Line != question.LineDo || !got.Decided {
		t.Fatalf("the first line after the bar opened is %+v, want do, decided", got)
	}
}

func TestWordsThatAskAndChangeAreAnsweredBeforeThePlan(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
	writer := &apitest.RecordedWriter{Answer: "[" + issue + "](1) waits for a spare part."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks", "op:status"}, Picks: map[string]string{"status:" + issue: "done"}},
		"", testserver.AgentWrites(writer))
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "why is " + issue + " still open, and close it", Line: "do"})
	if run := w.Reaches(t, path, "waiting"); run.Plan == nil || len(run.Plan.Rows) != 1 {
		t.Fatalf("the run waits with %+v, want a plan of one row", run.Plan)
	}
	if got, want := w.Replies(t, path), "["+issue+"](dispatch://"+issue+") waits for a spare part."; got != want {
		t.Fatalf("the run replied %q before its plan, want the answer %q", got, want)
	}
	var then string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(data->>'then', '') from going_run_events
		where run_id = $1::uuid and name = 'reply'`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&then); err != nil || then != question.ThenPlan {
		t.Fatalf("the reply says then %q (%v), want %q", then, err, question.ThenPlan)
	}
}

// TestARunsReadsAndItsPlanRowsAreCallsOfOneTool: a run that answers a question and then plans a
// change calls one tool, dispatch, for both: each read it saved names dispatch with the method GET
// and a path, and each row of its plan names dispatch with the method of its write. The walk fails
// when the run saved no read or planned no row, since it would then show nothing.
func TestARunsReadsAndItsPlanRowsAreCallsOfOneTool(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
	writer := &apitest.RecordedWriter{Answer: "[" + issue + "](1) waits for a spare part."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks", "op:status"}, Picks: map[string]string{"status:" + issue: "done"}},
		"", testserver.AgentWrites(writer))
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "why is " + issue + " still open, and close it", Line: "do"})
	w.Reaches(t, path, "waiting")
	run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	type call struct{ Tool, Method, Path string }
	calls := func(query string) []call {
		t.Helper()
		rows, err := w.Db.Pool.Query(t.Context(), query, run)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[call])
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	reads := calls(`select coalesce(body->'call'->>'tool', ''), coalesce(body->'call'->'arguments'->>'method', ''),
		coalesce(body->'call'->'arguments'->>'path', '') from going_run_steps where run_id = $1::uuid and kind = 'tool' order by step`)
	writes := calls(`select coalesce(change->>'tool', ''), coalesce(change->'arguments'->>'method', ''),
		coalesce(change->'arguments'->>'path', '') from going_plan_rows where run_id = $1::uuid order by plan, row`)
	if len(reads) == 0 || len(writes) == 0 {
		t.Fatalf("the run saved the reads %+v and planned the rows %+v; want at least one of each", reads, writes)
	}
	for _, read := range reads {
		if read.Tool != agentwire.ToolDispatch || read.Method != http.MethodGet || !strings.HasPrefix(read.Path, "/api/v2/") {
			t.Errorf("the run saved the read %+v, want a GET of an /api/v2 path through %s", read, agentwire.ToolDispatch)
		}
	}
	for _, write := range writes {
		if write.Tool != agentwire.ToolDispatch || write.Method == http.MethodGet || !strings.HasPrefix(write.Path, "/api/v2/issues/"+issue) {
			t.Errorf("the run planned the row %+v, want a write of %s through %s", write, issue, agentwire.ToolDispatch)
		}
	}
}

func TestARunWithNoLineOrTheLineAskSettlesItsOwnAndGoesOverToDoForAChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		line    string
		words   string
		yes     []string
		settled string
		state   string
		answers bool
		rows    int
	}{
		{"a follow-up that asks", "", "why is %s still open", []string{"asks"}, "ask", "done", true, 0},
		{"a follow-up that changes", "", "close %s", []string{"op:status"}, "do", "waiting", false, 1},
		{"an Ask run whose words also change", "ask", "why is %s still open, and close it", []string{"asks", "op:status"}, "do", "waiting", true, 1},
		{"an Ask run whose words only change", "ask", "close %s", []string{"op:status"}, "do", "waiting", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
			writer := &apitest.RecordedWriter{Answer: "[" + issue + "](1) waits for a spare part."}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: tc.yes, Picks: map[string]string{"status:" + issue: "done", "wants": tc.settled}},
				"", testserver.AgentWrites(writer))
			path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: strings.ReplaceAll(tc.words, "%s", issue), Line: tc.line})
			run := w.Reaches(t, path, tc.state)
			if run.Line == nil || *run.Line != tc.settled {
				t.Errorf("the run settled on the line %v, want %q", run.Line, tc.settled)
			}
			rows := 0
			if run.Plan != nil {
				rows = len(run.Plan.Rows)
			}
			if rows != tc.rows {
				t.Errorf("the run planned %d rows, want %d", rows, tc.rows)
			}
			want := ""
			if tc.answers {
				want = "[" + issue + "](dispatch://" + issue + ") waits for a spare part."
			}
			if got := w.Replies(t, path); got != want {
				t.Errorf("the run replied %q, want %q", got, want)
			}
		})
	}
}

func TestAQuestionThatAsksForNoChangeEndsOnItsAnswer(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
	writer := &apitest.RecordedWriter{Answer: "[" + issue + "](1) waits for a spare part."}
	script := testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks"}}, "",
		func(_ *goingagent.Agent, a *apiMoveGoing.AgentListener) {
			api.ServerDepsForTest(api.AgentListenerSForTest(a)).ChangeWriter = writer
		})
	answered := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "why is " + issue + " still open", Line: "do"})
	if run := w.Reaches(t, answered, "done"); run.Plan != nil {
		t.Fatalf("a question that asks for no change made a plan: %+v", run.Plan)
	}
	if got, want := w.Replies(t, answered), "["+issue+"](dispatch://"+issue+") waits for a spare part."; got != want {
		t.Fatalf("a question that asks for no change replied %q, want its answer alone, %q", got, want)
	}
	script.Store(&apitest.ScriptedDecisions{})
	unasked := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "the ferry ramp", Line: "do"})
	w.Reaches(t, unasked, "done")
	if got := w.Replies(t, unasked); !strings.HasPrefix(got, "I can create or split issues") {
		t.Fatalf("words that ask nothing and change nothing replied %q, want the planner's offer of what it can change", got)
	}
}

func TestADraftForThePersonToReadIsWrittenWithNoPlan(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
	writer := &apitest.RecordedWriter{Answer: "Release note: the ferry ramp no longer sticks in frost ([" + issue + "](1))."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"beyond", question.Drafts}}, "",
		testserver.AgentWrites(writer))
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "draft a release note for " + issue, Line: "do"})
	if run := w.Reaches(t, path, "done"); run.Plan != nil {
		t.Fatalf("a request for a draft made a plan: %+v", run.Plan)
	}
	if got, want := w.Replies(t, path), "Release note: the ferry ramp no longer sticks in frost (["+issue+"](dispatch://"+issue+"))."; got != want {
		t.Fatalf("a request for a draft replied %q, want the draft, %q", got, want)
	}
}

type streamedDrafts struct {
	mu     sync.Mutex
	drafts []string
	calls  int
}

func (s *streamedDrafts) Run(context.Context, going.Request, func(going.Event) error) error {
	return nil
}

func (s *streamedDrafts) Prose(_ context.Context, _ going.Bound, _, _ string, onText func(string) error) (going.Prosed, error) {
	s.mu.Lock()
	draft := s.drafts[min(s.calls, len(s.drafts)-1)]
	s.calls++
	s.mu.Unlock()
	if err := onText(draft); err != nil {
		return going.Prosed{}, err
	}
	return going.Prosed{Words: draft, Tokens: 1}, nil
}

func TestAStreamedDraftTheCheckRefusesIsReplacedByTheNextDraft(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
	second := "[" + issue + "](1) waits for a spare part."
	writer := &streamedDrafts{drafts: []string{"[" + issue + "](1) waits for 9 spare parts. It waits in the frost.", second}}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks"}}, "",
		func(_ *goingagent.Agent, a *apiMoveGoing.AgentListener) {
			api.ServerDepsForTest(api.AgentListenerSForTest(a)).Answerer = writer
		})
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "why is " + issue + " still open", Line: "ask"})
	w.Reaches(t, path, "done")
	if got, want := w.Replies(t, path), "["+issue+"](dispatch://"+issue+") waits for a spare part."; got != want {
		t.Fatalf("the run replied %q, want the second draft, %q", got, want)
	}
	var replaced int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1::uuid and name = $2`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), question.FrameReplace).Scan(&replaced); err != nil {
		t.Fatal(err)
	}
	writer.mu.Lock()
	defer writer.mu.Unlock()
	if replaced != 1 || writer.calls != 2 {
		t.Fatalf("replace frames = %d, drafts written = %d; want the refused draft replaced once and a second draft", replaced, writer.calls)
	}
}

func TestAQuestionAndAnUnclearChangeKeepTheAnswerAndThenThePlannersQuestion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		embedder bool
		answer   string
	}{
		{"a search by meaning and words", true, "Dispatch holds no answer to this."},
		{"a search by words alone, which the answer says", false, "The search of Dispatch did not search in full, so Dispatch can hold items that it did not find."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
				if tc.embedder {
					options.Embedder = &apitest.FakeEmbedder{}
				}
			})
			unknown := apitest.CommandWitnessProject + "-999"
			writer := &apitest.RecordedWriter{Answer: "Dispatch holds no answer to this."}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks", "op:status", "key:" + unknown}}, "",
				func(_ *goingagent.Agent, a *apiMoveGoing.AgentListener) {
					api.ServerDepsForTest(api.AgentListenerSForTest(a)).ChangeWriter = writer
				})
			path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "is " + unknown + " still open, and close it", Line: "do"})
			run := w.Reaches(t, path, "done")
			rows, err := w.Db.Pool.Query(t.Context(), `select coalesce(data->>'then', '') || ': ' || (data->>'text') from going_run_events
				where run_id = $1::uuid and name = 'reply' order by sequence`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
			if err != nil {
				t.Fatal(err)
			}
			parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			asked := changeplan.Unfound(unknown)
			if got, want := strings.Join(parts, "\n"), question.ThenPlan+": "+tc.answer+"\n: "+asked; got != want {
				t.Fatalf("the run's replies are\n%s\nwant the answer, then the planner's question:\n%s", got, want)
			}
			if want := tc.answer + "\n\n" + asked; run.Reply != want {
				t.Fatalf("the run's read gives %q, want both parts in order, %q", run.Reply, want)
			}
		})
	}
}

func TestAnAnswerBeforeAPlanIsNotWrittenAgainAfterARestart(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "why is " + issue + " still open, and close it", Line: "do"})
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := apiMoveGoing.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "before-restart"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	if err := goingagent.NewWork(agent, *claim.Run).Question().Show(ctx, question.FrameReply,
		map[string]string{"text": "Answered before the restart.", "then": question.ThenPlan}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, claim.Run.ID); err != nil {
		t.Fatal(err)
	}
	writer := &apitest.RecordedWriter{Answer: "Answered again."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks", "op:status"}, Picks: map[string]string{"status:" + issue: "done"}},
		"", testserver.AgentWrites(writer))
	if run := w.Reaches(t, path, "waiting"); run.Plan == nil {
		t.Fatal("the run after the restart waits with no plan")
	}
	if got := w.Replies(t, path); got != "Answered before the restart." {
		t.Fatalf("replies = %q, want only the answer from before the restart", got)
	}
}

func TestTheCapabilitySaysTheServerAnswersOnlyWithBothModelsAndItsAnswerCode(t *testing.T) {
	t.Parallel()
	read := func(w testserver.CommandWitness) apiMoveGoing.GoingCapabilityForTest {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v1/going/capability", nil, "")
		apitest.RequireCommandStatus(t, "read the capability", res, http.StatusOK)
		return apitest.DecodeBody[apiMoveGoing.GoingCapabilityForTest](t, res)
	}
	if got := read(testserver.NewCommandWitness(t)); got.CanAnswer || got.CanChange {
		t.Fatalf("a server with no decision model says %+v, want neither can_answer nor can_change", got)
	}
	w := testserver.NewCommandWitness(t)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "")
	if got := read(w); !got.CanAnswer || !got.CanChange {
		t.Fatalf("a server with both models and its answer code says %+v, want can_answer and can_change", got)
	}
	(*api.ServerAgentReadsForTest(w.Server)) = nil
	if got := read(w); got.CanAnswer || !got.CanChange {
		t.Fatalf("a server with both models and no answer code says %+v, want can_change alone", got)
	}
}

func TestTheFirstLineTakesWordsUpToTheirLimit(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	for _, tc := range []struct{ length, status int }{{contracts.GoingWordsMax, http.StatusOK}, {contracts.GoingWordsMax + 1, http.StatusBadRequest}} {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, commandBarLines, apiMoveGoing.GoingLineInputForTest{Words: strings.Repeat("w", tc.length)}, "")
		if res.Code != tc.status || (tc.status != http.StatusOK) != strings.Contains(res.Body.String(), `"CAP_EXCEEDED"`) {
			t.Errorf("%d characters answer %d %s, want %d", tc.length, res.Code, res.Body, tc.status)
		}
	}
}

// TestTheFirstLineRefusesWordsAndAPageItDoesNotTake sends the first line blank words, and pages it
// does not take: each is refused with the one code of its case, 400 INVALID_INPUT for a value it does
// not take and 400 CAP_EXCEEDED for one longer than its bound.
func TestTheFirstLineRefusesWordsAndAPageItDoesNotTake(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	for _, tc := range []struct {
		name, words string
		page        *apiMoveGoing.GoingContextInputForTest
		code, told  string
	}{
		{"blank words", "   ", nil, "INVALID_INPUT", "words is required"},
		{"a project that is no project key", "ferry times", &apiMoveGoing.GoingContextInputForTest{Project: "not a key"}, "INVALID_INPUT", "context.project"},
		{"an issue that is no issue key", "ferry times", &apiMoveGoing.GoingContextInputForTest{Issue: "ferry"}, "INVALID_INPUT", "context.issue must be an issue key"},
		{"a path past its bound", "ferry times", &apiMoveGoing.GoingContextInputForTest{Path: "/" + strings.Repeat("p", 2000)}, "CAP_EXCEEDED", "context.path is longer than 2000 characters"},
	} {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, commandBarLines, apiMoveGoing.GoingLineInputForTest{Words: tc.words, Context: tc.page}, "")
		if code, told := testserver.RefusalOf(t, res); res.Code != http.StatusBadRequest || code != tc.code || !strings.Contains(told, tc.told) {
			t.Errorf("%s: the first line answered %d %s, want 400 %s saying %q", tc.name, res.Code, res.Body, tc.code, tc.told)
		}
	}
}

func TestTheFirstLineIsAskWhenAReadingOfTheWordsPanics(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(questions map[string]agentloop.Question) bool{
		"what the words change":  func(questions map[string]agentloop.Question) bool { _, asks := questions["asks"]; return !asks },
		"whether the words ask":  func(questions map[string]agentloop.Question) bool { _, asks := questions["asks"]; return asks },
		"both readings together": func(map[string]agentloop.Question) bool { return true },
	} {
		decide := func(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
			if breaks(questions) {
				panic("the reading of " + name + " broke")
			}
			return map[string]agentloop.Decision{}, nil
		}
		got := api.ServerReadFirstLineForTest((&api.ServerForTest{Server: &core.Server{}}), t.Context(), model.Actor{}, decide, changeplan.Request{Words: "is the gate shut"})
		if want := (apiMoveGoing.GoingLineForTest{Line: question.LineAsk}); got != want {
			t.Errorf("when the reading of %s panics the first line is %+v, want %+v", name, got, want)
		}
	}
}
