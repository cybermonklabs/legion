//go:build testhooks

package going_test

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	for name, path := range map[string]string{"the events": "/events", "the run": "", "the plan": "/plan"} {
		requireRunNotFoundWithout(t, "after bob lost VAULT, "+name, readRunAs(t, w.Bob, c.Last)(path), "Change the lock", apitest.HarbourCode, "VAULT")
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
	if says := barRunSays(t, w.Bob, c.Last); !strings.Contains(says, "SHA-256 signs them") || strings.Contains(says, apiMoveGoing.GoingWordsHiddenForTest) {
		t.Errorf("bob lost nothing, and his run says:\n%s\nwant its answer", says)
	}
}

func TestATokenHearsNoRunWithoutSourcesThatNamesAProjectItDoesNotRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	token := w.TokenFor(t, apitest.CommandWitnessProject)
	run := testserver.StartBarRun(t, token, apiMoveGoing.GoingRunInputForTest{Words: "what is the harbour code", Line: "ask"})
	w.Tell(t, apitest.CommandBarRuns+"/"+run, replyFrame(t, "VAULT-1 says the harbour code is "+apitest.HarbourCode+"."))
	w.Stop(t, apitest.CommandBarRuns+"/"+run)
	if says := barRunSays(t, w.Alice, run); !strings.Contains(says, apitest.HarbourCode) {
		t.Fatalf("alice reads VAULT at her sign-in, and her token's run says:\n%s\nwant its answer", says)
	}
	if says := barRunSays(t, token, run); strings.Contains(says, apitest.HarbourCode) {
		t.Errorf("the token of %s alone that asked the run hears it name VAULT-1:\n%s", apitest.CommandWitnessProject, says)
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
		paths[reply] = w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "read " + strings.ToLower(private), Line: "ask"})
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
		apiMoveGoing.GoingReviewInputForTest{Decision: "reject", Plan: plan.Number, Version: plan.Version}, "")
	requireRunNotFoundWithout(t, "after bob lost VAULT, the answer to his rejection", res, "Change the lock", apitest.HarbourCode, "VAULT")
}

