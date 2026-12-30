//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestNoReadOfARunShowsAPlansWordsFromASourceItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	c := w.Converse(t, w.Bob)
	c.Ask(t, "what is VAULT-1 about", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	c.File(t, "file an issue for that in "+apitest.CommandWitnessProject)
	reads := func() map[string]string {
		t.Helper()
		said := map[string]string{"the events": barRunSays(t, w.Bob, c.Last)}
		for name, path := range map[string]string{"the run": "", "the plan": "/plan"} {
			res := apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.CommandBarRuns+"/"+c.Last+path, nil, "")
			apitest.RequireCommandStatus(t, "read "+name, res, http.StatusOK)
			said[name] = res.Body.String()
		}
		return said
	}
	for _, name := range []string{"the run", "the plan"} {
		if said := reads()[name]; !strings.Contains(said, "Change the lock") {
			t.Fatalf("while bob sees VAULT, %s holds %s, want the title the run wrote", name, said)
		}
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	for name, said := range reads() {
		if strings.Contains(said, "Change the lock") {
			t.Errorf("after bob lost VAULT, %s still holds the title made from it: %s", name, said)
		}
	}
}

func TestARunThatRecordedNoSourceKeepsWordsThatOnlyLookLikeAKey(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	c := w.Converse(t, w.Bob)
	c.Ask(t, "how are the names stored", "The names are UTF-8, and SHA-256 signs them.", &apitest.ScriptedDecisions{})
	if _, err := w.Db.Pool.Exec(t.Context(), `update going_run_steps set body = body - 'made_from' where run_id = $1::uuid`, c.Last); err != nil {
		t.Fatal(err)
	}
	if says := barRunSays(t, w.Bob, c.Last); !strings.Contains(says, "SHA-256 signs them") || strings.Contains(says, core.GoingWordsHiddenForTest) {
		t.Errorf("bob lost nothing, and his run says:\n%s\nwant its answer", says)
	}
}

func TestATokenHearsNoRunWithoutSourcesThatNamesAProjectItDoesNotRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	c := w.Converse(t, w.Alice)
	c.Ask(t, "what is the harbour code", "VAULT-1 says the harbour code is "+apitest.HarbourCode+".", &apitest.ScriptedDecisions{})
	if _, err := w.Db.Pool.Exec(t.Context(), `update going_run_steps set body = body - 'made_from' where run_id = $1::uuid`, c.Last); err != nil {
		t.Fatal(err)
	}
	if says := barRunSays(t, w.Alice, c.Last); !strings.Contains(says, apitest.HarbourCode) {
		t.Fatalf("alice reads VAULT, and her run says:\n%s\nwant its answer", says)
	}
	if says := barRunSays(t, w.TokenFor(t, apitest.CommandWitnessProject), c.Last); strings.Contains(says, apitest.HarbourCode) {
		t.Errorf("a token of %s alone hears a run that names VAULT-1:\n%s", apitest.CommandWitnessProject, says)
	}
}

func TestARunWithoutSourcesIsHiddenByWordsThatSayMoreThanTheKeyItsPersonTyped(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	runs := map[string]bool{
		"[Vault work](dispatch://" + private + ") is the issue.":       true,
		"I cannot find " + private + ". Which issue do you mean?":      false,
		"The names are UTF-8, and nothing else is written about them.": false,
	}
	paths := map[string]string{}
	for reply := range runs {
		paths[reply] = w.Ask(t, api.GoingRunInputForTest{Words: "read " + strings.ToLower(private), Line: "ask"})
		w.Tell(t, paths[reply], replyFrame(t, reply))
		w.Stop(t, paths[reply])
	}
	check := func(reader string, lost bool) {
		t.Helper()
		for reply, names := range runs {
			hidden, err := api.ServerHidesRunWordsForTest(w.Server, t.Context(), model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true},
				strings.TrimPrefix(paths[reply], apitest.CommandBarRuns+"/"))
			if err != nil || hidden != (lost && names) {
				t.Errorf("%s: the run that says %q is hidden: %t (%v), want %t", reader, reply, hidden, err, lost && names)
			}
		}
	}
	check("control: alice", false)
	w.LeaveVault(t, private)
	check("alice, who lost VAULT", true)
}

func TestAPlanWithoutWordsKeepsNamesAndTakesOutTextAtAnyDepth(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]string{
		"a field": `{"issue":"FERRY-1","title":"the lock"}`,
		"a list":  `{"issue":"FERRY-1","labels":["the lock"]}`,
		"a claim": `{"issue":"FERRY-1","claim":{"kind":"user","id":"bob"},"note":"the lock"}`,
		"an edit": `{"issue":"FERRY-1","ops":[{"op":"replace","text":"the lock"}]}`,
	} {
		kept := string(core.WithoutWordsForTest(json.RawMessage(held)))
		if strings.Contains(kept, "the lock") || !strings.Contains(kept, `"FERRY-1"`) {
			t.Errorf("%s: %s becomes %s, want the issue and none of the text", name, held, kept)
		}
	}
}

const fileFromVault = "file an issue for that in " + apitest.CommandWitnessProject

func filesOneIssue() *apitest.ScriptedDecisions {
	return &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}}
}

func closesAndFiles() *apitest.ScriptedDecisions {
	return &apitest.ScriptedDecisions{Yes: []string{"op:create", "op:status"},
		Picks: map[string]string{"project:$0": apitest.CommandWitnessProject, "status:FERRY-1": "done"}}
}

