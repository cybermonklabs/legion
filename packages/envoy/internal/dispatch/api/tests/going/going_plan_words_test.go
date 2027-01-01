//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

func hiddenProjectIssue(t *testing.T, w testserver.CommandWitness, project string) string {
	t.Helper()
	hidden := testserver.CreateTestIssue(t, w.Bob, project, "Hidden work")
	apitest.SeedExec(t, w.Db, "make "+project+" private", `update projects set owner = $1, visibility = 'private' where key = $2`, apitest.CommandWitnessBob, project)
	apitest.RequireCommandStatus(t, "alice never reads "+hidden, apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+hidden, nil, ""), http.StatusNotFound)
	return hidden
}

func plansChanges(t *testing.T, w testserver.CommandWitness) {
	t.Helper()
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(w.Server, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
}

func runID(path string) string {
	return strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
}

func TestAProjectWordInTheWordsOfARunHidesNothing(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	hiddenProjectIssue(t, w, "API")
	hiddenProjectIssue(t, w, "STOPPED")

	path, _ := w.Propose(t, "create an issue to improve the tests", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Improve API tests"}))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the create under a title that names API", w.Review(t, path, plan,
		apitest.CommandTick{Row: 0, Tick: true, Values: map[string]string{"title": "Improve API docs"}}), http.StatusOK)
	w.PlannerCarriesOut(t, 0)
	made := w.Reaches(t, path, "done").Plan
	if made == nil || made.Rows[0].State != "done" || made.Rows[0].Created == "" {
		t.Fatalf("the made create reads %+v, want it done and its new issue named", made)
	}
	created := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+made.Rows[0].Created, nil, "")
	apitest.RequireCommandStatus(t, "alice reads the issue the run made", created, http.StatusOK)
	if title := apitest.DecodeBody[struct{ Title string }](t, created).Title; title != "Improve API docs" {
		t.Errorf("the run made an issue titled %q, want %q", title, "Improve API docs")
	}
	if told := w.RowsAndEnd(t, path); !slices.Equal(told, []apitest.StreamedRun{{Name: "row", Plan: 1, Row: 0, State: "done"}, {Name: "end", State: "done"}}) {
		t.Errorf("the made create replays %+v", told)
	}

	asked := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "read the tests", Line: "do"})
	const called, reply, stopped = "Checked the API tests", "The API tests are fine.", "STOPPED: its person stopped it"
	w.Tell(t, asked, calledFrame(t, called), replyFrame(t, reply))
	w.Stop(t, asked)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, asked, nil, "")
	apitest.RequireCommandStatus(t, "read the stopped run", res, http.StatusOK)
	if run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, res); run.Reply != reply || run.StopReason == nil || *run.StopReason != stopped {
		t.Errorf("the stopped run reads %s, want the reply %q and the reason %q", res.Body, reply, stopped)
	}
	events := strings.Join(replayEvents(t, w.Alice, asked, ""), "\n")
	for _, said := range []string{called, reply, stopped} {
		if !strings.Contains(events, said) {
			t.Errorf("the stopped run replays %q, without %q", events, said)
		}
	}
}

func TestThePersonsOwnWordsHideNothingOfTheirPlan(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a_hidden_key", "a_hidden_project", "no_project"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			unseen := unseenIssue(t, w)
			plansChanges(t, w)
			word := map[string]string{"a_hidden_key": unseen, "a_hidden_project": "MOAT", "no_project": "ZENITH"}[name]
			planner := plannerOf(w.Server, ctx)
			proposed := func(input apiMoveGoing.GoingRunInputForTest, title, instance string) string {
				t.Helper()
				path, run, work := claimAsked(t, w, planner, input, instance)
				if _, found, err := work.Issue(ctx, issue); err != nil || !found {
					t.Fatalf("control: the planner reads %s: %t, %v", issue, found, err)
				}
				proposeFrom(t, planner, run, work, apitest.E4Rename(t, issue, title))
				return path
			}
			planCode := func(path string) int {
				return apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "").Code
			}

			asked := proposed(apiMoveGoing.GoingRunInputForTest{Words: "rename the ferry work to Clean " + word, Line: "do"}, "Clean "+word, "asked")
			if code := planCode(asked); code != http.StatusOK {
				t.Errorf("alice typed %s in her request, and its plan answers HTTP %d", word, code)
			}

			first, firstRun, firstWork := claimAsked(t, w, planner, apiMoveGoing.GoingRunInputForTest{Words: "rename my work to Clean " + word, Line: "do"}, "first")
			if err := firstWork.Reply(ctx, "Which work do you mean?"); err != nil {
				t.Fatal(err)
			}
			endPlanned(t, planner, firstRun, agentwire.StateDone)
			continued := proposed(apiMoveGoing.GoingRunInputForTest{Words: "the ferry work", Line: "do", Continues: runID(first)}, "Clean "+word, "continued")
			if code := planCode(continued); code != http.StatusOK {
				t.Errorf("alice typed %s in an earlier request of the conversation, and the follow-up's plan answers HTTP %d", word, code)
			}

			planners := proposed(apiMoveGoing.GoingRunInputForTest{Words: "rename the ferry work", Line: "do"}, "Plain "+word, "planners")
			if want, code := map[bool]int{true: http.StatusNotFound, false: http.StatusOK}[word == unseen], planCode(planners); code != want {
				t.Errorf("control: only the planner wrote %s, and the plan answers HTTP %d, want %d", word, code, want)
			}

			edited := proposed(apiMoveGoing.GoingRunInputForTest{Words: "rename the ferry work", Line: "do"}, "Plain work", "edited")
			review := w.Review(t, edited, w.ReadPlan(t, edited), apitest.CommandTick{Row: 0, Tick: true, Values: map[string]string{"title": "Review " + word}})
			apitest.RequireCommandStatus(t, "approve under a title alice typed with "+word, review, http.StatusOK)
			w.ReadPlan(t, edited)
			w.PlannerCarriesOut(t, 0)
			if run := w.Reaches(t, edited, "done"); run.Plan == nil || run.Plan.Rows[0].State != "done" {
				t.Errorf("the made rename to the title alice typed reads plan %+v", run.Plan)
			}
			apitest.E4IssueTitle(t, w.Alice, issue, "", "Review "+word)
		})
	}
}