func TestAStoredReviewIsGivenAgainOnlyWhileItsPersonSeesItsSources(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	path, plan := w.PlanFromVault(t, fileFromVault, filesOneIssue())
	reject := func() (int, string) {
		t.Helper()
		req := apitest.NewDispatchRequest(t, http.MethodPut, path+"/plan-review",
			apiMoveGoing.GoingReviewInputForTest{Decision: "reject", Plan: plan.Number, Version: plan.Version}, "")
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

func TestARepeatedRejectionGivesALimitedMemberWhoLostASourceTheFirstAnswer(t *testing.T) {
	t.Parallel()
	const refusal = "the ferry work changed before this write"
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	quay := w.NewChild(t, "Quay timetable", issue)
	commented := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The harbour code is " + apitest.HarbourCode}, "")
	apitest.RequireCommandStatus(t, "comment the harbour code", commented, http.StatusCreated)
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID
	path, client := w.ProposeFrom(t, "Rename the ferry work and the quay work", []string{"/api/v2/comments/" + comment},
		apitest.E4Rename(t, issue, "Winter ferry work"), apitest.E4Rename(t, quay, "Summer quay timetable"))
	apitest.RequireCommandStatus(t, "approve both changes", w.Review(t, path, w.ReadPlan(t, path),
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	w.AnswerWritesTo(issue, apicode.AdvancesRevision, refusal)
	apitest.RequireCommandStatus(t, "Bob renames the quay work", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
		"/api/v2/issues/"+quay, map[string]string{"title": "Bob's quay timetable"}, ""), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, w.ReadPlan(t, path).Run, []int{0, 1})
	call := func(index int) (agentwire.CallAnswer, error) {
		return client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: index + 1,
			Kind: agentwire.KindRoute, Row: &run.Rows[index].PlanRow, Tool: run.Rows[index].Tool, Arguments: run.Rows[index].Arguments})
	}
	if answer, err := call(0); err != nil || answer.Status != http.StatusConflict {
		t.Fatalf("the rename of the ferry work gets HTTP %d %s, %v, want it refused", answer.Status, answer.Body, err)
	}
	_, err := call(1)
	apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
	alice := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true}
	hides := func() bool {
		t.Helper()
		hidden, err := api.ServerHidesRunWordsForTest(w.Server, t.Context(), alice, apitest.RunIDOf(path))
		if err != nil {
			t.Fatal(err)
		}
		return hidden
	}
	if hides() {
		t.Fatal("control: the plan's words are hidden from alice before the comment is deleted")
	}
	seedAliceOnEveryProject(t, w, "restricted")
	if res := apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""); res.Code/100 != 2 {
		t.Fatalf("delete the comment: HTTP %d %s", res.Code, res.Body)
	}
	if !hides() {
		t.Fatal("control: the plan's words are still shown to alice after the comment they were made from was deleted")
	}
	shown := w.ReadPlan(t, path)
	reject := func(stage string, kept bool) (string, goingplan.Plan) {
		t.Helper()
		req := apitest.NewDispatchRequest(t, http.MethodPut, path+"/plan-review",
			apiMoveGoing.GoingReviewInputForTest{Decision: "reject", Plan: shown.Number, Version: shown.Version}, "")
		req.Header.Set(contracts.IdempotencyKeyHeader, "reject-after-the-loss")
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, req)
		apitest.RequireCommandStatus(t, stage, res, http.StatusOK)
		if apitest.Replayed(res) != kept {
			t.Fatalf("%s is answered from the kept answer: %t, want %t", stage, !kept, kept)
		}
		body := res.Body.String()
		return body, apitest.DecodeBody[goingplan.Plan](t, res)
	}
	first, rejected := reject("the rejection after alice lost the comment", false)
	if reason := rejected.Rows[0].Reason; reason != apiMoveGoing.GoingWordsHiddenForTest {
		t.Fatalf("control: the first rejection tells the refused rename's reason as %q, want it withheld as %q", reason, apiMoveGoing.GoingWordsHiddenForTest)
	}
	if again, _ := reject("the same rejection again", true); again != first {
		t.Errorf("the same rejection answers %s, want the first answer %s", again, first)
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
			requireWaiting := func(when string) {
				t.Helper()
				read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
				if run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, read); run.State != "waiting" || run.Plan == nil || run.Plan.State != "waiting" {
					t.Fatalf("%s the run answers %d %s, want it and its plan waiting", when, read.Code, read.Body)
				}
			}
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			refused := w.ApproveEveryRow(t, w.Bob, path, plan)
			requireRunNotFoundWithout(t, "after bob lost VAULT, which his conversation was told of, his approval", refused, "VAULT", "lock")
			requireRunNotFoundWithout(t, "after bob lost VAULT, which his conversation was told of, his read", apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, ""), "VAULT", "lock")
			w.SetVisibility(t, "VAULT", model.ProjectPublic, apitest.CommandWitnessAlice)
			requireWaiting("once bob sees VAULT again")
			apitest.RequireCommandStatus(t, "approve once bob sees VAULT again", w.ApproveEveryRow(t, w.Bob, path, plan), http.StatusOK)
			if end := barRunEnds(t, w.Bob, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")); end != "done" {
				t.Errorf("the approved run ends %q, want done", end)
			}
		})
	}
}

