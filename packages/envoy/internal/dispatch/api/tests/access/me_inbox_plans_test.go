//go:build testhooks

package access_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiMoveInbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const meInboxPath = "/api/v2/me/inbox"

func readMeInbox(t *testing.T, handler http.Handler, query string) apiMoveInbox.MeInboxForTest {
	t.Helper()
	res := apitest.DispatchRequest(t, handler, http.MethodGet, meInboxPath+query, nil, "")
	apitest.RequireCommandStatus(t, "GET "+meInboxPath+query, res, http.StatusOK)
	return apitest.DecodeBody[apiMoveInbox.MeInboxForTest](t, res)
}

func inboxPlans(inbox apiMoveInbox.MeInboxForTest) []apiMoveInbox.MeInboxEntryForTest {
	var plans []apiMoveInbox.MeInboxEntryForTest
	for _, item := range inbox.Items {
		if item.Kind == "plan" || item.Plan != nil {
			plans = append(plans, item)
		}
	}
	return plans
}

func requireWaitingConversationsAreTheInboxPlans(t *testing.T, handler http.Handler, want int) []apiMoveGoing.GoingConversationForTest {
	t.Helper()
	inbox := readMeInbox(t, handler, "")
	plans := inboxPlans(inbox)
	listed := testserver.ListGoingConversations(t, handler, "?state=waiting")
	if len(plans) != want || inbox.Counts.PlansWaiting != want || listed.Total != want || len(listed.Items) != want {
		t.Fatalf("the Inbox holds %d plans (counts %d) and %d of %d waiting conversations are listed; want %d of each",
			len(plans), inbox.Counts.PlansWaiting, len(listed.Items), listed.Total, want)
	}
	byRun := map[string]apiMoveGoing.GoingConversationForTest{}
	for _, item := range listed.Items {
		if item.Plan == nil {
			t.Fatalf("the waiting conversation %+v has no plan", item)
		}
		byRun[item.Plan.Run] = item
	}
	for _, entry := range plans {
		shown := *entry.Plan
		item, found := byRun[shown.Run]
		at, err := time.Parse(time.RFC3339Nano, entry.At)
		if !found || err != nil || item.ID != shown.Conversation || item.Latest != shown.Run || item.State != "waiting" ||
			item.LatestTitle != shown.Title || !reflect.DeepEqual(item.LatestContext, shown.Context) ||
			item.Plan.Plan != shown.Plan || item.Plan.Version != shown.Version || item.Plan.State != "waiting" ||
			item.Plan.Changes != shown.Changes || item.Plan.Waiting != shown.Waiting || item.Plan.Issues != shown.Issues ||
			!item.Plan.At.Equal(at) {
			t.Fatalf("the Inbox plan %+v at %s is listed as %+v with plan %+v; want the same run, words, page, plan and time",
				shown, entry.At, item, item.Plan)
		}
	}
	return listed.Items
}

