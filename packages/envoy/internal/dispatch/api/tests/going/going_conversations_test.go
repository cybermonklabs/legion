//go:build testhooks

package going_test

import (
	"encoding/json"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCommandBarConversationsAnswerOnlyTheirPerson(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Dock timetable")
	id, client := w.ParkProposal(t, "Rename the dock timetable\nIt is published now.", apitest.E4Rename(t, issue, "Published timetable"))

	listed := testserver.ListGoingConversations(t, w.Alice, "")
	if listed.Total != 1 || len(listed.Items) != 1 {
		t.Fatalf("alice's conversations = %+v; want her one", listed)
	}
	waiting := listed.Items[0]
	if waiting.ID != id || waiting.Title != "Rename the dock timetable" || waiting.State != "waiting" || waiting.Latest != id ||
		waiting.TurnCount != 1 || waiting.Context == nil || waiting.Context.Project != apitest.CommandWitnessProject ||
		waiting.Plan == nil || waiting.Plan.Changes != 1 || waiting.Plan.Waiting != 1 || waiting.Plan.State != "waiting" ||
		!waiting.KeptUntil.Equal(waiting.At.Add(7*24*time.Hour)) {
		t.Fatalf("the waiting conversation = %+v", waiting)
	}
	read := testserver.ReadGoingConversation(t, w.Alice, id)
	if len(read.Turns) != 1 || read.Turns[0].Plan == nil || len(read.Turns[0].Plan.Rows) != 1 || read.Turns[0].Undoable ||
		read.Turns[0].Context == nil || read.Turns[0].Words != "Rename the dock timetable\nIt is published now." {
		t.Fatalf("the waiting conversation's turns = %+v", read.Turns)
	}

	if theirs := testserver.ListGoingConversations(t, w.Bob, ""); theirs.Total != 0 || len(theirs.Items) != 0 {
		t.Fatalf("bob lists alice's conversations: %+v", theirs)
	}
	apitest.RequireCommandStatus(t, "bob reads alice's conversation",
		apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.GoingConversations+"/"+id, nil, ""), http.StatusNotFound)

	plan := w.ReadPlan(t, apitest.CommandBarRuns+"/"+id)
	apitest.RequireCommandStatus(t, "approve", w.Review(t, apitest.CommandBarRuns+"/"+id, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, id, []int{0})
	read = testserver.ReadGoingConversation(t, w.Alice, id)
	if read.State != "done" || read.Plan == nil || read.Plan.State != "done" || !read.Turns[0].Undoable ||
		read.Turns[0].Plan.Rows[0].State != "done" || len(read.Turns[0].Steps) == 0 || len(read.Turns[0].Frames) == 0 {
		t.Fatalf("the done conversation = %+v", read)
	}
	for _, frame := range read.Turns[0].Frames {
		if !json.Valid(frame.Data) {
			t.Fatalf("frame %d is not JSON: %s", frame.Sequence, frame.Data)
		}
	}

	followed := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "Now close it", Continues: id}, "")
	apitest.RequireCommandStatus(t, "follow up", followed, http.StatusCreated)
	followUp := apitest.DecodeBody[struct{ ID string }](t, followed).ID
	other := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "What is open on the ferry?"}, "")
	apitest.RequireCommandStatus(t, "start another conversation", other, http.StatusCreated)
	second := apitest.DecodeBody[struct{ ID string }](t, other).ID
	if _, err := w.Db.Pool.Exec(t.Context(), `update going_runs set created_at = created_at - interval '1 minute' where id = $1`, second); err != nil {
		t.Fatal(err)
	}
	listed = testserver.ListGoingConversations(t, w.Alice, "")
	if listed.Total != 2 || listed.Items[0].ID != id || listed.Items[0].Latest != followUp || listed.Items[0].TurnCount != 2 ||
		listed.Items[0].State != "working" || listed.Items[1].ID != second {
		t.Fatalf("alice's conversations after a follow-up = %+v; want the followed one first, working", listed)
	}
	if paged := testserver.ListGoingConversations(t, w.Alice, "?limit=1&offset=1"); paged.Total != 2 || len(paged.Items) != 1 || paged.Items[0].ID != second {
		t.Fatalf("the second page = %+v", paged)
	}
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.GoingConversations+"/"+followUp, nil, "")
	apitest.RequireCommandStatus(t, "read a later run's ID as a conversation", res, http.StatusNotFound)
}

func TestACommandBarConversationAndItsUndoLastSevenDaysFromItsLastTurn(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Crew rota")
	id, client := w.ParkProposal(t, "Rename the crew rota", apitest.E4Rename(t, issue, "Summer rota"))
	plan := w.ReadPlan(t, apitest.CommandBarRuns+"/"+id)
	apitest.RequireCommandStatus(t, "approve", w.Review(t, apitest.CommandBarRuns+"/"+id, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, id, []int{0})
	age := func(created, finished string) {
		t.Helper()
		if _, err := w.Db.Pool.Exec(t.Context(), `update going_runs set created_at = now() - $2::interval,
			finished_at = now() - $3::interval where id = $1`, id, created, finished); err != nil {
			t.Fatal(err)
		}
	}

	age("8 days", "6 days")
	if listed := testserver.ListGoingConversations(t, w.Alice, ""); listed.Total != 1 {
		t.Fatalf("a conversation whose result was saved six days ago is not listed: %+v", listed)
	}
	if read := testserver.ReadGoingConversation(t, w.Alice, id); !read.Turns[0].Undoable {
		t.Fatalf("Undo is not offered six days after the last turn: %+v", read.Turns[0])
	}

	age("9 days", "7 days 1 minute")
	if listed := testserver.ListGoingConversations(t, w.Alice, ""); listed.Total != 0 || len(listed.Items) != 0 {
		t.Fatalf("an expired conversation is listed: %+v", listed)
	}
	apitest.RequireCommandStatus(t, "read an expired conversation",
		apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.GoingConversations+"/"+id, nil, ""), http.StatusNotFound)
	apitest.RequireCommandStatus(t, "undo an expired conversation", apitest.ReverseCommand(w.Alice, apitest.CommandBarRuns+"/"+id), http.StatusNotFound)
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Summer rota")
}