func TestAPlanMadeFromACommentDeletedSinceIsRefusedItsApprovalAndStaysReadable(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	commented := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/FERRY-1/comments", map[string]any{"body": "The harbour code is " + apitest.HarbourCode}, "")
	apitest.RequireCommandStatus(t, "comment the harbour code", commented, http.StatusCreated)
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID
	path, plan, given := w.PlanAfter(t, "what is FERRY-1 about", fileFromVault, filesOneIssue())
	if !strings.Contains(given, apitest.HarbourCode) {
		t.Fatalf("control: the first answer was not made from the comment:\n%s", given)
	}
	bob := model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}
	hides := func() bool {
		t.Helper()
		hidden, err := api.ServerHidesRunWordsForTest(w.Server, t.Context(), bob, apitest.RunIDOf(path))
		if err != nil {
			t.Fatal(err)
		}
		return hidden
	}
	if hides() {
		t.Fatal("control: the plan's words are hidden from bob before the comment is deleted")
	}
	if res := apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""); res.Code/100 != 2 {
		t.Fatalf("delete the comment: HTTP %d %s", res.Code, res.Body)
	}
	if !hides() {
		t.Fatal("control: the plan's words are still shown to bob after the comment they were made from was deleted")
	}
	refused := w.ApproveEveryRow(t, w.Bob, path, plan)
	apitest.RequireRefused(t, refused, http.StatusForbidden, "GOING_PLAN_SOURCE_LOST")
	if said := refused.Body.String(); strings.Contains(said, apitest.HarbourCode) || !strings.Contains(said, "no longer see") {
		t.Errorf("the refusal says %s, want the reason and nothing of the deleted comment", said)
	}
	read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
	if run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, read); read.Code != http.StatusOK || run.State != "waiting" || run.Plan == nil || run.Plan.State != "waiting" {
		t.Fatalf("after the refusal the run answers %d %s, want it readable, and it and its plan waiting", read.Code, read.Body)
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
			if run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/"); !loses {
				if end := barRunEnds(t, w.Bob, run); end != "done" {
					t.Errorf("the run ends %q, want done", end)
				}
			} else {
				if end := runEndsInTheStore(t, w, run); end != "done" {
					t.Errorf("the run ends %q in the store, want done", end)
				}
				requireRunNotFoundWithout(t, "after bob lost VAULT, his read of the run", apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, ""), "VAULT", "lock", apitest.HarbourCode)
			}
			closed := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/FERRY-1", nil, "")
			if status := apitest.DecodeBody[struct{ Status string }](t, closed).Status; status != "done" {
				t.Errorf("FERRY-1 is %q, want done: its row carries no word of VAULT", status)
			}
			filed := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/FERRY-2", nil, "")
			if made := filed.Code == http.StatusOK; made == loses {
				t.Errorf("the new issue answers %d %s, want it filed: %t", filed.Code, filed.Body, !loses)
			}
			w.SetVisibility(t, "VAULT", model.ProjectPublic, apitest.CommandWitnessAlice)
			read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
			apitest.RequireCommandStatus(t, "read the run once bob sees VAULT", read, http.StatusOK)
			ran := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, read)
			if ran.Plan == nil {
				t.Fatalf("once bob sees VAULT the run holds no plan: %s", read.Body)
			}
			rows := ran.Plan.Rows
			for _, row := range rows {
				want := "done"
				if call, err := goingapi.ParseCall(row.Arguments); err == nil && loses && call.Method == http.MethodPost && call.Path == "/api/v2/issues" {
					want = "skipped"
				}
				if row.State != want || (row.Reason == "") != (want == "done") {
					t.Errorf("row %d (%s) is %s with the reason %q, want %s", row.Number, row.Item, row.State, row.Reason, want)
				}
			}
			for _, row := range rows {
				if row.State == "skipped" && !strings.Contains(row.Reason, "you could no longer see") {
					t.Errorf("once bob sees VAULT again, row %d gives the reason %q, want why it was not made", row.Number, row.Reason)
				}
			}
		})
	}
}

func runEndsInTheStore(t *testing.T, w testserver.CommandWitness, run string) string {
	t.Helper()
	return testwait.Until(t, "the run to end", func() (string, bool) {
		var state string
		if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, run).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state, goingrun.Ended(state)
	})
}

type ferryDocument struct{ key, artifact string }