func TestAProjectThePlannerOnlyListedHoldsItsRunsToWhoSeesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lists bool
	}{{"control_the_planner_lists_no_projects", false}, {"the_planner_lists_the_projects", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
			plansChanges(t, w)
			planner := plannerOf(w.Server, ctx)
			planned := func(says, title, instance string) string {
				t.Helper()
				path, run, work := claimPlanned(t, w, planner, says, instance)
				if tc.lists {
					if projects, _, err := work.Projects(ctx); err != nil || !slices.ContainsFunc(projects, func(project string) bool { return strings.HasPrefix(project, "VAULT ") }) {
						t.Fatalf("control: the planner lists the projects %q, %v, without VAULT", projects, err)
					}
				}
				if _, found, err := work.Issue(ctx, issue); err != nil || !found {
					t.Fatalf("control: the planner reads %s: %t, %v", issue, found, err)
				}
				proposeFrom(t, planner, run, work, apitest.E4Rename(t, issue, title))
				return path
			}
			made := planned("rename the ferry work to Renamed ferry work", "Renamed ferry work", "made")
			apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, made, w.ReadPlan(t, made), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			w.PlannerCarriesOut(t, 0)
			if run := w.Reaches(t, made, "done"); run.Plan == nil || !run.Undoable {
				t.Fatalf("control: before the loss the made run shows its plan %t and its Undo %t", run.Plan != nil, run.Undoable)
			}
			waiting := planned("rename the ferry work to Third ferry work", "Third ferry work", "waiting")
			waits := w.ReadPlan(t, waiting)
			w.LeaveVault(t, private)
			if tc.lists {
				requireRunGoneTo(t, w.Alice, made, true, "after alice lost VAULT, which the planner listed, the made run", "VAULT")
				requireRunGoneTo(t, w.Alice, waiting, false, "after alice lost VAULT, which the planner listed, the waiting run", "VAULT")
				requireRunNotFoundWithout(t, "after alice lost VAULT, which the planner listed, her approval of the waiting plan",
					w.Review(t, waiting, waits, apitest.CommandTick{Row: 0, Tick: true}), "VAULT")
				return
			}
			if run := w.Reaches(t, made, "done"); run.Plan == nil || !run.Undoable {
				t.Errorf("after alice lost VAULT the made run shows its plan %t and its Undo %t", run.Plan != nil, run.Undoable)
			}
			res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, waiting+"/plan", nil, "")
			review := w.Review(t, waiting, waits, apitest.CommandTick{Row: 0, Tick: true})
			if res.Code != http.StatusOK || review.Code != http.StatusOK {
				t.Errorf("after alice lost VAULT the waiting plan reads HTTP %d %s and its approval answers HTTP %d %s", res.Code, res.Body, review.Code, review.Body)
			}
		})
	}
}

func TestAKeyInWhatARunReadTellsNoHiddenIssueFromAMissingOne(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	existing := unseenIssue(t, w)
	planner := plannerOf(w.Server, ctx)
	shown := func(title, reply string) bool {
		t.Helper()
		apitest.RequireCommandStatus(t, "alice titles her issue "+title, apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"title": title}, ""), http.StatusOK)
		path, run, work := claimPlanned(t, w, planner, "say the title", "title")
		if read, found, err := work.Issue(ctx, issue); err != nil || !found || read.Title != title {
			t.Fatalf("control: the planner reads %s as %+v: %t, %v", issue, read, found, err)
		}
		if err := work.Reply(ctx, reply); err != nil {
			t.Fatal(err)
		}
		endPlanned(t, planner, run, agentwire.StateDone)
		_, said := runTells(t, w, path, true)
		return strings.Contains(said, reply)
	}
	for _, key := range []string{existing, "MOAT-999"} {
		if !shown("Follows "+key, "Follows "+key) {
			t.Errorf("the reply that repeats alice's own title %q is withheld; want it shown whether an issue holds %s or not", "Follows "+key, key)
		}
		if shown("Follows nothing", "Follows "+key) {
			t.Errorf("control: the reply %q is shown, though the run read no %s", "Follows "+key, key)
		}
	}
}

