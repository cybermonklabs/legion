//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

const earlierPlanWords = "this plan was made before an update of Dispatch, so it cannot be approved now"

func parkEarlierPlan(t *testing.T, w testserver.CommandWitness, issue, before, title string) string {
	t.Helper()
	id, _ := w.ParkProposal(t, "Rename the harbour lights", apitest.E4Rename(t, issue, title))
	change, err := json.Marshal(map[string]any{"tool": "dispatch_issue_update", "class": "field",
		"arguments": map[string]any{"issue": issue, "title": title}})
	if err != nil {
		t.Fatal(err)
	}
	shown, err := json.Marshal(map[string]any{"item": issue, "issue": issue, "fields": []string{"title"},
		"before": map[string]any{"title": before}, "after": map[string]any{"title": title}})
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, w.Db, "store the row as an earlier server stored it", `update going_plan_rows
		set change = $2::json, shown = $3::json, needs = '{}', review = null where run_id = $1::uuid and row = 0`, id, string(change), string(shown))
	return id
}

func requireEarlierRow(t *testing.T, read string, plan *goingplan.Plan, issue, title string) {
	t.Helper()
	if plan == nil || plan.State != "waiting" || len(plan.Rows) != 1 {
		t.Fatalf("%s gives the plan %+v; want the earlier server's plan, waiting, with its one row", read, plan)
	}
	row := plan.Rows[0]
	var after struct{ Title string }
	if row.Tool != "dispatch_issue_update" || row.Class != "field" || row.State != "waiting" || row.Item != issue || row.Issue != issue ||
		!slices.Equal(row.Fields, []string{"title"}) || json.Unmarshal(row.After, &after) != nil || after.Title != title {
		t.Fatalf("%s gives the row %+v; want the rename of %s to %q as it was stored", read, row, issue, title)
	}
}

// TestAPlanThatAnEarlierServerStoredIsReadThroughTheConversationTheRunAndTheInbox reads a waiting
// plan whose row is in the form a server stored before this update, through each read that shows a
// plan to its person: the plan reads as it was stored, and it waits in the Inbox.
func TestAPlanThatAnEarlierServerStoredIsReadThroughTheConversationTheRunAndTheInbox(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour lights")
	id := parkEarlierPlan(t, w, issue, "Harbour lights", "Harbour beacons")
	path := apitest.CommandBarRuns + "/" + id

	read := w.ReadPlan(t, path)
	requireEarlierRow(t, "the plan of the run", &read, issue, "Harbour beacons")
	run := w.Reaches(t, path, "waiting")
	requireEarlierRow(t, "the run", run.Plan, issue, "Harbour beacons")
	conversation := testserver.ReadGoingConversation(t, w.Alice, id)
	if len(conversation.Turns) != 1 || conversation.Turns[0].ID != id {
		t.Fatalf("the conversation has the turns %+v; want the one run %s", conversation.Turns, id)
	}
	requireEarlierRow(t, "the conversation", conversation.Turns[0].Plan, issue, "Harbour beacons")

	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, meInboxPath, nil, "")
	apitest.RequireCommandStatus(t, "read the Inbox", res, http.StatusOK)
	var inbox struct {
		Items []struct {
			Kind string
			Plan *struct {
				Run     string
				Plan    int
				Version string
				Changes int
				Waiting int
			}
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &inbox); err != nil {
		t.Fatal(err)
	}
	found := slices.ContainsFunc(inbox.Items, func(item struct {
		Kind string
		Plan *struct {
			Run     string
			Plan    int
			Version string
			Changes int
			Waiting int
		}
	}) bool {
		return item.Kind == "plan" && item.Plan != nil && item.Plan.Run == id && item.Plan.Plan == run.Plan.Number &&
			item.Plan.Version == run.Plan.Version && item.Plan.Changes == 1 && item.Plan.Waiting == 1
	})
	if !found {
		t.Fatalf("alice's Inbox holds %s; want the earlier server's plan of run %s, one change that waits", res.Body, id)
	}
}