func TestAnApprovedCallIsWrittenOnlyWhileItsPersonSeesWhereItsWordsCameFrom(t *testing.T) {
	t.Parallel()
	secret := "Harbour code " + apitest.HarbourCode + " opens the east gate"
	read := func(t *testing.T, w testserver.CommandWitness, path string) string {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read "+path, res, http.StatusOK)
		return res.Body.String()
	}
	for _, tc := range []struct {
		name  string
		call  func(*testing.T, testserver.CommandWitness, ferryDocument) agentwire.PlanChange
		holds func(*testing.T, testserver.CommandWitness, ferryDocument) string
	}{
		{"a comment", func(t *testing.T, _ testserver.CommandWitness, ferry ferryDocument) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+ferry.key+"/comments", map[string]any{"body": secret})
		}, func(t *testing.T, w testserver.CommandWitness, ferry ferryDocument) string {
			return read(t, w, "/api/v2/issues/"+ferry.key+"/comments")
		}},
		{"a message to the issue's agents", func(t *testing.T, _ testserver.CommandWitness, ferry ferryDocument) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+ferry.key+"/messages", map[string]any{"body": secret})
		}, func(t *testing.T, w testserver.CommandWitness, ferry ferryDocument) string {
			return read(t, w, "/api/v2/issues/"+ferry.key+"/comments")
		}},
		{"a document edit", func(t *testing.T, w testserver.CommandWitness, ferry ferryDocument) agentwire.PlanChange {
			blocks := apitest.ReadDocumentPreconditionBlocks(t, w.Alice, ferry.artifact)
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+ferry.artifact+"/block-edits", map[string]any{
				"version": 1, "edits": []map[string]any{{"block": blocks[0].ID, "markdown": secret}}})
		}, func(t *testing.T, w testserver.CommandWitness, ferry ferryDocument) string {
			return read(t, w, "/api/v2/artifacts/"+ferry.artifact+"?include=text")
		}},
		{"a rename", func(t *testing.T, _ testserver.CommandWitness, ferry ferryDocument) agentwire.PlanChange {
			return apitest.E4Rename(t, ferry.key, secret)
		}, func(t *testing.T, w testserver.CommandWitness, ferry ferryDocument) string {
			return read(t, w, "/api/v2/issues/"+ferry.key)
		}},
	} {
		for _, loss := range []string{"", "before the call", "inside the write", "between two attempts of the write"} {
			loses := loss != ""
			t.Run(fmt.Sprintf("%s, VAULT lost %s", tc.name, cmp.Or(loss, "never")), func(t *testing.T) {
				t.Parallel()
				ctx, w := t.Context(), testserver.NewCommandWitness(t)
				made := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work", "The ferry leaves at eight.\n\nThe tide is low.\n")
				ferry := ferryDocument{key: made.Key, artifact: made.PrimaryArtifactID}
				source := w.VaultIssue(t)
				apitest.SeedExec(t, w.Db, "the vault issue holds the secret", `update issues set title = $2 where key = $1`, source, secret)
				planner := plannerOf(w.Server, ctx)
				path, run, work := claimPlanned(t, w, planner, "tell the ferry what the vault says", "planner-writes")
				if got, found, err := work.Issue(ctx, source); err != nil || !found || got.Title != secret {
					t.Fatalf("control: the planner reads %s as %+v (found %t, %v), want %q", source, got, found, err, secret)
				}
				work.propose(t, &agentwire.PlanProposal{Summary: "Tell the ferry", Changes: []agentwire.PlanChange{tc.call(t, w, ferry)}})
				endPlanned(t, planner, run, agentwire.StateWaiting)
				if before := tc.holds(t, w, ferry); strings.Contains(before, secret) {
					t.Fatalf("control: the target holds the secret before any write: %s", before)
				}
				plan := w.ReadPlan(t, path)
				apitest.RequireCommandStatus(t, "approve the plan", w.ApproveEveryRow(t, w.Alice, path, plan), http.StatusOK)
				if loss == "before the call" {
					w.LeaveVault(t, source)
				}
				claim, refusal := apiMoveGoing.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "planner-writes"})
				if refusal != nil || claim.Run == nil || len(claim.Run.Rows) != 1 {
					t.Fatalf("claim the approved run: %+v, %v", claim.Run, refusal)
				}
				claimed, row := claim.Run, claim.Run.Rows[0]
				logged, logger := apitest.ServerLog()
				api.ServerDepsForTest(w.Server).Logger = logger
				written := w.RecordWrites()
				if loss == "inside the write" {
					writes := testserver.GoingWritesOf(w.Server)
					canonical, left, leaving := writes.Handler(), new(atomic.Bool), http.NewServeMux()
					leaving.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
						if left.CompareAndSwap(false, true) {
							w.LeaveVault(t, source)
						}
						canonical.ServeHTTP(rw, r)
					})
					writes.Put(leaving)
				}
				armed := make(chan func() []core.WriteAttemptTraceForTest, 1)
				if loss == "between two attempts of the write" {
					apitest.ExpectConflict(t)
					(*api.ServerConflictHookForTest(w.Server)) = &core.WriteConflictHookForTest{}
					api.SetServerWriteAttemptWaitForTest(w.Server, func() time.Duration {
						api.SetServerWriteAttemptWaitForTest(w.Server, nil)
						w.LeaveVault(t, source)
						return 0
					})
					writes := testserver.GoingWritesOf(w.Server)
					canonical, first, conflicting := writes.Handler(), new(atomic.Bool), http.NewServeMux()
					conflicting.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
						if first.CompareAndSwap(false, true) {
							armed <- testserver.RefuseCommits(w.Server, r.Method+" "+r.URL.Path, 1)
						}
						canonical.ServeHTTP(rw, r)
					})
					writes.Put(conflicting)
				}
				apitest.SeedExec(t, w.Db, "make this call the row's third try", `update going_plan_rows set tries = 2 where run_id = $1::uuid`, claimed.ID)
				step := 1
				for _, saved := range claimed.History {
					step = max(step, saved.Step+1)
				}
				_, refusal = apiMoveGoing.AgentListenerCallForTest(planner, ctx, agentwire.CallRequest{Run: claimed.ID, LeaseToken: claimed.LeaseToken, Step: step + row.Row, Call: 1,
					Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
				if written := strings.Contains(tc.holds(t, w, ferry), secret); written == loses {
					t.Errorf("the target holds the secret: %t (the call answered %v), want %t", written, refusal, !loses)
				}
				if loses {
					if rows := w.StoredRowStates(t, path); !slices.Equal(rows, []string{"skipped"}) {
						t.Errorf("the stored rows are %v (the call answered %v), want the one row skipped", rows, refusal)
					}
				} else if got := w.ReadPlan(t, path).Rows[0]; got.State != "done" {
					t.Errorf("the row is %s with the reason %q (the call answered %v), want done", got.State, got.Reason, refusal)
				}
				if loss == "inside the write" || loss == "between two attempts of the write" {
					requireNoHandlerFailure(t, "after alice lost VAULT "+loss, logged)
					if !slices.Equal(written(), []string{planChanged}) {
						t.Errorf("after alice lost VAULT %s, the write answered %v, want %s", loss, written(), planChanged)
					}
				}
				if loss == "between two attempts of the write" {
					select {
					case attempts := <-armed:
						if ran := attempts(); len(ran) != 2 || ran[0].CaseID == "" || ran[1].CaseID != "" {
							t.Errorf("the write ran %+v, want a first attempt that met the armed conflict and a second that did not", ran)
						}
					default:
						t.Error("the write never reached its route")
					}
				}
				if loses {
					requireRunGoneTo(t, w.Alice, path, true, "after alice lost VAULT, which the planner read while she saw it", apitest.HarbourCode, secret)
					return
				}
				for name, part := range map[string]string{"the run": "", "the plan": "/plan"} {
					if said := read(t, w, path+part); !strings.Contains(said, apitest.HarbourCode) {
						t.Errorf("control: while alice sees VAULT, %s reads %s, want the change with its words", name, said)
					}
				}
			})
		}
	}
}