func TestAFollowUpKeepsTheEarlierTurnsWithTheirPlanAndTheirUndo(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour rota")
	first, client := w.ParkProposal(t, "Rename the harbour rota\nIt is the summer one now.",
		apitest.E4Rename(t, issue, "Summer harbour rota"))
	plan := w.ReadPlan(t, apitest.CommandBarRuns+"/"+first)
	apitest.RequireCommandStatus(t, "approve the first turn",
		w.Review(t, apitest.CommandBarRuns+"/"+first, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, first, []int{0})

	second, _ := w.ParkProposalOf(t, apiMoveGoing.GoingRunInputForTest{Words: "Now call it the autumn one", Continues: first,
		Context: &apiMoveGoing.GoingContextInputForTest{Path: "/issues/" + issue, Project: apitest.CommandWitnessProject}},
		apitest.E4Rename(t, issue, "Autumn harbour rota"))

	read := testserver.ReadGoingConversation(t, w.Alice, first)
	if read.ID != first || read.TurnCount != 2 || read.Latest != second || len(read.Turns) != 2 {
		t.Fatalf("the conversation after a follow-up = %+v with %d turns", apiMoveGoing.GoingConversationReadGoingConversationForTest(&read), len(read.Turns))
	}
	if read.Turns[0].ID != first || read.Turns[1].ID != second {
		t.Fatalf("the turns are %s then %s; want the oldest, %s, first", read.Turns[0].ID, read.Turns[1].ID, first)
	}
	earlier := read.Turns[0]
	if earlier.Words != "Rename the harbour rota\nIt is the summer one now." || earlier.State != "done" ||
		earlier.Plan == nil || len(earlier.Plan.Rows) != 1 || earlier.Plan.Rows[0].State != "done" || !earlier.Undoable {
		t.Fatalf("the earlier turn lost its words, its plan or its Undo: %+v", earlier)
	}
	if later := read.Turns[1]; later.Words != "Now call it the autumn one" || later.State != "waiting" ||
		later.Plan == nil || len(later.Plan.Rows) != 1 || later.Undoable {
		t.Fatalf("the follow-up turn = %+v", later)
	}
	if read.Title != "Rename the harbour rota" || read.LatestTitle != "Now call it the autumn one" {
		t.Fatalf("the conversation is named %q with the newest words %q", read.Title, read.LatestTitle)
	}

	apitest.RequireCommandStatus(t, "undo the earlier turn from History",
		apitest.ReverseCommand(w.Alice, apitest.CommandBarRuns+"/"+first), http.StatusOK)
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Harbour rota")
	undone := testserver.ReadGoingConversation(t, w.Alice, first)
	if len(undone.Turns) != 2 || undone.Turns[0].ID != first || undone.Turns[1].ID != second {
		t.Fatalf("Undo of the earlier turn lost a turn of its conversation: %+v", undone.Turns)
	}
	if undone.Turns[0].Undoable || undone.Turns[0].Plan == nil || len(undone.Turns[0].Plan.Rows) != 1 {
		t.Fatalf("the undone turn is offered Undo again, or lost its plan: %+v", undone.Turns[0])
	}
}

func TestASavedConversationLeavesOutWhatItsPersonLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	c := w.Converse(t, w.Bob)
	c.Ask(t, "harbour code east gate", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	saved := func() string {
		read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.GoingConversations+"/"+c.Last, nil, "")
		apitest.RequireCommandStatus(t, "read the conversation", read, http.StatusOK)
		return read.Body.String()
	}
	if kept := saved(); !strings.Contains(kept, apitest.HarbourCode) {
		t.Fatalf("the conversation holds no answer while bob may read what it was made from: %s", kept)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	if after := saved(); strings.Contains(after, apitest.HarbourCode) || strings.Contains(after, "VAULT") || !strings.Contains(after, core.GoingWordsHiddenForTest) {
		t.Errorf("after bob lost the project, the conversation reads %s; want the sentence that its words are hidden", after)
	}
}

func TestTheListOfConversationsHoldsAStoppedRunWithItsReason(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	run := testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "What is open on the ferry?"})
	stopped := apitest.DispatchRequest(t, w.Bob, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state", map[string]string{"state": "stopped"}, "")
	apitest.RequireCommandStatus(t, "stop the run", stopped, http.StatusOK)
	listed := testserver.ListGoingConversations(t, w.Bob, "")
	if len(listed.Items) != 1 || listed.Items[0].State != "stopped" || listed.Items[0].StopReason == nil || *listed.Items[0].StopReason == "" {
		t.Fatalf("bob's conversations = %+v; want his stopped one with its reason", listed.Items)
	}
}