// TestApprovingAPlanThatAnEarlierServerStoredIsRefusedInWords approves a waiting plan whose row is
// in the form a server stored before this update: the approval is refused with words that say why
// and what to do, nothing is written, and the plan can still be discarded.
func TestApprovingAPlanThatAnEarlierServerStoredIsRefusedInWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour lights")
	id := parkEarlierPlan(t, w, issue, "Harbour lights", "Harbour beacons")
	path := apitest.CommandBarRuns + "/" + id
	plan := w.ReadPlan(t, path)

	res := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, res)
	if res.Code != http.StatusConflict || refusal.Code != "GOING_PLAN_FROM_EARLIER" || !strings.Contains(refusal.Error, earlierPlanWords) ||
		!strings.Contains(refusal.Error, "discard it") {
		t.Fatalf("approve the earlier server's plan: %d %s; want 409 GOING_PLAN_FROM_EARLIER saying %q and to discard it", res.Code, res.Body, earlierPlanWords)
	}
	kept := w.ReadPlan(t, path)
	requireEarlierRow(t, "the plan after the refused approval", &kept, issue, "Harbour beacons")
	if title := w.IssueTitle(t, issue); title != "Harbour lights" {
		t.Fatalf("the refused approval renamed %s to %q", issue, title)
	}

	discarded := apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review", apiMoveGoing.GoingReviewInputForTest{
		Decision: "reject", Plan: plan.Number, Version: plan.Version}, "")
	apitest.RequireCommandStatus(t, "discard the earlier server's plan", discarded, http.StatusOK)
	if state := apitest.DecodeBody[goingplan.Plan](t, discarded).State; state != "rejected" {
		t.Fatalf("the discarded plan is %s; want rejected", state)
	}
	if title := w.IssueTitle(t, issue); title != "Harbour lights" {
		t.Fatalf("the discard renamed %s to %q", issue, title)
	}
}

// TestASavedRowThatNamesAWriteNoBuildKnowsIsRefusedAsAnEarlierServersPlan approves a waiting plan
// whose saved row names a write that no build of Dispatch knows: the approval is refused before the
// row runs as the approval of an earlier server's plan is, and the plan still waits.
func TestASavedRowThatNamesAWriteNoBuildKnowsIsRefusedAsAnEarlierServersPlan(t *testing.T) {
	t.Parallel()
	const unknown = "dispatch_a_write_no_build_of_dispatch_knows"
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
	api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles(`{"issues":[{"title":"Test the navigation beacon"}]}`)
	testserver.RunPlanner(t, w.Server)
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test like " + issue + " for " + apitest.CommandWitnessProject, Line: "do"})
	w.Reaches(t, path, "waiting")
	plan := w.ReadPlan(t, path)
	apitest.SeedExec(t, w.Db, "name a write no build knows in the saved plan", `update going_plan_rows set change = jsonb_set(change::jsonb, '{tool}', to_jsonb($2::text))::json
		where run_id = $1::uuid and plan = $3 and row = 0`, apitest.RunIDOf(path), unknown, plan.Number)
	res := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, res); res.Code != http.StatusConflict || refusal.Code != "GOING_PLAN_FROM_EARLIER" ||
		!strings.Contains(refusal.Error, earlierPlanWords) {
		t.Fatalf("approve a saved row that names %s: %d %s; want 409 GOING_PLAN_FROM_EARLIER", unknown, res.Code, res.Body)
	}
	if state := w.Reaches(t, path, "waiting").State; state != "waiting" {
		t.Fatalf("the run whose saved row names %s is %s; want its plan still waiting", unknown, state)
	}
	if created := testserver.RunCount(t, w, `select count(*) from issues where title = 'Test the navigation beacon'`); created != 0 {
		t.Fatalf("the refused row made %d issues", created)
	}
}
