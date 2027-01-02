//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func barRunSays(t *testing.T, as http.Handler, run string) string {
	t.Helper()
	res := apitest.DispatchRequest(t, as, http.MethodGet, apitest.CommandBarRuns+"/"+run+"/events", nil, "")
	apitest.RequireCommandStatus(t, "read the run's events", res, http.StatusOK)
	return res.Body.String()
}

func barRunReply(t *testing.T, as http.Handler, run string) string {
	t.Helper()
	res := apitest.DispatchRequest(t, as, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
	apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
	return apitest.DecodeBody[struct{ Reply string }](t, res).Reply
}

func requireRunWithheld(t *testing.T, what string, read func(path string) *httptest.ResponseRecorder) {
	t.Helper()
	for _, path := range []string{"", "/events"} {
		requireRunNotFoundWithout(t, what+" reads GET "+path+" of the run", read(path))
	}
}

func requireRunNotFoundWithout(t *testing.T, what string, res *httptest.ResponseRecorder, lost ...string) {
	t.Helper()
	body := res.Body.String()
	if res.Code != http.StatusNotFound || !strings.Contains(body, `"code":"`+apicode.GoingRunNotFound.Name()+`"`) {
		t.Errorf("%s: %d %s, want 404 %s, as for a run that nobody made", what, res.Code, body, apicode.GoingRunNotFound.Name())
	}
	for _, word := range lost {
		if strings.Contains(body, word) {
			t.Errorf("%s: the answer says %q: %s", what, word, body)
		}
	}
}

func requireFollowUpRefused(t *testing.T, w testserver.CommandWitness, as http.Handler, run, what string, lost ...string) {
	t.Helper()
	before := apitest.CountRows(t, w.Db, `select count(*) from going_runs`)
	for _, line := range []string{"ask", "do"} {
		res := apitest.DispatchRequest(t, as, http.MethodPost, apitest.CommandBarRuns,
			apiMoveGoing.GoingRunInputForTest{Words: "and who wrote it", Line: line, Continues: run}, "")
		requireRunNotFoundWithout(t, what+": a follow-up on the "+line+" line", res, lost...)
	}
	if after := apitest.CountRows(t, w.Db, `select count(*) from going_runs`); after != before {
		t.Errorf("%s: %d runs began as follow-ups", what, after-before)
	}
}

func readRunAs(t *testing.T, as http.Handler, run string) func(path string) *httptest.ResponseRecorder {
	return func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, as, http.MethodGet, apitest.CommandBarRuns+"/"+run+path, nil, "")
	}
}

