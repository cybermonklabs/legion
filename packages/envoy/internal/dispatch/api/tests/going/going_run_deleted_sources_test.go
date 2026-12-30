//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func finishes(w core.QuestionWorkForTest, t *testing.T, reply string) {
	t.Helper()
	if err := w.Show(t.Context(), question.FrameReply, map[string]string{"text": reply}); err != nil {
		t.Fatal(err)
	}
	if _, refusal := core.AgentListenerEndForTest(core.QuestionWorkAForTest(&w), t.Context(), agentwire.EndRequest{Run: core.QuestionWorkRunForTest(&w).ID, LeaseToken: core.QuestionWorkRunForTest(&w).LeaseToken, State: agentwire.StateDone}); refusal != nil {
		t.Fatal(refusal)
	}
}

func TestAPostReadBeforeItsDeletionStaysASourceThoughTheHistoryTellsOfTheDeletion(t *testing.T) {
	t.Parallel()
	for _, post := range []struct{ kind, list string }{{"comments", "/comments"}, {"messages", "/messages"}} {
		for _, first := range []string{post.list, "/events"} {
			t.Run(post.kind+" read from "+first, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
				written := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/"+post.kind, map[string]any{"body": "The harbour code is " + apitest.HarbourCode + "."}, "")
				apitest.RequireCommandStatus(t, "write the post", written, http.StatusCreated)
				id := apitest.DecodeBody[struct{ ID string }](t, written).ID

				run := w.Claimed(t, w.Bob, "what is the harbour code")
				testserver.Reads(run, t, "/api/v2/issues/"+issue+first, apitest.HarbourCode)
				apitest.RequireCommandStatus(t, "delete the post", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/"+post.kind+"/"+id, nil, ""), http.StatusOK)
				testserver.Reads(run, t, "/api/v2/issues/"+issue+"/events", ".deleted")
				finishes(run, t, "The harbour code is "+apitest.HarbourCode+".")

				if reply := barRunReply(t, w.Bob, core.QuestionWorkRunForTest(&run).ID); strings.Contains(reply, apitest.HarbourCode) {
					t.Errorf("the answer made from a post that is deleted reads %q", reply)
				}
				c := w.Converse(t, w.Bob)
				c.Last = core.QuestionWorkRunForTest(&run).ID
				if input := c.File(t, "file an issue for that in "+apitest.CommandWitnessProject); strings.Contains(input, apitest.HarbourCode) {
					t.Error("the words of a deleted post reach the writer of a later change")
				}
			})
		}
	}
}

func TestAPostDeletedBeforeTheQuestionWithholdsNoAnswer(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	for _, kind := range []string{"comments", "messages"} {
		written := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/"+kind, map[string]any{"body": "The harbour code is " + apitest.HarbourCode + "."}, "")
		apitest.RequireCommandStatus(t, "write the post", written, http.StatusCreated)
		id := apitest.DecodeBody[struct{ ID string }](t, written).ID
		apitest.RequireCommandStatus(t, "delete the post", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/"+kind+"/"+id, nil, ""), http.StatusOK)
	}
	run := w.Claimed(t, w.Bob, "what happened on "+issue)
	testserver.Reads(run, t, "/api/v2/issues/"+issue+"/comments", "deleted_at")
	testserver.Reads(run, t, "/api/v2/issues/"+issue+"/messages", "deleted_at")
	testserver.Reads(run, t, "/api/v2/issues/"+issue+"/events?limit=2", ".created")
	testserver.Reads(run, t, "/api/v2/issues/"+issue+"/events", "message.deleted")
	finishes(run, t, "Two posts were deleted.")
	if reply := barRunReply(t, w.Bob, core.QuestionWorkRunForTest(&run).ID); reply != "Two posts were deleted." {
		t.Errorf("an answer that read no word of the deleted posts reads %q", reply)
	}
}

func TestAnAnswerMadeFromTheListOfPeopleIsWithheldFromARestrictedMember(t *testing.T) {
	t.Parallel()
	const carol = "carol@d.example"
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), carol, "restricted", "VAULT")
	run := w.Claimed(t, w.Bob, "what is Carol's e-mail address")
	testserver.Reads(run, t, "/api/v1/people", carol)
	finishes(run, t, "It is "+carol+".")
	if reply := barRunReply(t, w.Bob, core.QuestionWorkRunForTest(&run).ID); !strings.Contains(reply, carol) {
		t.Fatalf("a member who may read the list of people is answered %q", reply)
	}
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessBob, "restricted", apitest.CommandWitnessProject)
	apitest.RequireCommandStatus(t, "the list of people as a restricted member", apitest.DispatchRequest(t, w.Bob, http.MethodGet, "/api/v1/people", nil, ""), http.StatusForbidden)
	if reply := barRunReply(t, w.Bob, core.QuestionWorkRunForTest(&run).ID); strings.Contains(reply, carol) {
		t.Errorf("a restricted member, who may not read the list of people, is answered %q", reply)
	}
}

func TestAPlansSummaryIsWithheldWithTheWordsItWasMadeFrom(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	path := w.PlanFromTheVault(t, "Harbour code "+apitest.HarbourCode, "Ferry work rewritten")
	if before := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, ""); !strings.Contains(before.Body.String(), apitest.HarbourCode) {
		t.Fatalf("the plan does not show its summary: %s", before.Body)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	after := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, "")
	apitest.RequireCommandStatus(t, "read the plan", after, http.StatusOK)
	if strings.Contains(after.Body.String(), apitest.HarbourCode) || !strings.Contains(after.Body.String(), core.GoingPlanSummaryWordsForTest) {
		t.Errorf("a plan made from an issue its person no longer sees reads %s", after.Body)
	}
}

func TestAChangeIsNotWrittenWhenItsWordsAreLostBetweenItsCheckAndItsWrite(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]bool{"kept": false, "lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			path := w.PlanFromTheVault(t, "Changes 1 issue", "Harbour code "+apitest.HarbourCode)
			api.ServerAgentSocketsForTest(w.Server).Add(1)
			read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, "")
			apitest.RequireCommandStatus(t, "read the plan", read, http.StatusOK)
			apitest.RequireCommandStatus(t, "approve the plan", w.ApproveEveryRow(t, w.Bob, path, apitest.DecodeBody[goingplan.Plan](t, read)), http.StatusOK)
			writes, called := (*api.ServerGoingWritesForTest(w.Server)), false
			between := http.NewServeMux()
			between.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				called = true
				if lost {
					w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
				}
				writes.ServeHTTP(out, r)
			})
			(*api.ServerGoingWritesForTest(w.Server)) = between
			w.PlannerCarriesOut(t, 0)
			var title string
			if err := w.Db.Pool.QueryRow(t.Context(), `select title from issues where key = 'FERRY-1'`).Scan(&title); err != nil {
				t.Fatal(err)
			}
			if !called || strings.Contains(title, apitest.HarbourCode) == lost {
				t.Fatalf("the write was reached: %v, and the title is %q", called, title)
			}
			done := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, "")
			apitest.RequireCommandStatus(t, "read the plan again", done, http.StatusOK)
			if state, want := apitest.DecodeBody[goingplan.Plan](t, done).Rows[0].State, map[bool]string{false: "done", true: "skipped"}[lost]; state != want {
				t.Errorf("the change is %s, want %s", state, want)
			}
		})
	}
}