func TestAKeyAReadAnsweredAsItsOwnIsASourceAfterNoIssueStandsUnderIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	hidden := unseenIssue(t, w)
	var listener *apiMoveGoing.AgentListener
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", func(_ *goingagent.Agent, a *apiMoveGoing.AgentListener) { listener = a })
	reader := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true}
	withheld := func(path, body string) bool {
		t.Helper()
		var sources apiMoveGoing.GoingSourceListForTest
		before, err := api.ServerViewerOfForTest(w.Server, ctx, reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := apiMoveGoing.AgentListenerRecordReadForTest(listener, ctx, &sources, reader, before, path,
			agentwire.CallAnswer{Status: http.StatusOK, Body: []byte(body)}); err != nil {
			t.Fatal(err)
		}
		lost, err := api.ServerHiddenSourcesForTest(w.Server, ctx, reader, apiMoveGoing.GoingSourceListAllForTest(&sources))
		if err != nil {
			t.Fatal(err)
		}
		return len(lost) != 0
	}
	if withheld("/api/v2/issues/FERRY-1", `{"key":"FERRY-1","title":"Ferry timetable for the winter"}`) {
		t.Fatal("control: an answer about an issue alice sees is withheld from her")
	}
	const moved = "VAULT-7"
	if !withheld("/api/v2/issues/"+moved, `{"key":"`+moved+`","title":"Harbour code `+apitest.HarbourCode+` opens the east gate"}`) {
		t.Errorf("an answer about %s, under which no issue stands any more, stays readable: its old title may name what alice cannot see now", moved)
	}
	if !withheld("/api/v2/issues/"+moved+"/messages", `{"items":[],"total":0}`) {
		t.Errorf("an answer of a read that addressed %s, under which no issue stands any more, stays readable", moved)
	}
	missing := withheld("/api/v2/issues/FERRY-1", `{"key":"FERRY-1","title":"About MOAT-999"}`)
	if named := withheld("/api/v2/issues/FERRY-1", `{"key":"FERRY-1","title":"About `+hidden+`"}`); named != missing {
		t.Errorf("a key in an answer's text tells a hidden issue from a missing one: withheld %t for %s, %t for MOAT-999", named, hidden, missing)
	}
}