func TestWhatAReaderLostSightOfStillHidesThePlanOrTheReply(t *testing.T) {
	t.Parallel()
	t.Run("a_create_in_the_lost_project", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
		private := w.VaultIssue(t)
		path, _ := w.Propose(t, "create an issue for the audit", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues",
			map[string]any{"project": "VAULT", "title": "Audit the gates"}))
		w.ReadPlan(t, path)
		w.LeaveVault(t, private)
		apitest.RequireCommandStatus(t, "read the plan that creates in VAULT after alice lost VAULT",
			apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""), http.StatusNotFound)
	})
	t.Run("a_hidden_key_the_planner_wrote", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
		path, _ := w.Propose(t, "rename the ferry work", apitest.E4Rename(t, issue, "Rename for "+private))
		w.ReadPlan(t, path)
		w.LeaveVault(t, private)
		apitest.RequireCommandStatus(t, "read the plan whose title names "+private+" after alice lost VAULT",
			apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""), http.StatusNotFound)
	})
	t.Run("an_event_whose_field_is_the_lost_project", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		private := w.VaultIssue(t)
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
		const field, prose = "Read the issues", "Read the VAULT issues"
		w.Tell(t, path, goingrun.Frame{Name: "call", Data: apitest.CommandJSON(t, map[string]string{"label": field, "project": "VAULT"})}, calledFrame(t, prose))
		w.Stop(t, path)
		if events := strings.Join(replayEvents(t, w.Alice, path, ""), "\n"); !strings.Contains(events, field) || !strings.Contains(events, prose) {
			t.Fatalf("control: before the loss the run replays %q, want %q and %q", events, field, prose)
		}
		w.LeaveVault(t, private)
		if events := strings.Join(replayEvents(t, w.Alice, path, ""), "\n"); strings.Contains(events, field) || !strings.Contains(events, prose) {
			t.Errorf("after alice lost VAULT the run replays %q; want %q, whose project field is VAULT, withheld and %q shown", events, field, prose)
		}
	})
	t.Run("a_read_of_the_lost_project", func(t *testing.T) {
		t.Parallel()
		ctx, w := t.Context(), testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
		private := w.VaultIssue(t)
		planner := plannerOf(w.Server, ctx)
		path, run, work := claimPlanned(t, w, planner, "count the open work", "reads")
		var answer any
		if found, err := work.read(ctx, "/api/v2/projects/VAULT/issues", nil, &answer); err != nil || !found {
			t.Fatalf("control: the planner reads the issues of VAULT: %t, %v", found, err)
		}
		const reply = "One issue is open."
		if err := work.Reply(ctx, reply); err != nil {
			t.Fatal(err)
		}
		endPlanned(t, planner, run, agentwire.StateDone)
		if _, said := runTells(t, w, path, true); !strings.Contains(said, reply) {
			t.Fatalf("control: before the loss the run tells %s, without %q", said, reply)
		}
		w.LeaveVault(t, private)
		requireRunGoneTo(t, w.Alice, path, true, "after alice lost VAULT, the run that read its issues", reply, "VAULT")
	})
}

func TestAProjectWordAfterALineBreakInWhatARunReadCountsAsRead(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	const comment = "See\nVAULT"
	apitest.RequireCommandStatus(t, "alice comments on her issue", apitest.DispatchRequest(t, w.Alice, http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]string{"body": comment}, ""), http.StatusCreated)
	planner := plannerOf(w.Server, ctx)
	path, run, work := claimPlanned(t, w, planner, "what does the ferry work say", "line-break")
	if said, err := work.Text(ctx, issue); err != nil || !strings.Contains(said, comment) {
		t.Fatalf("control: the planner reads the text of %s as %q, %v", issue, said, err)
	}
	const reply = "The ferry work points elsewhere."
	if err := work.Reply(ctx, reply); err != nil {
		t.Fatal(err)
	}
	endPlanned(t, planner, run, agentwire.StateDone)
	if _, said := runTells(t, w, path, true); !strings.Contains(said, reply) {
		t.Fatalf("control: before the loss the run tells %s, without %q", said, reply)
	}
	w.LeaveVault(t, private)
	requireRunGoneTo(t, w.Alice, path, true, "after alice lost VAULT, the run that read a comment of "+issue+" with VAULT after a line break", reply, "VAULT")
}