func TestTheWaitingConversationsAreTheInboxsPlansOneForOne(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	harbour := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour lights")
	another := func(title string) string {
		t.Helper()
		made := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues", map[string]string{"project": apitest.CommandWitnessProject, "title": title}, "")
		apitest.RequireCommandStatus(t, "create "+title, made, http.StatusCreated)
		return apitest.DecodeBody[struct{ Key string }](t, made).Key
	}
	ferry, quay := another("Ferry timetable"), another("Quay rota")
	first, _ := w.ParkProposal(t, "Rename the harbour lights", apitest.E4Rename(t, harbour, "Harbour beacons"))
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 1)
	turnedDown := w.ReadPlan(t, apitest.CommandBarRuns+"/"+first)
	rejected := apitest.DispatchRequest(t, w.Alice, http.MethodPut, apitest.CommandBarRuns+"/"+first+"/plan-review", apiMoveGoing.GoingReviewInputForTest{
		Decision: "reject", Plan: turnedDown.Number, Version: turnedDown.Version}, "")
	apitest.RequireCommandStatus(t, "turn the first plan down", rejected, http.StatusOK)
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 0)

	followUp, _ := w.ParkProposalOf(t, apiMoveGoing.GoingRunInputForTest{Words: "Then rename the ferry timetable\nIt is published now.", Continues: first,
		Context: &apiMoveGoing.GoingContextInputForTest{Path: "/issues/" + ferry, Project: apitest.CommandWitnessProject, Issue: ferry}},
		apitest.E4Rename(t, ferry, "Published timetable"), apitest.E4Rename(t, harbour, "Harbour beacons"))
	approved, _ := w.ParkProposal(t, "Rename the quay rota", apitest.E4Rename(t, quay, "Quay roster"))
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 2)
	apitest.RequireCommandStatus(t, "approve the quay plan", w.Review(t, apitest.CommandBarRuns+"/"+approved, w.ReadPlan(t, apitest.CommandBarRuns+"/"+approved),
		apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)

	listed := requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 1)
	if item := listed[0]; item.ID != first || item.Latest != followUp || item.TurnCount != 2 ||
		item.Title != "Rename the harbour lights" || item.LatestTitle != "Then rename the ferry timetable" ||
		item.Context == nil || item.Context.Issue != "" || item.LatestContext == nil || item.LatestContext.Issue != ferry ||
		item.Plan.Changes != 2 || item.Plan.Issues != 2 {
		t.Fatalf("the waiting conversation = %+v, plan %+v; want the first turn's title and page beside the follow-up's, "+
			"and the follow-up's plan of 2 changes on 2 issues", item, item.Plan)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.Bob, 0)
}