func TestAPlanRefusedToItsReaderListsItsConversationWithoutItsCounts(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	run := waitingPlan(t, w, w.Alice, private, "Rename the vault work")
	type counted struct {
		Run     string `json:"run"`
		Changes int    `json:"changes"`
		Issues  int    `json:"issues"`
	}
	type conversation struct {
		ID     string   `json:"id"`
		Latest string   `json:"latest"`
		Plan   *counted `json:"plan"`
	}
	read := func() (listed, one *conversation, inboxed bool) {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/going-conversations?state=waiting", nil, "")
		apitest.RequireCommandStatus(t, "list the waiting conversations", res, http.StatusOK)
		for _, item := range apitest.DecodeBody[struct{ Items []conversation }](t, res).Items {
			if item.Latest == run {
				listed = &item
			}
		}
		if listed != nil {
			res = apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/going-conversations/"+listed.ID, nil, "")
			apitest.RequireCommandStatus(t, "read the conversation", res, http.StatusOK)
			found := apitest.DecodeBody[conversation](t, res)
			one = &found
		}
		res = apitest.DispatchRequest(t, w.Alice, http.MethodGet, meInboxPath, nil, "")
		apitest.RequireCommandStatus(t, "read the Inbox", res, http.StatusOK)
		for _, item := range apitest.DecodeBody[struct {
			Items []struct {
				Kind string   `json:"kind"`
				Plan *counted `json:"plan"`
			}
		}](t, res).Items {
			inboxed = inboxed || item.Kind == "plan" && item.Plan != nil && item.Plan.Run == run
		}
		return listed, one, inboxed
	}
	listed, one, inboxed := read()
	if listed == nil || listed.Plan == nil || listed.Plan.Changes != 1 || listed.Plan.Issues != 1 || one == nil || one.Plan == nil || !inboxed {
		t.Fatalf("control: while alice sees VAULT her conversation lists %+v, reads %+v and the Inbox holds its plan: %t; want the counts of one change on one issue", listed, one, inboxed)
	}
	id := listed.ID
	w.LeaveVault(t, private)
	listed, _, inboxed = read()
	if listed != nil {
		t.Errorf("after alice lost VAULT her waiting conversation is still listed as %+v, want it left out as a run that nobody made", listed)
	}
	requireRunNotFoundWithout(t, "after alice lost VAULT, her read of the conversation", apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/going-conversations/"+id, nil, ""),
		private, "Rename the vault work")
	if inboxed {
		t.Error("after alice lost VAULT her Inbox still holds the plan refused to her, with its counts")
	}
}