func TestTheReviewOfAPlanAnswersWithoutWordsFromASourceItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	path, plan := w.PlanFromVault(t, fileFromVault, filesOneIssue())
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	res := apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/plan-review",
		api.GoingReviewInputForTest{Decision: "reject", Plan: plan.Number, Version: plan.Version}, "")
	apitest.RequireCommandStatus(t, "reject the plan", res, http.StatusOK)
	if said := res.Body.String(); strings.Contains(said, "Change the lock") || !strings.Contains(said, `"rejected"`) {
		t.Errorf("after bob lost VAULT, the answer to his rejection is %s, want the rejected plan without its title", said)
	}
}

func TestAStoredReviewIsGivenAgainOnlyWhileItsPersonSeesItsSources(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	path, plan := w.PlanFromVault(t, fileFromVault, filesOneIssue())
	reject := func() (int, string) {
		t.Helper()
		req := apitest.NewDispatchRequest(t, http.MethodPut, path+"/plan-review",
			api.GoingReviewInputForTest{Decision: "reject", Plan: plan.Number, Version: plan.Version}, "")
		req.Header.Set(contracts.IdempotencyKeyHeader, "reject-once")
		res := httptest.NewRecorder()
		w.Bob.ServeHTTP(res, req)
		return res.Code, res.Body.String()
	}
	status, first := reject()
	if status != http.StatusOK || !strings.Contains(first, "Change the lock") {
		t.Fatalf("the first rejection answers %d %s, want the plan with its title", status, first)
	}
	if _, again := reject(); again != first {
		t.Fatalf("while bob sees VAULT, the same request answers %s, want the first answer again", again)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	if status, again := reject(); strings.Contains(again, "Change the lock") || status != http.StatusNotFound {
		t.Errorf("after bob lost VAULT, the same request answers %d %s, want 404 and no title", status, again)
	}
}

func TestAPlanIsApprovedOnlyWhileItsPersonSeesWhatItWasMadeFrom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words string
		decisions   *apitest.ScriptedDecisions
	}{
		{"a plan that holds words from it", fileFromVault, filesOneIssue()},
		{"a plan that holds none", "close FERRY-1", &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:FERRY-1": "done"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			path, plan := w.PlanFromVault(t, tc.words, tc.decisions)
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			refused := w.ApproveEveryRow(t, w.Bob, path, plan)
			apitest.RequireRefused(t, refused, http.StatusForbidden, "GOING_PLAN_SOURCE_LOST")
			if said := refused.Body.String(); strings.Contains(said, "VAULT") || strings.Contains(said, "lock") || !strings.Contains(said, "no longer see") {
				t.Errorf("the refusal says %s, want the reason and nothing of what bob lost", said)
			}
			read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
			if run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, read); run.State != "waiting" || run.Plan.State != "waiting" {
				t.Fatalf("after the refusal the run is %s and its plan %s, want both waiting", run.State, run.Plan.State)
			}
			w.SetVisibility(t, "VAULT", model.ProjectPublic, apitest.CommandWitnessAlice)
			apitest.RequireCommandStatus(t, "approve once bob sees VAULT again", w.ApproveEveryRow(t, w.Bob, path, plan), http.StatusOK)
			if end := barRunEnds(t, w.Bob, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")); end != "done" {
				t.Errorf("the approved run ends %q, want done", end)
			}
		})
	}
}

func TestAnApprovedRowIsWrittenOnlyWhileItsPersonSeesWhereItsWordsCameFrom(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]bool{"bob still sees VAULT": false, "bob lost VAULT after he approved": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			path, plan := w.PlanFromVault(t, "close FERRY-1 and "+fileFromVault, closesAndFiles())
			if len(plan.Rows) != 2 {
				t.Fatalf("the plan holds %+v, want a status and a new issue", plan.Rows)
			}
			hold := w.HoldWrites(t, path)
			apitest.RequireCommandStatus(t, "approve the plan", w.ApproveEveryRow(t, w.Bob, path, plan), http.StatusOK)
			if loses {
				w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			}
			hold.Release()
			if end := barRunEnds(t, w.Bob, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")); end != "done" {
				t.Errorf("the run ends %q, want done", end)
			}
			closed := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/FERRY-1", nil, "")
			if status := apitest.DecodeBody[struct{ Status string }](t, closed).Status; status != "done" {
				t.Errorf("FERRY-1 is %q, want done: its row carries no word of VAULT", status)
			}
			filed := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/FERRY-2", nil, "")
			if made := filed.Code == http.StatusOK; made == loses {
				t.Errorf("the new issue answers %d %s, want it filed: %t", filed.Code, filed.Body, !loses)
			}
			read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
			for _, row := range apitest.DecodeBody[api.GoingRunWithPlanForTest](t, read).Plan.Rows {
				want := "done"
				if loses && row.Tool == "dispatch_issue" {
					want = "skipped"
				}
				if row.State != want || (row.Reason == "") != (want == "done") {
					t.Errorf("row %d (%s) is %s with the reason %q, want %s", row.Number, row.Tool, row.State, row.Reason, want)
				}
			}
			w.SetVisibility(t, "VAULT", model.ProjectPublic, apitest.CommandWitnessAlice)
			read = apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
			for _, row := range apitest.DecodeBody[api.GoingRunWithPlanForTest](t, read).Plan.Rows {
				if row.State == "skipped" && !strings.Contains(row.Reason, "you could no longer see") {
					t.Errorf("once bob sees VAULT again, row %d gives the reason %q, want why it was not made", row.Number, row.Reason)
				}
			}
		})
	}
}