func TestACommandBarPlanThatWaitsIsInItsPersonsInboxAndAnApprovalHoursLaterResumesItsRunOnce(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	timetable := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Dock timetable")
	made := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues", map[string]string{"project": apitest.CommandWitnessProject, "title": "Crew rota"}, "")
	apitest.RequireCommandStatus(t, "create the crew rota", made, http.StatusCreated)
	rota := apitest.DecodeBody[struct{ Key string }](t, made).Key
	words := "Rename the dock timetable and the crew rota\nBoth are published now."
	id, client := w.ParkProposal(t, words, apitest.E4Rename(t, timetable, "Published timetable"), apitest.E4Rename(t, rota, "Published rota"))
	plan := w.ReadPlan(t, apitest.CommandBarRuns+"/"+id)

	inbox := readMeInbox(t, w.Alice, "")
	plans := inboxPlans(inbox)
	if len(plans) != 1 || plans[0].Kind != "plan" || plans[0].Type != "plan" || plans[0].Plan == nil {
		t.Fatalf("alice's Inbox holds %+v; want her one waiting plan", plans)
	}
	shown := *plans[0].Plan
	if shown.Run != id || shown.Conversation != id || shown.Title != "Rename the dock timetable and the crew rota" ||
		shown.Words != words || shown.Plan != plan.Number || shown.Version != plan.Version || shown.Changes != 2 ||
		shown.Waiting != 2 || shown.Issues != 2 || shown.Context == nil || shown.Context.Project != apitest.CommandWitnessProject {
		t.Fatalf("the Inbox plan = %+v; want run %s, plan %d version %s with 2 changes on 2 issues", shown, id, plan.Number, plan.Version)
	}
	if counts := inbox.Counts; counts.PlansWaiting != 1 || counts.ByType["plan"] != 1 ||
		counts.NeedsYou != counts.AsksWaiting+counts.ThreadsUnread+1 {
		t.Fatalf("alice's Inbox counts = %+v; want one waiting plan in needs_you", counts)
	}
	if only := readMeInbox(t, w.Alice, "?type=plan"); len(only.Items) != 1 || only.Items[0].Plan == nil || *only.Total != 1 {
		t.Fatalf("type=plan answers %+v; want the one plan", only)
	}
	if counted := readMeInbox(t, w.Alice, "?shape=counts"); counted.Counts.PlansWaiting != 1 || counted.Counts.NeedsYou != inbox.Counts.NeedsYou {
		t.Fatalf("shape=counts answers %+v; want the list's counts %+v", counted.Counts, inbox.Counts)
	}
	if unread := readMeInbox(t, w.Alice, "?state=unread"); len(inboxPlans(unread)) != 1 {
		t.Fatalf("state=unread leaves the waiting plan out: %+v", unread.Items)
	}
	if owned := readMeInbox(t, w.Alice, "?issue="+timetable); len(inboxPlans(owned)) != 0 {
		t.Fatalf("issue=%s keeps a plan, which has no owner: %+v", timetable, owned.Items)
	}
	theirs := readMeInbox(t, w.Bob, "")
	if len(inboxPlans(theirs)) != 0 || theirs.Counts.PlansWaiting != 0 {
		t.Fatalf("bob's Inbox holds alice's plan: %+v, counts %+v", theirs.Items, theirs.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 1)
	requireWaitingConversationsAreTheInboxPlans(t, w.Bob, 0)

	facts.Exec(t, w.Db.Pool, `update going_runs set created_at = created_at - interval '5 hours' where id = $1`, id)
	for _, statement := range []string{
		`update going_run_events set created_at = created_at - interval '5 hours' where run_id = $1`,
		`update going_run_steps set created_at = created_at - interval '5 hours' where run_id = $1`,
	} {
		if _, err := w.Db.Pool.Exec(t.Context(), statement, id); err != nil {
			t.Fatal(err)
		}
	}
	later := inboxPlans(readMeInbox(t, w.Alice, "?type=plan"))
	if len(later) != 1 {
		t.Fatalf("five hours later alice's Inbox holds %+v; want the plan", later)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 1)
	if at, err := time.Parse(time.RFC3339Nano, later[0].At); err != nil || time.Since(at) < 5*time.Hour || time.Since(at) > 6*time.Hour {
		t.Fatalf("the plan is ordered at %s (%v); want when it was proposed, five hours ago", later[0].At, err)
	}

	fromInbox := goingplan.Plan{Number: later[0].Plan.Plan, Version: later[0].Plan.Version}
	approved := w.Review(t, apitest.CommandBarRuns+"/"+id, fromInbox, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true})
	apitest.RequireCommandStatus(t, "approve from the Inbox five hours later", approved, http.StatusOK)
	if after := readMeInbox(t, w.Alice, ""); len(inboxPlans(after)) != 0 || after.Counts.PlansWaiting != 0 || after.Counts.ByType["plan"] != 0 {
		t.Fatalf("the approved plan stays in the Inbox: %+v, counts %+v", inboxPlans(after), after.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 0)
	again := w.Review(t, apitest.CommandBarRuns+"/"+id, fromInbox, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true})
	apitest.RequireCommandStatus(t, "approve the same plan again", again, http.StatusConflict)
	if code := apitest.DecodeBody[struct{ Code string }](t, again).Code; code != apicode.GoingPlanChanged.Name() {
		t.Fatalf("a second approval answers %s; want %s", code, apicode.GoingPlanChanged)
	}

	apitest.ApplyCommandRows(t, client, id, []int{0, 1})
	if claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "inbox-approval-witness"}); err != nil || claim.Run != nil {
		t.Fatalf("a second claim after the approval = %+v, %v; want none", claim.Run, err)
	}
	apitest.E4IssueTitle(t, w.Alice, timetable, "", "Published timetable")
	apitest.E4IssueTitle(t, w.Alice, rota, "", "Published rota")
	run := apitest.DecodeBody[goingrun.Run](t, apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.CommandBarRuns+"/"+id, nil, ""))
	if run.State != "done" || run.Used.WorkingMS > time.Hour.Milliseconds() {
		t.Fatalf("the resumed run = %+v; want it done with no charge for the five hours it waited", run)
	}
	if conversation := testserver.ReadGoingConversation(t, w.Alice, id); conversation.TurnCount != 1 || conversation.Latest != id {
		t.Fatalf("the approval started a new turn: %+v", apiMoveGoing.GoingConversationReadGoingConversationForTest(&conversation))
	}
}