// TestAConversationKeepsAnEarlierTurnWhosePlaceItsPersonLost begins a conversation in the private project and goes on with it
// in the public one, and then the member leaves the private project. The newest run is still the member's to read, so the two
// conversation routes show the conversation with the first turn's place withheld, on a server with a request pool and row
// security on. The same two routes with every statement in the role of requests lose the conversation, because the policy of
// going_runs hides the first run from a reader who does not see its place. So the routes read runs as the tables' owner, and
// wait in testdata/owner-pool-routes until their reads of runs take owner rules.
func TestAConversationKeepsAnEarlierTurnWhosePlaceItsPersonLost(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	w := newGoingWorld(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	w.rig.MakePrivate(t)
	first := w.start(t, w.member, map[string]string{"project": apitest.PrivateTestProject}, "")
	w.answer(t, first)
	w.stop(t, first)
	second := w.start(t, w.member, map[string]string{"project": apitest.BrokerTestProject}, first)
	w.answer(t, second)
	w.stop(t, second)
	type place struct {
		Project string `json:"project"`
	}
	type conversation struct {
		ID            string `json:"id"`
		Context       *place `json:"context"`
		LatestContext *place `json:"latest_context"`
		Turns         []struct {
			Context *place `json:"context"`
		} `json:"turns"`
	}
	projectOf := func(at *place) string {
		if at == nil {
			return ""
		}
		return at.Project
	}
	read := func(handler http.Handler) (*conversation, *httptest.ResponseRecorder) {
		t.Helper()
		res := w.member.send(t, handler, http.MethodGet, apitest.GoingConversations, nil)
		apitest.RequireTaken(t, "the member lists the conversations", res, http.StatusOK)
		var listed *conversation
		for _, item := range apitest.DecodeBody[struct{ Items []conversation }](t, res).Items {
			if item.ID == first {
				listed = &item
			}
		}
		return listed, w.member.send(t, handler, http.MethodGet, apitest.GoingConversations+"/"+first, nil)
	}
	if listed, _ := read(w.rig.Handler); listed == nil || projectOf(listed.Context) != apitest.PrivateTestProject {
		t.Fatalf("control: while the member sees the private project the list gives the conversation as %+v, want it with its place in %s", listed, apitest.PrivateTestProject)
	}
	w.takeTheMemberOff(t)
	storetest.TurnRowSecurityOn(t, w.rig.Database)

	listed, one := read(w.rig.Handler)
	if listed == nil || listed.Context != nil || projectOf(listed.LatestContext) != apitest.BrokerTestProject {
		t.Errorf("once the member left the private project the list gives the conversation as %+v, want it with the first turn's place withheld and the newest turn's in %s",
			listed, apitest.BrokerTestProject)
	}
	apitest.RequireTaken(t, "the member reads the conversation", one, http.StatusOK)
	if got := apitest.DecodeBody[conversation](t, one); got.Context != nil || len(got.Turns) != 2 || got.Turns[0].Context != nil || projectOf(got.Turns[1].Context) != apitest.BrokerTestProject {
		t.Errorf("once the member left the private project the conversation reads %s, want both turns with the first turn's place withheld", one.Body)
	}

	requests := testserver.RoutesOnRequests(t, w.rig.Database, w.rig.Served, "GET "+apitest.GoingConversations, "GET "+apitest.GoingConversations+"/{id}")
	if listed, one := read(requests); listed != nil || one.Code != http.StatusNotFound {
		t.Errorf("the conversation routes with every statement in the role of requests list it as %+v and read it as %d %s, want it lost: "+
			"the policy of going_runs hides the first run", listed, one.Code, one.Body)
	}
}