func barRunEnds(t *testing.T, as http.Handler, run string) string {
	t.Helper()
	return testwait.Until(t, "the run to end", func() (string, bool) {
		res := apitest.DispatchRequest(t, as, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		ended := apitest.DecodeBody[struct {
			State  string `json:"state"`
			Reason string `json:"stop_reason"`
		}](t, res)
		return strings.TrimSpace(ended.State + " " + ended.Reason), ended.State == "done" || ended.State == "failed" || ended.State == "stopped"
	})
}

type writerThatWaits struct {
	entered chan struct{}
	left    chan error
}

func (w writerThatWaits) Write(ctx context.Context, _ changeplan.Bound, _, _ string) (changeplan.Written, error) {
	w.entered <- struct{}{}
	<-ctx.Done()
	w.left <- context.Cause(ctx)
	return changeplan.Written{}, ctx.Err()
}

type writerThatFails struct{}

func (writerThatFails) Write(context.Context, changeplan.Bound, string, string) (changeplan.Written, error) {
	return changeplan.Written{Tokens: 1}, errors.New("the model is not there")
}

func TestARunsWordsAreShownOnlyWhileTheirReaderMaySeeAllTheyWereMadeFrom(t *testing.T) {
	t.Parallel()
	asked := func(words, line string, decisions *apitest.ScriptedDecisions, writer goingagent.Writer, ends string) func(*testing.T, testserver.CommandWitness) string {
		return func(t *testing.T, w testserver.CommandWitness) string {
			testserver.StartChangePlanner(t, w.Server, decisions, "", testserver.AgentWrites(writer))
			run := testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: words, Line: line})
			if got := barRunEnds(t, w.Bob, run); !strings.HasPrefix(got, ends) {
				t.Fatalf("the run ends %q, want %s", got, ends)
			}
			return run
		}
	}
	for _, tc := range []struct {
		name, says string
		run        func(*testing.T, testserver.CommandWitness) string
	}{
		{"an answer", apitest.HarbourAnswer, asked("what is VAULT-1 about", "ask", &apitest.ScriptedDecisions{}, &apitest.RecordedWriter{Answer: apitest.HarbourAnswer}, "done")},
		{"a run that failed after its reads", "VAULT-1", asked("what is VAULT-1 about", "ask", &apitest.ScriptedDecisions{}, writerThatFails{}, "failed")},
		{"a question back", "I cannot find FERRY-999", asked("close VAULT-1 and FERRY-999", "do",
			&apitest.ScriptedDecisions{Yes: []string{"op:status", "key:VAULT-1", "key:FERRY-999"}, Picks: map[string]string{"status:VAULT-1": "done"}}, &apitest.RecordedWriter{}, "done")},
		{"a run that its person stopped while it wrote", "VAULT-1", func(t *testing.T, w testserver.CommandWitness) string {
			writer := writerThatWaits{entered: make(chan struct{}, 1), left: make(chan error, 1)}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", testserver.AgentWrites(writer))
			run := testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "what is VAULT-1 about", Line: "ask"})
			testwait.Receive(t, "the answer to be asked for", writer.entered)
			apitest.RequireCommandStatus(t, "stop the run", apitest.DispatchRequest(t, w.Bob, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state",
				map[string]string{"state": "stopped"}, ""), http.StatusOK)
			return run
		}},
		{"an answer and the plan after it", apitest.HarbourAnswer, func(t *testing.T, w testserver.CommandWitness) string {
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks", "op:status"}, Picks: map[string]string{"status:VAULT-1": "done"}}, "",
				testserver.AgentWrites(&apitest.RecordedWriter{Answer: apitest.HarbourAnswer}))
			run := testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "why is VAULT-1 still open, and close it", Line: "do"})
			testwait.Until(t, "the plan to wait", func() (string, bool) {
				res := apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
				state := apitest.DecodeBody[struct{ State string }](t, res).State
				return state, state == "waiting"
			})
			apitest.RequireCommandStatus(t, "stop the run", apitest.DispatchRequest(t, w.Bob, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state",
				map[string]string{"state": "stopped"}, ""), http.StatusOK)
			return run
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
			run := tc.run(t, w)
			whole, reply := barRunSays(t, w.Bob, run), barRunReply(t, w.Bob, run)
			if !strings.Contains(whole, tc.says) || strings.Contains(whole, apiMoveGoing.GoingWordsHiddenForTest) {
				t.Fatalf("while bob sees VAULT its run says:\n%s\nwant %q in it", whole, tc.says)
			}
			var bare int
			if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events e
				where e.run_id = $1::uuid and e.name not in ('plan', 'row', 'end') and not exists (select from going_run_steps s
				where s.run_id = e.run_id and s.body ? 'made_from' and s.created_at <= e.created_at)`, run).Scan(&bare); err != nil || bare != 0 {
				t.Errorf("%d words of the run were saved before what they were made from (%v)", bare, err)
			}

			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			lost := []string{apitest.HarbourCode, "VAULT", "Harbour", tc.says}
			for _, path := range []string{"", "/events"} {
				requireRunNotFoundWithout(t, "after bob lost VAULT, every case answers GET "+path+" of his run", readRunAs(t, w.Bob, run)(path), lost...)
			}
			resumed := readRunAs(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				r.Header.Set("Last-Event-ID", "1")
				w.Bob.ServeHTTP(rw, r)
			}), run)("/events")
			requireRunNotFoundWithout(t, "after bob lost VAULT, a stream that goes on after its first event", resumed, lost...)

			w.SetVisibility(t, "VAULT", model.ProjectPublic, apitest.CommandWitnessAlice)
			if again := barRunSays(t, w.Bob, run); again != whole {
				t.Errorf("after bob got VAULT back its run says:\n%s\nwant what it said before:\n%s", again, whole)
			}
			if again := barRunReply(t, w.Bob, run); again != reply {
				t.Errorf("after bob got VAULT back the read of its run holds the reply %q, want %q", again, reply)
			}
		})
	}
}

func barRunSaysAfter(t *testing.T, as http.Handler, run string, after int) string {
	t.Helper()
	res := apitest.DispatchRequest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Last-Event-ID", strconv.Itoa(after))
		as.ServeHTTP(w, r)
	}), http.MethodGet, apitest.CommandBarRuns+"/"+run+"/events", nil, "")
	apitest.RequireCommandStatus(t, "read the run's later events", res, http.StatusOK)
	return res.Body.String()
}

func TestATokenHearsOnlyARunWhoseSourcesTheTokenReads(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	c := w.Converse(t, w.Alice)
	c.Ask(t, "what is VAULT-1 about", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	vault := c.Last
	c.Ask(t, "what is FERRY-1 about", "The winter timetable is on its way.", &apitest.ScriptedDecisions{})
	after := c.Last
	token := w.TokenFor(t, apitest.CommandWitnessProject)
	c.As, c.Last = token, ""
	c.Ask(t, "what is FERRY-1 about", "The winter timetable is on its way.", &apitest.ScriptedDecisions{})
	ferry := c.Last
	if browser := barRunSays(t, w.Alice, vault); !strings.Contains(browser, apitest.HarbourAnswer) {
		t.Fatalf("alice's browser hears:\n%s\nwant the answer", browser)
	}
	for name, run := range map[string]string{"an answer from VAULT": vault, "an answer that follows one from VAULT": after} {
		requireRunWithheld(t, "a token for "+apitest.CommandWitnessProject+" alone, of "+name, readRunAs(t, token, run))
	}
	if limited := barRunSays(t, token, ferry); !strings.Contains(limited, "on its way") || strings.Contains(limited, apiMoveGoing.GoingWordsHiddenForTest) {
		t.Errorf("a token for %s alone hears an answer from %s as:\n%s\nwant it whole", apitest.CommandWitnessProject, apitest.CommandWitnessProject, limited)
	}
}

func TestARunThatSaysNothingOfWhatItReadIsShownWholeAndGivenToNoFollowUp(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	c := w.Converse(t, w.Bob)
	c.Ask(t, "what is VAULT-1 about", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	whole := barRunSays(t, w.Bob, c.Last)
	apitest.SeedExec(t, w.Db, "a run of the server before", `update going_run_steps set body = body - 'made_from' where run_id = $1`, c.Last)
	if again := barRunSays(t, w.Bob, c.Last); again != whole || !strings.Contains(whole, apitest.HarbourAnswer) {
		t.Errorf("the run says:\n%s\nwant what it said before:\n%s", again, whole)
	}
	c.RequireEarlierAnswer(t, "with no list of what it was made from", false)
}

func TestARunOnWhatItsReaderNeverSawShowsItsWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	c := w.Converse(t, w.Bob)
	for _, words := range []string{"what is VAULT-1 about", "how many open issues does VAULT have", "what is NOWHERE-1 about"} {
		c.Last = ""
		c.Ask(t, words, "Nothing more is written there.", &apitest.ScriptedDecisions{})
		if said := barRunSays(t, w.Bob, c.Last); strings.Contains(said, apiMoveGoing.GoingWordsHiddenForTest) || !strings.Contains(said, "event: reply\n") {
			t.Errorf("%q answers a reader who never saw VAULT:\n%s\nwant its own words, which do not say that VAULT is there", words, said)
		}
	}
}

func TestARunThatSaysWhatItReadIsJudgedByThatAndItsEndByTheNamesInIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	token := w.FerryToken(t)
	const nowhere = "NOWHERE-1"
	reason := "CALL_FAILED: could not read " + private
	paths := map[string]string{}
	var client agentwire.Client
	for _, run := range []struct{ name, readFrom, named string }{
		{"names a hidden issue", apitest.CommandWitnessProject, private},
		{"names an issue that is not there", apitest.CommandWitnessProject, nowhere},
		{"was made from a hidden project", "VAULT", nowhere},
	} {
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "what is the ferry work about", Line: "ask"})
		id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
		var lease string
		if len(paths) == 0 {
			var call agentwire.CallRequest
			client, call = testserver.E4Lease(t, w.Server, id)
			lease = call.LeaseToken
		} else {
			claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "e4-plan-store"})
			if err != nil || claim.Run == nil || claim.Run.ID != id {
				t.Fatalf("claim the run that %s: %+v, %v", run.name, claim, err)
			}
			lease = claim.Run.LeaseToken
		}
		apitest.SeedExec(t, w.Db, "save what the run read", `insert into going_run_steps (run_id, step, kind, body, note)
			values ($1::uuid, 1, 'model', jsonb_build_object('made_from', jsonb_build_object('project', jsonb_build_array($2::text))), 'Read')`, id, run.readFrom)
		w.Tell(t, path, calledFrame(t, "Read "+run.named), replyFrame(t, "The ferry work waits for "+run.named+"."))
		if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: lease, State: agentwire.StateFailed, Reason: apicode.AgentCallFailed.FrameName()}); err != nil {
			t.Fatalf("end the run that %s: %v", run.name, err)
		}
		apitest.SeedExec(t, w.Db, "let the stored reason name the issue", `update going_runs set stop_reason = $2 where id = $1::uuid`, id, reason)
		apitest.SeedExec(t, w.Db, "let the stored end event name the issue",
			`update going_run_events set data = jsonb_set(data, '{reason}', to_jsonb($2::text)) where run_id = $1::uuid and name = 'end'`, id, reason)
		paths[run.name] = path
	}
	check := func(reader string, handler http.Handler, sees bool) {
		t.Helper()
		for name, path := range paths {
			res := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "")
			apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
			run, told := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, res), replayEvents(t, handler, path, "")
			named := nowhere
			if name == "names a hidden issue" {
				named = private
			}
			reply := "The ferry work waits for " + named + "."
			events := []string{"call Read " + named, "reply " + reply}
			switch {
			case !sees && name == "was made from a hidden project":
				reply, events = apiMoveGoing.GoingWordsHiddenForTest, []string{"replace true", "reply " + apiMoveGoing.GoingWordsHiddenForTest}
			case !sees && name == "names a hidden issue":
				reply, events = "", nil
			}
			events = append(events, "end failed "+apiMoveGoing.GoingEndUnknown)
			if run.Reply != reply || run.StopReason == nil || *run.StopReason != apiMoveGoing.GoingEndUnknown {
				t.Errorf("%s reads the run that %s as %s, want the reply %q and the end told as one Dispatch does not know", reader, name, res.Body, reply)
			}
			if got := plainEvents(t, told); !slices.Equal(got, events) {
				t.Errorf("%s replays the run that %s as\n%q\nwant\n%q", reader, name, got, events)
			}
		}
	}
	check("control: alice", w.Alice, true)
	for name, path := range paths {
		requireRunWithheld(t, "a token for "+apitest.CommandWitnessProject+" alone, of the run that "+name, func(suffix string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, w.Handler, http.MethodGet, path+suffix, nil, token)
		})
	}
	w.LeaveVault(t, private)
	check("alice, who lost VAULT,", w.Alice, false)
}

func plainEvents(t *testing.T, told []string) []string {
	t.Helper()
	plain := make([]string, len(told))
	for at, event := range told {
		name, data, _ := strings.Cut(event, " ")
		var held struct {
			Label, Text, State, Reason string
			Blocks                     bool
		}
		if err := json.Unmarshal([]byte(data), &held); err != nil {
			t.Fatalf("read the event %q: %v", event, err)
		}
		words := held.Label + held.Text + held.State
		if held.Blocks {
			words += "true"
		}
		plain[at] = strings.TrimSpace(name + " " + words + " " + held.Reason)
	}
	return plain
}

func TestTheReadOfARunHoldsItsAnswerAndTheQuestionAfterIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks", "op:status", "key:FERRY-1", "key:FERRY-999"},
		Picks: map[string]string{"status:FERRY-1": "done"}}, "", testserver.AgentWrites(&apitest.RecordedWriter{Answer: "The winter timetable waits for the harbour."}))
	run := testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "why is FERRY-1 still open, and close FERRY-999", Line: "do"})
	if ends := barRunEnds(t, w.Bob, run); ends != "done" {
		t.Fatalf("the run ends %q, want done", ends)
	}
	reply := barRunReply(t, w.Bob, run)
	answer, question, both := strings.Cut(reply, "\n\nI cannot find FERRY-999.")
	if !both || !strings.Contains(answer, "The winter timetable waits for the harbour.") || strings.TrimSpace(question) != "Which issue do you mean?" {
		t.Errorf("the read of the run holds the reply %q, want its answer and then its question", reply)
	}
}