func TestARejectedCommandBarPlanLeavesTheInboxAndStopsItsRun(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour lights")
	id, _ := w.ParkProposal(t, "Rename the harbour lights", apitest.E4Rename(t, issue, "Harbour beacons"))
	plans := inboxPlans(readMeInbox(t, w.Alice, "?type=plan"))
	if len(plans) != 1 {
		t.Fatalf("alice's Inbox holds %+v; want the waiting plan", plans)
	}
	rejected := apitest.DispatchRequest(t, w.Alice, http.MethodPut, apitest.CommandBarRuns+"/"+id+"/plan-review", apiMoveGoing.GoingReviewInputForTest{
		Decision: "reject", Plan: plans[0].Plan.Plan, Version: plans[0].Plan.Version}, "")
	apitest.RequireCommandStatus(t, "reject from the Inbox", rejected, http.StatusOK)
	after := readMeInbox(t, w.Alice, "")
	if len(inboxPlans(after)) != 0 || after.Counts.PlansWaiting != 0 {
		t.Fatalf("the rejected plan stays in the Inbox: %+v, counts %+v", inboxPlans(after), after.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 0)
	run := apitest.DecodeBody[goingrun.Run](t, apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.CommandBarRuns+"/"+id, nil, ""))
	if run.State != "stopped" {
		t.Fatalf("the rejected run = %+v; want it stopped", run)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Harbour lights")
}

func TestAnExpiredCommandBarPlanLeavesTheInbox(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Pier rota")
	id, _ := w.ParkProposal(t, "Rename the pier rota", apitest.E4Rename(t, issue, "Pier schedule"))
	facts.Exec(t, w.Db.Pool, `update going_runs set created_at = now() - interval '7 days 1 minute' where id = $1`, id)
	inbox := readMeInbox(t, w.Alice, "")
	if plans := inboxPlans(inbox); len(plans) != 0 || inbox.Counts.PlansWaiting != 0 ||
		slices.ContainsFunc(inbox.Items, func(item apiMoveInbox.MeInboxEntryForTest) bool { return item.Type == "plan" }) {
		t.Fatalf("a plan kept past its conversation's seven days is in the Inbox: %+v, counts %+v", plans, inbox.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 0)
}

func TestAStoppedCommandBarRunTakesItsPlanOutOfTheInbox(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Slipway rota")
	id, _ := w.ParkProposal(t, "Rename the slipway rota", apitest.E4Rename(t, issue, "Slipway schedule"))
	if plans := inboxPlans(readMeInbox(t, w.Alice, "?type=plan")); len(plans) != 1 {
		t.Fatalf("alice's Inbox holds %+v; want the waiting plan", plans)
	}
	stopped := apitest.DispatchRequest(t, w.Alice, http.MethodPut, apitest.CommandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "")
	apitest.RequireCommandStatus(t, "stop the waiting run", stopped, http.StatusOK)
	after := readMeInbox(t, w.Alice, "")
	if len(inboxPlans(after)) != 0 || after.Counts.PlansWaiting != 0 {
		t.Fatalf("the plan of a stopped run stays in the Inbox: %+v, counts %+v", inboxPlans(after), after.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.Alice, 0)
}

// TestAnInboxPlanMadeFromWhatItsPersonLostIsInNoCount: a waiting plan whose words come from an
// issue its person may no longer read leaves the Inbox, and every count of the Inbox leaves it with
// the entry, whatever the read narrows: plans_waiting, needs_you and by_type count the plans the
// Inbox shows, in the list, in a list of other types and in shape=counts. The run itself stays the
// person's, so only the read of its plan refuses it. The control is the same reads before the
// person lost the issue, which count the plan.
func TestAnInboxPlanMadeFromWhatItsPersonLostIsInNoCount(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	apitest.SeedExec(t, w.Db, "title the private issue", `update issues set title = 'Unannounced moon launch' where key = $1`, private)
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+private, nil, "")
	apitest.RequireCommandStatus(t, "alice reads "+private, read, http.StatusOK)
	run, _ := w.ParkProposal(t, "rename it", apitest.E4Rename(t, issue, "Ferry work after the Unannounced moon launch"))
	w.ReadThrough(t, run, read.Body.String())
	plan := apitest.CommandBarRuns + "/" + run + "/plan"
	requireCounts := func(t *testing.T, when string, plans int) {
		t.Helper()
		listed := readMeInbox(t, w.Alice, "")
		if len(inboxPlans(listed)) != plans || listed.Total == nil || *listed.Total != len(listed.Items) {
			t.Fatalf("%s alice's Inbox lists %d plans among %d items, total %v; want %d plans and the total of the items",
				when, len(inboxPlans(listed)), len(listed.Items), listed.Total, plans)
		}
		for _, query := range []string{"", "?type=question", "?shape=counts"} {
			counts := readMeInbox(t, w.Alice, query).Counts
			if counts.PlansWaiting != plans || counts.ByType["plan"] != plans || counts.NeedsYou != counts.AsksWaiting+counts.ThreadsUnread+plans {
				t.Fatalf("%s alice's Inbox%s counts %+v; want %d waiting plans in plans_waiting, by_type and needs_you", when, query, counts, plans)
			}
		}
	}
	apitest.RequireCommandStatus(t, "control: alice reads the plan", apitest.DispatchRequest(t, w.Alice, http.MethodGet, plan, nil, ""), http.StatusOK)
	requireCounts(t, "while alice reads "+private, 1)
	w.LeaveVault(t, private)
	apitest.RequireCommandStatus(t, "alice no longer reads the plan", apitest.DispatchRequest(t, w.Alice, http.MethodGet, plan, nil, ""), http.StatusNotFound)
	apitest.RequireCommandStatus(t, "alice still reads the run", apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, ""), http.StatusOK)
	requireCounts(t, "once alice may not read "+private, 0)
}

// TestTheInboxLeavesOutOnlyThePlanWhoseReadFails: where the read of one waiting plan's change fails,
// the Inbox, its counts and the list of waiting conversations leave that plan out and serve the
// other plan. The control is the same reads while the read answers, which show both plans.
func TestTheInboxLeavesOutOnlyThePlanWhoseReadFails(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(map[bool]string{false: "the read answers", true: "the read fails"}[fails], func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Old words."}, "")
			apitest.RequireCommandStatus(t, "post the comment", posted, http.StatusCreated)
			comment := "/api/v2/comments/" + apitest.DecodeBody[struct{ ID string }](t, posted).ID
			w.ParkProposal(t, "Edit the comment", apitest.CommandCall(t, http.MethodPut, comment+"/body", map[string]any{"body": "New words."}))
			rename, _ := w.ParkProposal(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, "Published timetable"))
			failing, refused := new(atomic.Bool), new(atomic.Int32)
			reads := *api.ServerAgentReadsForTest(w.Server)
			*api.ServerAgentReadsForTest(w.Server) = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				if failing.Load() && strings.HasPrefix(r.URL.Path, comment) {
					refused.Add(1)
					core.WriteErrorForTest(out, r, apicode.DatabaseUnavailable, "the comment read is away")
					return
				}
				reads.ServeHTTP(out, r)
			})
			failing.Store(fails)
			want := map[bool]int{false: 2, true: 1}[fails]
			listed := readMeInbox(t, w.Alice, "")
			if fails && refused.Load() == 0 {
				t.Fatalf("UNKNOWN: no read of %s was refused, so the test reached no failing read", comment)
			}
			plans := inboxPlans(listed)
			if len(plans) != want || fails && plans[0].Plan.Run != rename {
				t.Fatalf("alice's Inbox lists %d plans %+v; want %d, and the rename where the comment read fails", len(plans), plans, want)
			}
			for _, query := range []string{"", "?shape=counts"} {
				if counts := readMeInbox(t, w.Alice, query).Counts; counts.PlansWaiting != want || counts.ByType["plan"] != want ||
					counts.NeedsYou != counts.AsksWaiting+counts.ThreadsUnread+want {
					t.Fatalf("alice's Inbox%s counts %+v; want %d waiting plans in plans_waiting, by_type and needs_you", query, counts, want)
				}
			}
			shown := 0
			for _, item := range testserver.ListGoingConversations(t, w.Alice, "?state=waiting").Items {
				if item.Plan != nil {
					shown++
				}
			}
			if shown != want {
				t.Fatalf("the waiting conversations show %d plans, want %d", shown, want)
			}
		})
	}
}
