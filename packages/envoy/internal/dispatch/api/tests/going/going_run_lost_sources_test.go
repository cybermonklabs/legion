//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADeletedCommentIsNoSourceOfTheAnswerAfterIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	written := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The winter timetable waits for the harbour."}, "")
	apitest.RequireCommandStatus(t, "comment on the issue", written, http.StatusCreated)
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, written).ID
	apitest.RequireCommandStatus(t, "delete the comment", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""), http.StatusOK)

	c := w.Converse(t, w.Alice)
	c.Ask(t, "what is "+issue+" about", "The winter timetable is on its way.", &apitest.ScriptedDecisions{})
	says := barRunSays(t, w.Alice, c.Last)
	if strings.Contains(says, core.GoingWordsHiddenForTest) || !strings.Contains(says, "on its way") {
		t.Fatalf("after a comment of %s was deleted before the question, the run says:\n%s\nwant the answer, and no withheld line", issue, says)
	}
	if reply := barRunReply(t, w.Alice, c.Last); reply == core.GoingWordsHiddenForTest {
		t.Fatalf("the read of the run holds %q, want the answer: the person lost nothing", reply)
	}
}

func TestAPlanKeepsNoWordsMadeFromASourceItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	c := w.Converse(t, w.Bob)
	c.Ask(t, "what is VAULT-1 about", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	c.File(t, "file an issue for that in "+apitest.CommandWitnessProject)
	run := c.Last
	plan := func() string {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
		apitest.RequireCommandStatus(t, "read the run and its plan", res, http.StatusOK)
		var read struct {
			Plan *struct {
				Rows []struct {
					Arguments json.RawMessage `json:"arguments"`
				} `json:"rows"`
			} `json:"plan"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &read); err != nil {
			t.Fatal(err)
		}
		if read.Plan == nil || len(read.Plan.Rows) == 0 {
			t.Fatalf("the run holds no plan: %s", res.Body)
		}
		var written []string
		for _, row := range read.Plan.Rows {
			written = append(written, string(row.Arguments))
		}
		return strings.Join(written, "\n")
	}
	if held := plan(); !strings.Contains(held, "lock") {
		t.Fatalf("while bob sees VAULT the plan holds %s, want the title the run wrote", held)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	says := barRunSays(t, w.Bob, run)
	replace := strings.Index(says, "event: "+question.FrameReplace)
	if replace < 0 || !strings.Contains(says[replace:min(replace+60, len(says))], `{"blocks":true}`) || replace > strings.Index(says, core.GoingWordsHiddenForTest) {
		t.Errorf("the stream of a run whose reader lost a source does not take back its blocks before the fixed line:\n%s", says)
	}
	held := plan()
	if strings.Contains(held, "lock") || strings.Contains(held, apitest.HarbourCode) {
		t.Errorf("after bob lost VAULT the plan still holds the words made from it: %s", held)
	}
	if !strings.Contains(held, apitest.CommandWitnessProject) {
		t.Errorf("the plan lost the project its row writes in: %s", held)
	}
}

func TestARunThatRecordedNoSourceIsJudgedByTheWordsItWrote(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	c := w.Converse(t, w.Bob)
	said := "VAULT-1 says the harbour code is " + apitest.HarbourCode + "."
	c.Ask(t, "what is the harbour code", said, &apitest.ScriptedDecisions{})
	run := c.Last
	if _, err := w.Db.Pool.Exec(t.Context(), `update going_run_steps set body = body - 'made_from' where run_id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	if says := barRunSays(t, w.Bob, run); !strings.Contains(says, apitest.HarbourCode) || strings.Contains(says, core.GoingWordsHiddenForTest) {
		t.Fatalf("while bob sees VAULT, a run that recorded no source says:\n%s\nwant its answer", says)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	says := barRunSays(t, w.Bob, run)
	for _, word := range []string{apitest.HarbourCode, "VAULT"} {
		if strings.Contains(says, word) {
			t.Errorf("after bob lost VAULT, a run that recorded no source still says %q:\n%s", word, says)
		}
	}
	if strings.Contains(says, "event: reply\n") || strings.Count(says, "event: end\n") != 1 {
		t.Errorf("after bob lost VAULT, a run that recorded no source says:\n%s\nwant its end without its answer", says)
	}
	if reply := barRunReply(t, w.Bob, run); reply != "" {
		t.Errorf("the read of a run that recorded no source holds %q, want no answer", reply)
	}
}

func TestARunThatNamesNothingItsReaderLostKeepsItsWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	c := w.Converse(t, w.Bob)
	c.Ask(t, "what is "+apitest.CommandWitnessProject+"-1 about", "The winter timetable is on its way.", &apitest.ScriptedDecisions{})
	run := c.Last
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	if _, err := w.Db.Pool.Exec(t.Context(), `update going_run_steps set body = body - 'made_from' where run_id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	if says := barRunSays(t, w.Bob, run); !strings.Contains(says, "on its way") || strings.Contains(says, core.GoingWordsHiddenForTest) {
		t.Errorf("a run that names nothing bob lost says:\n%s\nwant its answer", says)
	}
}

func TestARunStartedAgainFinishesTheAnswerItShowed(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	run := testserver.StartBarRun(t, w.Bob, api.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
	// What a run that was stopped while it answered leaves behind: a block on the page, and no
	// reply under it. The judgment below answers that the request asks nothing.
	if _, err := w.Db.Pool.Exec(t.Context(), `insert into going_run_events (run_id, sequence, name, data)
		values ($1::uuid, 1, 'block', jsonb_build_object('block', jsonb_build_object('kind', 'table')))`, run); err != nil {
		t.Fatal(err)
	}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}}, "",
		func(a *core.AgentListener) {
			api.ServerDepsForTest(api.AgentListenerSForTest(a)).ChangeWriter = &apitest.RecordedWriter{Answer: apitest.HarbourAnswer}
		})
	testwait.Until(t, "the run to answer or to wait for its person", func() (string, bool) {
		res := apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		read := apitest.DecodeBody[struct{ State, Reply string }](t, res)
		return read.State + " " + read.Reply, read.Reply != "" || read.State == "waiting" || read.State == "done" || read.State == "failed"
	})
	if reply := barRunReply(t, w.Bob, run); reply == "" {
		t.Error("a run started again after it showed a block writes no words under the block")
	}
}
