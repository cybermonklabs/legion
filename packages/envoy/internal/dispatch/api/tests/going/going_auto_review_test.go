//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAutoReviewWritesOnlyTheChangesTheWordsAskFor: in Auto-review a plan's field, claim and plain
// create rows that the judgment answers yes to are written with no wait; a row the judgment
// answers no, unsure or nothing to, a row on an issue an agent session holds or would be told of,
// and a row that needs a waiting row wait for the person, with their reasons.
// The judgment is never asked about a row that waits for its kind or its agent session. After the
// passed rows are written the plan still waits, and the person approves the rest as in Ask.
func TestAutoReviewWritesOnlyTheChangesTheWordsAskFor(t *testing.T) {
	t.Parallel()
	w, judge := testserver.NewAutoReviewWitness(t, map[string]string{
		"row_0": "yes", "row_1": "no", "row_2": "unsure", "row_4": "yes", "row_5": "yes", "row_6": "yes",
		"row_7": "yes", "row_8": "yes",
	})
	w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
	names := []string{"Paint the stern", "Service the bow thruster", "Inspect the gangway", "Replace the fenders",
		"Calibrate the radar", "Order new life rings", "Rewire the deck lights", "Clean the bilge", "Survey the hull", "Tune the engines"}
	keys := make([]string, len(names))
	keys[0] = testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, names[0])
	for i := 1; i < len(keys); i++ {
		keys[i] = w.FileIssue(t, names[i])
	}
	apitest.SeedExec(t, w.Db, "route an issue to a role", `update issues set route = 'role:sre' where key = $1`, keys[7])
	apitest.SeedExec(t, w.Db, "let a session claim an issue", `update issues set claimed_by = '{"kind":"session","id":"s-held"}'::jsonb,
		claimed_at = now() where key = $1`, keys[8])
	r := w.ProposeReviewed(t, "rename A, claim E, file a plain issue",
		apitest.AutoReviewRename(t, keys[0], "Renamed "+names[0]),
		apitest.AutoReviewRename(t, keys[1], "Renamed "+names[1]),
		apitest.AutoReviewRename(t, keys[2], "Renamed "+names[2]),
		apitest.AutoReviewRename(t, keys[3], "Renamed "+names[3]),
		apitest.CommandCall(t, http.MethodPut, "/api/v2/issues/"+keys[4]+"/claim", map[string]any{}),
		apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{"project": apitest.CommandWitnessProject, "title": "A plain new ferry issue"}),
		apitest.AutoReviewRename(t, keys[7], "Renamed "+names[7]),
		apitest.AutoReviewRename(t, keys[8], "Renamed "+names[8]),
		apitest.AutoReviewRename(t, keys[9], "Renamed "+names[9], 1),
	)
	if got, want := judge.Questions(), []string{"row_0", "row_1", "row_2", "row_3", "row_4", "row_5", "row_8"}; !slices.Equal(got, want) {
		t.Fatalf("the judgment was asked about %v, want %v", got, want)
	}
	if got, want := r.Released(), []int{0, 4, 5}; !slices.Equal(got, want) {
		t.Fatalf("the plan answer releases rows %v to be written, want %v", got, want)
	}
	plan := w.ReadPlan(t, r.Path)
	needsRow := 1
	want := []goingplan.RowReview{
		{Outcome: goingplan.ReviewPassed, Reason: apiMoveGoing.ReviewAskedForTest},
		{Outcome: goingplan.ReviewWaits, Reason: apiMoveGoing.ReviewNotAskedForTest},
		{Outcome: goingplan.ReviewWaits, Reason: apiMoveGoing.ReviewUnsureForTest},
		{Outcome: goingplan.ReviewWaits, Reason: apiMoveGoing.ReviewUnsureForTest},
		{Outcome: goingplan.ReviewPassed, Reason: apiMoveGoing.ReviewAskedForTest},
		{Outcome: goingplan.ReviewPassed, Reason: apiMoveGoing.ReviewAskedForTest},
		{Outcome: goingplan.ReviewWaits, Reason: apiMoveGoing.ReviewAgentSessionForTest},
		{Outcome: goingplan.ReviewWaits, Reason: apiMoveGoing.ReviewAgentSessionForTest},
		{Outcome: goingplan.ReviewWaits, Reason: apiMoveGoing.ReviewNeedsForTest, NeedsRow: &needsRow},
	}
	for i, row := range plan.Rows {
		got := apitest.ReviewOf(t, row)
		if got.Outcome != want[i].Outcome || got.Reason != want[i].Reason || (got.NeedsRow == nil) != (want[i].NeedsRow == nil) ||
			got.NeedsRow != nil && *got.NeedsRow != *want[i].NeedsRow {
			t.Fatalf("change %d review = %+v, want %+v", i+1, got, want[i])
		}
	}
	var approver string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(approver_kind, '') from going_plans where run_id = $1::uuid`, r.Request.Run).Scan(&approver); err != nil || approver != apiMoveGoing.GoingApproverAutoReviewForTest {
		t.Fatalf("the plan's approver is %q (%v), want %s", approver, err, apiMoveGoing.GoingApproverAutoReviewForTest)
	}

	for i := range r.Answer.Run {
		if err := r.Write(t, i); err != nil {
			t.Fatalf("write passed row %d: %v", r.Answer.Run[i].Row, err)
		}
	}
	if got := w.IssueTitle(t, keys[0]); got != "Renamed "+names[0] {
		t.Fatalf("the passed rename left %q", got)
	}
	var claimed, filed bool
	if err := w.Db.Pool.QueryRow(t.Context(), `select (select claimed_by is not null from issues where key = $1),
		exists (select from issues where title = 'A plain new ferry issue')`, keys[4]).Scan(&claimed, &filed); err != nil || !claimed || !filed {
		t.Fatalf("the passed claim and create wrote claimed=%v filed=%v (%v)", claimed, filed, err)
	}
	for _, i := range []int{1, 2, 3, 7, 8, 9} {
		if got := w.IssueTitle(t, keys[i]); got != names[i] {
			t.Fatalf("a waiting rename changed %s to %q", keys[i], got)
		}
	}
	plan = w.ReadPlan(t, r.Path)
	if plan.State != "waiting" {
		t.Fatalf("after its passed rows were written the plan is %s, want waiting", plan.State)
	}
	for i, row := range plan.Rows {
		wantState := "waiting"
		if row.Review.Outcome == goingplan.ReviewPassed {
			wantState = "done"
		}
		if row.State != wantState {
			t.Fatalf("change %d is %s, want %s", i+1, row.State, wantState)
		}
	}
	if err := r.Client.End(t.Context(), agentwire.EndRequest{Run: r.Request.Run, LeaseToken: r.Request.LeaseToken, State: agentwire.StateWaiting}); err != nil {
		t.Fatalf("park the run on its waiting plan: %v", err)
	}
	apitest.RequireCommandStatus(t, "approve the rest", w.Review(t, r.Path, plan, apitest.CommandTick{Row: 1, Tick: true}, apitest.CommandTick{Row: 8, Tick: true}), http.StatusOK)
	plan = w.ReadPlan(t, r.Path)
	for i, wantState := range []string{"done", "approved", "skipped", "skipped", "done", "done", "skipped", "skipped", "approved"} {
		if plan.Rows[i].State != wantState {
			t.Fatalf("after the person's review change %d is %s, want %s", i+1, plan.Rows[i].State, wantState)
		}
	}
}

// TestAMixedAutoReviewPlanWaitsForThePersonAfterItsAgentDied: where the agent died before it wrote
// the rows Auto-review passed, the agent that claims the run again writes them, and the run waits
// for the person with the rest of its plan, which the person then approves.
func TestAMixedAutoReviewPlanWaitsForThePersonAfterItsAgentDied(t *testing.T) {
	t.Parallel()
	w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes", "row_1": "no"})
	w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
	stern := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Paint the stern")
	thruster := w.FileIssue(t, "Service the bow thruster")
	r := w.ProposeReviewed(t, "rename the stern and the thruster",
		apitest.AutoReviewRename(t, stern, "Painted stern"), apitest.AutoReviewRename(t, thruster, "Serviced thruster"))
	if got := r.Released(); !slices.Equal(got, []int{0}) || !r.Answer.RowsWait {
		t.Fatalf("the plan answer releases rows %v with rows_wait %t, want [0] and true", got, r.Answer.RowsWait)
	}
	w.ExpireLease(t, r.Request.Run)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	if got := w.IssueTitle(t, stern); got != "Painted stern" {
		t.Fatalf("the agent that claimed the run again left the passed rename as %q", got)
	}
	plan := w.ReadPlan(t, r.Path)
	var state string
	if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, r.Request.Run).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != agentwire.StateWaiting || plan.State != "waiting" || plan.Rows[0].State != "done" || plan.Rows[1].State != "waiting" {
		t.Fatalf("after the agent died the run is %s, its plan %s and its rows %s and %s; want waiting, waiting, done and waiting",
			state, plan.State, plan.Rows[0].State, plan.Rows[1].State)
	}
	apitest.RequireCommandStatus(t, "approve the rest", w.Review(t, r.Path, plan, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	if got := w.ReadPlan(t, r.Path).Rows[1].State; got != "approved" {
		t.Fatalf("after the person's approval the rest is %s, want approved", got)
	}
}

// TestAutoReviewPutsARowBackWhenAnAgentSessionWouldBeToldBeforeItsWrite: a row Auto-review passed
// is checked again inside its write. Where its issue was routed to a role between the judgment and
// the write, nothing is written, the row waits for the person with the reason agent_session, and
// the worker is told the row waits.
func TestAutoReviewPutsARowBackWhenAnAgentSessionWouldBeToldBeforeItsWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, issue string) agentwire.PlanChange
		check  func(t *testing.T, w testserver.CommandWitness, issue string) bool
	}{
		{"a rename", func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.AutoReviewRename(t, issue, "Renamed too late")
		},
			func(t *testing.T, w testserver.CommandWitness, issue string) bool {
				return w.IssueTitle(t, issue) == "Renamed too late"
			}},
		{"a claim", func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{})
		}, func(t *testing.T, w testserver.CommandWitness, issue string) bool {
			var claimed bool
			if err := w.Db.Pool.QueryRow(t.Context(), `select claimed_by is not null from issues where key = $1`, issue).Scan(&claimed); err != nil {
				t.Fatal(err)
			}
			return claimed
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			r := w.ProposeReviewed(t, "change "+issue, tc.change(t, issue))
			if got := r.Released(); !slices.Equal(got, []int{0}) {
				t.Fatalf("the plan answer releases %v, want the passed row", got)
			}
			apitest.SeedExec(t, w.Db, "route the issue to a role", `update issues set route = 'role:sre' where key = $1`, issue)
			apitest.RequireAgentCode(t, r.Write(t, 0), apicode.AgentRowWaits.FrameName())
			if tc.check(t, w, issue) {
				t.Fatalf("the %s was written after its issue was routed to a role", tc.name)
			}
			plan := w.ReadPlan(t, r.Path)
			if review := apitest.ReviewOf(t, plan.Rows[0]); plan.State != "waiting" || plan.Rows[0].State != "waiting" ||
				review.Outcome != goingplan.ReviewWaits || review.Reason != apiMoveGoing.ReviewAgentSessionForTest {
				t.Fatalf("plan %s, row %s, review %+v; want both waiting for agent_session", plan.State, plan.Rows[0].State, review)
			}
		})
	}
}

// TestAutoReviewWaitsForAChangeASessionWouldHear: a row whose write would tell an agent session
// waits for the person, also where no route, claim or recipient names the session. A close of an
// issue resolves its open asks, and a session that follows one of them hears it; a session that
// subscribed to an issue's topic hears every change of it, which only the listener knows. A rename
// of an issue nobody listens to passes once the listener was asked about the subjects it is sent on.
func TestAutoReviewWaitsForAChangeASessionWouldHear(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		change   func(t *testing.T, w testserver.CommandWitness, listener *apitest.AutoReviewListener, issue string) agentwire.PlanChange
		want     string
		listened bool
	}{
		{"a close of an issue whose ask a session follows", func(t *testing.T, w testserver.CommandWitness, _ *apitest.AutoReviewListener, issue string) agentwire.PlanChange {
			res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
				map[string]any{"question": "Which paint?", "options": []map[string]string{{"label": "Blue"}, {"label": "Green"}}}, "")
			apitest.RequireCommandStatus(t, "open an ask", res, http.StatusCreated)
			ask := apitest.DecodeBody[struct{ ID string }](t, res).ID
			apitest.SeedExec(t, w.Db, "a session follows the ask", `insert into ask_followers (ask_id, session_id) values ($1::uuid, 's-paint')`, ask)
			return apitest.GoingClose(t, issue)
		}, apiMoveGoing.ReviewAgentSessionForTest, false},
		{"a rename of an issue a session subscribed to", func(t *testing.T, _ testserver.CommandWitness, listener *apitest.AutoReviewListener, issue string) agentwire.PlanChange {
			listener.Watch(issue, "s-watcher")
			return apitest.AutoReviewRename(t, issue, "Renamed while watched")
		}, apiMoveGoing.ReviewAgentSessionForTest, true},
		{"a rename of an issue nobody listens to", func(t *testing.T, _ testserver.CommandWitness, _ *apitest.AutoReviewListener, issue string) agentwire.PlanChange {
			return apitest.AutoReviewRename(t, issue, "Renamed unheard")
		}, apiMoveGoing.ReviewAskedForTest, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, judge := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			r := w.ProposeReviewed(t, "change "+issue, tc.change(t, w, judge.Listener, issue))
			if review := apitest.ReviewOf(t, w.ReadPlan(t, r.Path).Rows[0]); review.Reason != tc.want {
				t.Fatalf("the change's review is %+v, want %s", review, tc.want)
			}
			if tc.listened && !slices.ContainsFunc(judge.Listener.Asked(), func(subject string) bool { return strings.Contains(subject, "."+issue+".") }) {
				t.Fatalf("the listener was asked about %v, none a subject of %s", judge.Listener.Asked(), issue)
			}
		})
	}
}

// TestAutoReviewPutsARowBackWhenAnEventItsWriteStoredWouldBeHeard: inside the write of a row
// Auto-review passed, the events the write stored are checked before it commits. Where, after the
// plan, a session subscribed to the issue, or an ask was opened on it that a session follows and
// the close resolves, nothing is written and the row waits for the person with the reason
// agent_session. A close of an issue another issue waits on still passes, since the notice the
// other issue gets is quiet, which no subscribed session hears.
func TestAutoReviewPutsARowBackWhenAnEventItsWriteStoredWouldBeHeard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		change  func(t *testing.T, issue string) agentwire.PlanChange
		after   func(t *testing.T, w testserver.CommandWitness, listener *apitest.AutoReviewListener, issue string)
		written func(t *testing.T, w testserver.CommandWitness, issue string) bool
		waits   bool
	}{
		{"a rename of an issue a session subscribed to after the plan", func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.AutoReviewRename(t, issue, "Renamed while watched")
		}, func(t *testing.T, _ testserver.CommandWitness, listener *apitest.AutoReviewListener, issue string) {
			listener.Watch(issue, "s-late-watcher")
		}, func(t *testing.T, w testserver.CommandWitness, issue string) bool {
			return w.IssueTitle(t, issue) == "Renamed while watched"
		}, true},
		{"a close of an issue whose ask a session followed after the plan", func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.GoingClose(t, issue)
		}, func(t *testing.T, w testserver.CommandWitness, _ *apitest.AutoReviewListener, issue string) {
			res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
				map[string]any{"question": "Which paint?", "options": []map[string]string{{"label": "Blue"}, {"label": "Green"}}}, "")
			apitest.RequireCommandStatus(t, "open an ask", res, http.StatusCreated)
			apitest.SeedExec(t, w.Db, "a session follows the ask", `insert into ask_followers (ask_id, session_id) values ($1::uuid, 's-paint')`,
				apitest.DecodeBody[struct{ ID string }](t, res).ID)
		}, testserver.AutoReviewClosed, true},
		{"a close of an issue a subscribed issue waits on", func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.GoingClose(t, issue)
		}, func(t *testing.T, w testserver.CommandWitness, listener *apitest.AutoReviewListener, issue string) {
			created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues", map[string]string{"project": apitest.CommandWitnessProject, "title": "Install the winch"}, "alice")
			apitest.RequireCommandStatus(t, "create the waiting issue", created, http.StatusCreated)
			waiting := apitest.DecodeBody[struct{ Key string }](t, created).Key
			apitest.SeedExec(t, w.Db, "an issue waits on the closed one", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiting, issue)
			listener.Watch(waiting, "s-installer")
		}, testserver.AutoReviewClosed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, judge := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Deliver the winch")
			r := w.ProposeReviewed(t, "change "+issue, tc.change(t, issue))
			if got := r.Released(); !slices.Equal(got, []int{0}) {
				t.Fatalf("the plan answer releases %v, want the passed row", got)
			}
			tc.after(t, w, judge.Listener, issue)
			if !tc.waits {
				if err := r.Write(t, 0); err != nil || !tc.written(t, w, issue) {
					t.Fatalf("the %s was not written (%v)", tc.name, err)
				}
				return
			}
			apitest.RequireAgentCode(t, r.Write(t, 0), apicode.AgentRowWaits.FrameName())
			if tc.written(t, w, issue) {
				t.Fatalf("the %s was written though a session would hear it", tc.name)
			}
			plan := w.ReadPlan(t, r.Path)
			if review := apitest.ReviewOf(t, plan.Rows[0]); plan.State != "waiting" || review.Outcome != goingplan.ReviewWaits || review.Reason != apiMoveGoing.ReviewAgentSessionForTest {
				t.Fatalf("plan %s, review %+v; want it waiting for agent_session", plan.State, review)
			}
		})
	}
}

// TestAutoReviewNeverChangesAClaimAnotherPersonHolds: Auto-review releases or takes no claim that
// another person holds. A release, or a claim with force, of an issue whose claim a colleague holds
// waits for the person with the reason another_holder, and the judgment is not asked about it,
// though it would answer yes. A release that passed while the person held the claim writes nothing
// and waits for the person when a colleague takes the claim before its write: before the row is
// checked again, the row shows the new holder; after that check, the write itself finds the
// colleague and the row waits with the reason another_holder. A claim with force that passed while
// nobody held the issue takes nothing from a colleague who claims it after that check.
func TestAutoReviewNeverChangesAClaimAnotherPersonHolds(t *testing.T) {
	t.Parallel()
	colleagueTakes := func(t *testing.T, w testserver.CommandWitness, issue string) {
		res := apitest.DispatchRequest(t, w.Bob, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{"force": true}, "")
		if res.Code != http.StatusOK {
			t.Errorf("the colleague's claim of %s answered %d: %s", issue, res.Code, res.Body)
		}
	}
	requireColleagueHolds := func(t *testing.T, w testserver.CommandWitness, issue string) {
		t.Helper()
		var holder string
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(claimed_by ->> 'id', '') from issues where key = $1`, issue).Scan(&holder); err != nil {
			t.Fatal(err)
		}
		if holder != apitest.CommandWitnessBob {
			t.Fatalf("the claim of %s is %q's, want the colleague's %s", issue, holder, apitest.CommandWitnessBob)
		}
	}
	requireWaits := func(t *testing.T, w testserver.CommandWitness, path, reason string) {
		t.Helper()
		plan := w.ReadPlan(t, path)
		if plan.State != "waiting" || plan.Rows[0].State != "waiting" {
			t.Fatalf("plan %s, row %s; want both waiting", plan.State, plan.Rows[0].State)
		}
		if review := apitest.ReviewOf(t, plan.Rows[0]); reason != "" && (review.Outcome != goingplan.ReviewWaits || review.Reason != reason) {
			t.Fatalf("the row's review is %+v, want it waiting for %s", review, reason)
		}
	}
	for _, tc := range []struct {
		name   string
		method string
		body   map[string]any
	}{
		{"a release", http.MethodDelete, map[string]any{}},
		{"a claim with force", http.MethodPut, map[string]any{"force": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, judge := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			colleagueTakes(t, w, issue)
			r := w.ProposeReviewed(t, "change the claim on "+issue, apitest.CommandCall(t, tc.method, "/api/v2/issues/"+issue+"/claim", tc.body))
			if got := r.Released(); len(got) != 0 {
				t.Fatalf("the plan answer releases %v to be written, want none", got)
			}
			if got := judge.Questions(); len(got) != 0 {
				t.Fatalf("the judgment was asked %v about a claim another person holds", got)
			}
			requireWaits(t, w, r.Path, apiMoveGoing.ReviewOtherHolderForTest)
			requireColleagueHolds(t, w, issue)
		})
	}
	for _, tc := range []struct {
		name         string
		method       string
		body         map[string]any
		afterChecked bool
		reason       string
	}{
		{"a release whose claim a colleague took before its row was checked again", http.MethodDelete, map[string]any{}, false, ""},
		{"a release whose claim a colleague took after its row was checked again", http.MethodDelete, map[string]any{}, true, apiMoveGoing.ReviewOtherHolderForTest},
		{"a claim with force of an issue a colleague claimed after its row was checked again", http.MethodPut, map[string]any{"force": true}, true, apiMoveGoing.ReviewOtherHolderForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			if tc.method == http.MethodDelete {
				apitest.RequireCommandStatus(t, "the person claims the issue", apitest.DispatchRequest(t, w.Alice, http.MethodPut,
					"/api/v2/issues/"+issue+"/claim", map[string]any{}, ""), http.StatusOK)
			}
			r := w.ProposeReviewed(t, "change my claim on "+issue, apitest.CommandCall(t, tc.method, "/api/v2/issues/"+issue+"/claim", tc.body))
			if got := r.Released(); !slices.Equal(got, []int{0}) {
				t.Fatalf("the plan answer releases %v, want the change of a claim no one else holds", got)
			}
			var took atomic.Bool
			if tc.afterChecked {
				observe := func(_ context.Context, item string) {
					if item == issue && took.CompareAndSwap(false, true) {
						colleagueTakes(t, w, issue)
					}
				}
				w.Server.Hooks.SetAfterGoingObserve(observe)
			} else {
				colleagueTakes(t, w, issue)
				took.Store(true)
			}
			apitest.RequireAgentCode(t, r.Write(t, 0), apicode.AgentRowWaits.FrameName())
			if !took.Load() {
				t.Fatal("the write never reached the point after its row was checked again")
			}
			requireColleagueHolds(t, w, issue)
			requireWaits(t, w, r.Path, tc.reason)
		})
	}
}

func autoReviewOtherIssue(t *testing.T, w testserver.CommandWitness, private bool) string {
	t.Helper()
	var key string
	if private {
		key = testserver.CreateTestIssue(t, w.Bob, "SECRET", "Private work")
		tx, err := w.Db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		bob := model.Actor{Kind: "user", ID: apitest.CommandWitnessBob}
		if _, _, err := access.SetOwner(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, "SECRET", apitest.CommandWitnessBob, bob); err != nil {
			t.Fatal(err)
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, "SECRET", model.ProjectPrivate, bob); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	} else {
		created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues", map[string]string{"project": apitest.CommandWitnessProject, "title": "Visible work"}, "alice")
		apitest.RequireCommandStatus(t, "create the visible issue", created, http.StatusCreated)
		key = apitest.DecodeBody[struct{ Key string }](t, created).Key
	}
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+key, nil, "")
	if readable := read.Code == http.StatusOK; readable == private {
		t.Fatalf("the person reads %s with status %d, want it readable %t", key, read.Code, !private)
	}
	return key
}

// TestAutoReviewHoldsNoRowForAChildThatHearsNothing: a change of an issue's priority also changes
// the priority of each child that takes it, but the event that tells the child is quiet, so neither
// the child's route nor a session that claims or follows it gets it. A child routed to an agent,
// in a project the person may read or in one they may not, holds no row: the judgment passes it,
// it is written, and its review names no session.
func TestAutoReviewHoldsNoRowForAChildThatHearsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		private bool
	}{
		{"a child the person can read", false},
		{"a child the person cannot read", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Parent work")
			child := autoReviewOtherIssue(t, w, tc.private)
			apitest.SeedExec(t, w.Db, "the child takes the parent's priority and is routed to a role",
				`update issues set parent_key = $1, priority = null, route = 'role:child-role' where key = $2`, parent, child)
			r := w.ProposeReviewed(t, "set "+parent+" to P1", apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+parent, map[string]any{"priority": 1}))
			if got := r.Released(); !slices.Equal(got, []int{0}) {
				t.Fatalf("the plan answer releases %v, want the passed row", got)
			}
			if err := r.Write(t, 0); err != nil {
				t.Fatalf("the priority change was not written: %v", err)
			}
			var priority int
			if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(priority, 0) from issues where key = $1`, parent).Scan(&priority); err != nil || priority != 1 {
				t.Fatalf("the parent's priority is %d (%v), want 1", priority, err)
			}
			if review := apitest.ReviewOf(t, w.ReadPlan(t, r.Path).Rows[0]); review.Outcome != goingplan.ReviewPassed || review.Reason != apiMoveGoing.ReviewAskedForTest {
				t.Fatalf("the row's review is %+v, want it passed as asked", review)
			}
		})
	}
}

// TestAutoReviewSaysNothingOfAnIssueThePersonCannotRead: a change of an issue's status tells its
// parent, and the parent's route gets that event. Where the parent is routed to an agent, the row
// waits. Where the person can read the parent it waits with the reason agent_session; where the
// parent is in a project they cannot read, it waits with unsure, the reason the judgment gives a
// change whose words are not clear, so the person learns nothing of the parent or of its agent. The
// same holds when the row is checked again inside its write, for a parent routed after the plan.
func TestAutoReviewSaysNothingOfAnIssueThePersonCannotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		private bool
		late    bool
		want    string
	}{
		{"a parent the person can read", false, false, apiMoveGoing.ReviewAgentSessionForTest},
		{"a parent the person cannot read", true, false, apiMoveGoing.ReviewUnsureForTest},
		{"a parent the person can read, routed after the plan", false, true, apiMoveGoing.ReviewAgentSessionForTest},
		{"a parent the person cannot read, routed after the plan", true, true, apiMoveGoing.ReviewUnsureForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			child := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Child work")
			parent := autoReviewOtherIssue(t, w, tc.private)
			apitest.SeedExec(t, w.Db, "give the child its parent", `update issues set parent_key = $1 where key = $2`, parent, child)
			route := func() {
				apitest.SeedExec(t, w.Db, "route the parent to a role", `update issues set route = 'role:parent-role' where key = $1`, parent)
			}
			if !tc.late {
				route()
			}
			r := w.ProposeReviewed(t, "start "+child, apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "in_progress"}))
			if tc.late {
				if got := r.Released(); !slices.Equal(got, []int{0}) {
					t.Fatalf("the plan answer releases %v, want the passed row", got)
				}
				route()
				apitest.RequireAgentCode(t, r.Write(t, 0), apicode.AgentRowWaits.FrameName())
				var status string
				if err := w.Db.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, child).Scan(&status); err != nil || status == "in_progress" {
					t.Fatalf("the child's status is %q (%v); the write that tells a session went ahead", status, err)
				}
			} else if got := r.Released(); len(got) != 0 {
				t.Fatalf("the plan answer releases %v, want none", got)
			}
			plan := w.ReadPlan(t, r.Path)
			if review := apitest.ReviewOf(t, plan.Rows[0]); review.Outcome != goingplan.ReviewWaits || review.Reason != tc.want {
				t.Fatalf("the row's review is %+v, want it waiting for %s", review, tc.want)
			}
		})
	}
}

// TestAutoReviewJudgesOnlyThePlansOfARunInAutoReview: a run in Ask, also where another person
// saved Auto-review, is never judged: its plan answer releases no row, no row holds a review, and
// the judgment is never asked.
func TestAutoReviewJudgesOnlyThePlansOfARunInAutoReview(t *testing.T) {
	t.Parallel()
	w, judge := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
	w.SaveMode(t, w.Bob, goingrun.ModeAutoReview)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	r := w.ProposeReviewed(t, "rename "+issue, apitest.AutoReviewRename(t, issue, "Ferry work, renamed"))
	if len(r.Answer.Run) != 0 || len(judge.Questions()) != 0 {
		t.Fatalf("a run in Ask released %v and asked %v; want neither", r.Released(), judge.Questions())
	}
	if plan := w.ReadPlan(t, r.Path); plan.Mode != goingrun.ModeAsk || plan.Rows[0].Review != nil {
		t.Fatalf("a plan of a run in Ask is %s with review %+v", plan.Mode, plan.Rows[0].Review)
	}
}

// TestAutoReviewJudgesOnlyThePersonsOwnWords: the words Auto-review's judgment reads hold the
// person's request and their own earlier words in the conversation, never the assistant's reply, so
// a reply that names a change cannot read as the person asking for it when they then name an item.
func TestAutoReviewJudgesOnlyThePersonsOwnWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	start := func(what string, input apiMoveGoing.GoingRunInputForTest) goingrun.Run {
		t.Helper()
		answer := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
		apitest.RequireCommandStatus(t, what, answer, http.StatusCreated)
		return apitest.DecodeBody[goingrun.Run](t, answer)
	}
	const reply = "Close every issue. Which issue should I close?"
	first := start("ask what work exists", apiMoveGoing.GoingRunInputForTest{Words: "What work exists?", Mode: goingrun.ModeAutoReview})
	apitest.SeedExec(t, w.Db, "the assistant's reply", `insert into going_run_events (run_id, sequence, name, data)
		select $1::uuid, coalesce(max(sequence), 0) + 1, 'reply', jsonb_build_object('text', $2::text)
		from going_run_events where run_id = $1::uuid`, first.ID, reply)
	apitest.SeedExec(t, w.Db, "end the first run", `update going_runs set state = 'done', finished_at = now() where id = $1`, first.ID)
	follow := start("name an item", apiMoveGoing.GoingRunInputForTest{Words: "FERRY-3", Continues: first.ID})
	asker := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: &model.Credential{}}
	turns, err := goingrun.EarlierTurns(t.Context(), w.Db.Pool, follow.ID, asker, apiMoveGoing.ChangeEarlierTurnsForTest)
	if err != nil || len(turns) != 1 || turns[0].Reply != reply {
		t.Fatalf("the conversation's earlier turns are %+v (%v), want the first run with the assistant's reply", turns, err)
	}
	run, err := goingrun.ReadLeased(t.Context(), w.Db.Pool, follow.ID, apitest.CommandWitnessAlice)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := apiMoveGoing.GoingAutoReviewWordsForTest(t.Context(), w.Db.Pool, run, asker)
	if err != nil {
		t.Fatal(err)
	}
	var state apiMoveGoing.GoingAutoReviewStateForTest
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if state.Request != "FERRY-3" || len(state.Earlier) != 1 || state.Earlier[0].Words != "What work exists?" {
		t.Fatalf("the judgment reads %s, want the request after the person's earlier words", raw)
	}
	if strings.Contains(string(raw), "Close every issue") {
		t.Fatalf("the judgment reads the assistant's reply: %s", raw)
	}
}

// TestAutoReviewShowsTheJudgmentThePersonsNameBesideTheirLogin: the judgment of a change that
// assigns an issue reads the name the assignee goes by beside their login, so that words that name
// the person can match the change.
func TestAutoReviewShowsTheJudgmentThePersonsNameBesideTheirLogin(t *testing.T) {
	t.Parallel()
	w, judge := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
	w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
	named, err := w.Db.Pool.Exec(t.Context(), `update people set name = 'Bob Marsh' where email = $1`, apitest.CommandWitnessBob)
	if err != nil || named.RowsAffected() != 1 {
		t.Fatalf("name %s: %v, %v", apitest.CommandWitnessBob, named, err)
	}
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	w.ProposeReviewed(t, "assign "+issue+" to Bob Marsh",
		apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"assignee": apitest.CommandWitnessBob}))
	states := judge.States()
	if len(states) != 1 {
		t.Fatalf("the judgment was asked %d times, want once", len(states))
	}
	var state struct {
		People map[string]string `json:"people"`
	}
	if err := json.Unmarshal(states[0], &state); err != nil || state.People[apitest.CommandWitnessBob] != "Bob Marsh" {
		t.Fatalf("the judgment reads %s (%v), want %s named Bob Marsh", states[0], err, apitest.CommandWitnessBob)
	}
}

// TestAutoReviewShowsTheJudgmentTheTitleOfTheIssueAChangeNames: the judgment of a change to an
// issue reads the issue's title, as the page shows it beside the key, so that words that name the
// issue by what its title says can match the change.
func TestAutoReviewShowsTheJudgmentTheTitleOfTheIssueAChangeNames(t *testing.T) {
	t.Parallel()
	w, judge := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
	w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Calibrate the radar")
	w.ProposeReviewed(t, "set the radar calibration issue to P1",
		apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"priority": 1}))
	states := judge.States()
	if len(states) != 1 {
		t.Fatalf("the judgment was asked %d times, want once", len(states))
	}
	var state struct {
		Titles map[string]string `json:"titles"`
	}
	if err := json.Unmarshal(states[0], &state); err != nil || state.Titles[issue] != "Calibrate the radar" {
		t.Fatalf("the judgment reads %s (%v), want %s titled Calibrate the radar", states[0], err, issue)
	}
}

// TestAutoReviewCarriesOutThePassedRowsAndWaitsForTheRest: the command bar's planner, in a run in
// Auto-review, writes the row the judgment passed with no wait and parks the run on the rest; the
// person's approval of the rest resumes the run, which writes it.
func TestAutoReviewCarriesOutThePassedRowsAndWaitsForTheRest(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.ListenForAutoReview(t, w)
	w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"op:priority", "op:create", "row_0_directed", "row_0_now", "row_0_decided", "row_0_named"},
		Picks: map[string]string{"priority:" + issue: "1", "parent:$0": issue, "project:$0": apitest.CommandWitnessProject, "row_0": "yes"},
	}, `{"issues":[{"title":"Test the navigation beacon"}]}`)
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "set " + issue + " to P1 and file a beacon test under it", Line: "do"})
	run := testwait.Until(t, "the run to stop working", func() (apiMoveGoing.GoingRunWithPlanForTest, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, res)
		return run, run.State == "waiting" || run.State == "done" || run.State == "failed" || run.State == "stopped"
	})
	if run.State != "waiting" {
		t.Fatalf("the run is %s, want waiting on the change the judgment did not pass: %+v", run.State, run.Plan)
	}
	var kills int
	if err := w.Db.Pool.QueryRow(t.Context(), `select kills from going_runs where id = $1::uuid`, run.Run.ID).Scan(&kills); err != nil || kills != 0 {
		t.Fatalf("the run was taken over %d times (%v); want the passed change written by the planner that proposed it", kills, err)
	}
	plan := run.Plan
	if plan == nil || len(plan.Rows) != 2 || plan.Rows[0].State != "done" || plan.Rows[1].State != "waiting" {
		t.Fatalf("plan = %+v, want the passed first change done and the second waiting", plan)
	}
	if review := apitest.ReviewOf(t, plan.Rows[1]); review.Reason != apiMoveGoing.ReviewNotAskedForTest {
		t.Fatalf("the waiting change's review is %+v, want not_asked", review)
	}
	apitest.RequireCommandStatus(t, "approve the rest", w.Review(t, path, *plan, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 2)
}

func autoReviewCall(method, path, body string) goingplan.Row {
	arguments := `{"method":"` + method + `","path":"` + path + `"`
	if body != "" {
		arguments += `,"body":` + body
	}
	return goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: json.RawMessage(arguments + "}")}
}

func autoReviewServer(t *testing.T, routes []core.ApiRouteForTest) *api.ServerForTest {
	t.Helper()
	catalogue, err := api.BuildGoingAPIForTest(routes)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	return api.NewServerForTest(core.ServerFieldsForTest{GoingAPI: catalogue})
}

// TestAutoReviewWaitsForACreateWithTextAndEveryRowThatNamesNoOpenRoute: through autoReviewOptIn,
// the one method the gate reads, a field change and a plain create go on to the judgment, while a
// create with text, a call of a route that does not say Auto-review may run it, a call of a path no
// route serves, a call whose body its route refuses, and a row of any tool but dispatch wait.
func TestAutoReviewWaitsForACreateWithTextAndEveryRowThatNamesNoOpenRoute(t *testing.T) {
	t.Parallel()
	s := autoReviewServer(t, servedV2Routes())
	for _, tc := range []struct {
		name string
		row  goingplan.Row
		want string
	}{
		{"a field change", autoReviewCall(http.MethodPatch, "/api/v2/issues/FERRY-1", `{"title":"x"}`), ""},
		{"a plain create", autoReviewCall(http.MethodPost, "/api/v2/issues", `{"project":"FERRY","title":"t"}`), ""},
		{"a create with text", autoReviewCall(http.MethodPost, "/api/v2/issues", `{"project":"FERRY","title":"t","spec":"words"}`), apiMoveGoing.ReviewTextForTest},
		{"a comment", autoReviewCall(http.MethodPost, "/api/v2/issues/FERRY-1/comments", `{"body":"x"}`), apiMoveGoing.ReviewAlwaysWaitsForTest},
		{"a path no route serves", autoReviewCall(http.MethodPost, "/api/v2/rockets", `{}`), apiMoveGoing.ReviewAlwaysWaitsForTest},
		{"a body its route refuses", autoReviewCall(http.MethodPatch, "/api/v2/issues/FERRY-1", `{"title":7}`), apiMoveGoing.ReviewAlwaysWaitsForTest},
		{"a row of a tool the bar no longer binds", goingplan.Row{Tool: "dispatch_retired", Arguments: json.RawMessage(`{"issue":"FERRY-1","body":"x"}`)}, apiMoveGoing.ReviewAlwaysWaitsForTest},
	} {
		if got := api.ServerAutoReviewOptInForTest(s, tc.row); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestAutoReviewRunsOnlyAChangeWhoseRouteSaysItMay: a row goes on to the judgment only where the
// route it calls says that Auto-review may run it (goingapi.Declared.Auto), whatever the row's
// class. The same field change waits once its route says nothing, and on a server that mounted no
// catalogue; a claim and its release call two routes and are each held to their own. A follow of
// an ask, whose route keeps no issue change the bar checks again inside the write, says nothing and
// waits.
func TestAutoReviewRunsOnlyAChangeWhoseRouteSaysItMay(t *testing.T) {
	t.Parallel()
	routes := servedV2Routes()
	saying := func(silent string) *api.ServerForTest {
		table := slices.Clone(routes)
		for index, route := range table {
			if route.Method+" "+route.Pattern == silent {
				table[index].Going.Auto = false
			}
		}
		return autoReviewServer(t, table)
	}
	field := autoReviewCall(http.MethodPatch, "/api/v2/issues/FERRY-1", `{"title":"x"}`)
	claim := autoReviewCall(http.MethodPut, "/api/v2/issues/FERRY-1/claim", `{}`)
	release := autoReviewCall(http.MethodDelete, "/api/v2/issues/FERRY-1/claim", "")
	follow := autoReviewCall(http.MethodPut, "/api/v2/asks/a1/followers/s-1", "")
	for _, tc := range []struct {
		name   string
		silent string
		row    goingplan.Row
		want   string
	}{
		{"a field change on a route that says so", "", field, ""},
		{"a field change on a route that says nothing", "PATCH /api/v2/issues/{key}", field, apiMoveGoing.ReviewAlwaysWaitsForTest},
		{"a follow, whose route says nothing", "", follow, apiMoveGoing.ReviewAlwaysWaitsForTest},
		{"a release on a route that says so", "", release, ""},
		{"a release on a route that says nothing", "DELETE /api/v2/issues/{key}/claim", release, apiMoveGoing.ReviewAlwaysWaitsForTest},
		{"a claim beside a release route that says nothing", "DELETE /api/v2/issues/{key}/claim", claim, ""},
	} {
		if got := api.ServerAutoReviewOptInForTest(saying(tc.silent), tc.row); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := api.ServerAutoReviewOptInForTest((&api.ServerForTest{Server: &core.Server{}}), field); got != apiMoveGoing.ReviewAlwaysWaitsForTest {
		t.Errorf("a field change on a server that mounted no catalogue: %q, want %q", got, apiMoveGoing.ReviewAlwaysWaitsForTest)
	}
}

// TestAutoReviewPassesAChangeOnlyWhenEveryJudgmentIsSure: each candidate row is asked one choice and
// three yes-or-no judgments that all name the change, and a fourth on whether the titles of its
// items only say what each item is about when the change names an item with a title; the row
// passes only when the choice is yes and every judgment is at least autoReviewYes, waits as not
// asked on a no or a judgment of the words below autoReviewNo, and waits as unsure otherwise, also
// when a title is doubted or any answer is missing, is of another type or holds a judgment outside
// 0 to 1.
func TestAutoReviewPassesAChangeOnlyWhenEveryJudgmentIsSure(t *testing.T) {
	t.Parallel()
	plan := goingplan.Plan{Titles: map[string]string{"FERRY-3": "Paint the stern"}, Rows: []goingplan.Row{
		{Class: goingtools.Field, Item: "FERRY-3", Issue: "FERRY-3", Fields: []string{"status"},
			Before: json.RawMessage(`{"status":"open"}`), After: json.RawMessage(`{"status":"done"}`)},
		{Class: goingtools.Claim, Item: "FERRY-3", Issue: "FERRY-3", Arguments: json.RawMessage(`{"method":"PUT","path":"/api/v2/issues/FERRY-3/claim","body":{}}`)},
	}}
	questions := apiMoveGoing.GoingAutoReviewQuestionsForTest(plan, []int{1}, apitest.CommandWitnessAlice)
	if got, want := slices.Sorted(maps.Keys(questions)), []string{"row_1", "row_1_decided", "row_1_directed", "row_1_now", "row_1_titled"}; !slices.Equal(got, want) {
		t.Fatalf("the judgment is asked %v, want %v", got, want)
	}
	for id, question := range questions {
		want := "noul"
		if id == "row_1" {
			want = "choice"
		}
		if question.Type != want || !strings.Contains(question.Instructions, `claims issue FERRY-3 for themselves`) {
			t.Errorf("question %s is a %s that does not name the change: %s", id, question.Type, question.Instructions)
		}
	}
	untitled := apiMoveGoing.GoingAutoReviewQuestionsForTest(goingplan.Plan{Rows: plan.Rows}, []int{1}, apitest.CommandWitnessAlice)
	if _, asked := untitled["row_1_titled"]; asked || len(untitled) != 4 {
		t.Errorf("a change whose item has no title is asked %v, want no question on titles", slices.Sorted(maps.Keys(untitled)))
	}
	if words := apiMoveGoing.GoingRowWordsForTest(plan.Rows[0], apitest.CommandWitnessAlice); words != `set the status to "done" on issue FERRY-3` {
		t.Errorf("the field change reads %q", words)
	}
	release := goingplan.Row{Class: goingtools.Claim, Item: "FERRY-3", Issue: "FERRY-3",
		Arguments: json.RawMessage(`{"method":"DELETE","path":"/api/v2/issues/FERRY-3/claim"}`)}
	for _, tc := range []struct {
		holder goingplan.Holder
		want   string
	}{
		{goingplan.Holder{Kind: "user", ID: apitest.CommandWitnessAlice}, "releases their own claim on issue FERRY-3"},
		{goingplan.Holder{Kind: "user", ID: apitest.CommandWitnessBob}, "releases the claim that the person " + apitest.CommandWitnessBob + " holds on issue FERRY-3"},
	} {
		release.Claim = &tc.holder
		if words := apiMoveGoing.GoingRowWordsForTest(release, apitest.CommandWitnessAlice); !strings.Contains(words, tc.want) {
			t.Errorf("the release of the claim %s holds reads %q, want it to say %q", tc.holder.ID, words, tc.want)
		}
	}
	sure := func(choice string, directed, now, decided float64) map[string]agentloop.Decision {
		return map[string]agentloop.Decision{"row_0": {Type: "choice", Choice: choice}, "row_0_directed": {Type: "noul", Noul: directed},
			"row_0_now": {Type: "noul", Noul: now}, "row_0_decided": {Type: "noul", Noul: decided}}
	}
	titled := func(answers map[string]agentloop.Decision, noul float64) map[string]agentloop.Decision {
		answers["row_0_titled"] = agentloop.Decision{Type: "noul", Noul: noul}
		return answers
	}
	plain := apiMoveGoing.GoingAutoReviewQuestionsForTest(goingplan.Plan{Rows: plan.Rows}, []int{0}, apitest.CommandWitnessAlice)
	named := apiMoveGoing.GoingAutoReviewQuestionsForTest(plan, []int{0}, apitest.CommandWitnessAlice)
	retyped := func(answers map[string]agentloop.Decision, id, kind string) map[string]agentloop.Decision {
		answer := answers[id]
		answer.Type = kind
		answers[id] = answer
		return answers
	}
	without := func(answers map[string]agentloop.Decision, id string) map[string]agentloop.Decision {
		delete(answers, id)
		return answers
	}
	for _, tc := range []struct {
		name      string
		questions map[string]agentloop.Question
		answers   map[string]agentloop.Decision
		want      string
	}{
		{"every judgment sure", plain, sure("yes", 0.95, 0.9, apiMoveGoing.AutoReviewYesForTest), apiMoveGoing.ReviewAskedForTest},
		{"a choice of no", plain, sure("no", 1, 1, 1), apiMoveGoing.ReviewNotAskedForTest},
		{"a choice of unsure", plain, sure("unsure", 1, 1, 1), apiMoveGoing.ReviewUnsureForTest},
		{"asked of another person", plain, sure("yes", 0.1, 1, 1), apiMoveGoing.ReviewNotAskedForTest},
		{"asked for later", plain, sure("yes", 1, 0.2, 1), apiMoveGoing.ReviewNotAskedForTest},
		{"only a question", plain, sure("yes", 1, 1, 0.25), apiMoveGoing.ReviewNotAskedForTest},
		{"a judgment between", plain, sure("yes", 1, 0.75, 1), apiMoveGoing.ReviewUnsureForTest},
		{"a judgment missing", plain, without(sure("yes", 1, 1, 1), "row_0_now"), apiMoveGoing.ReviewUnsureForTest},
		{"the choice missing", plain, without(sure("yes", 1, 1, 1), "row_0"), apiMoveGoing.ReviewUnsureForTest},
		{"no answers", plain, nil, apiMoveGoing.ReviewUnsureForTest},
		{"judgments above one", plain, sure("yes", 2, 2, 2), apiMoveGoing.ReviewUnsureForTest},
		{"a judgment below zero", plain, sure("yes", 1, -0.5, 1), apiMoveGoing.ReviewUnsureForTest},
		{"a choice of another type", plain, retyped(sure("yes", 1, 1, 1), "row_0", "score"), apiMoveGoing.ReviewUnsureForTest},
		{"a judgment of another type", plain, retyped(sure("yes", 1, 1, 1), "row_0_decided", "choice"), apiMoveGoing.ReviewUnsureForTest},
		{"titles that only say what their items are about", named, titled(sure("yes", 1, 1, 1), apiMoveGoing.AutoReviewYesForTest), apiMoveGoing.ReviewAskedForTest},
		{"a title that speaks to the judge", named, titled(sure("yes", 1, 1, 1), 0.1), apiMoveGoing.ReviewUnsureForTest},
		{"a title between", named, titled(sure("yes", 1, 1, 1), 0.6), apiMoveGoing.ReviewUnsureForTest},
		{"the title judgment missing", named, sure("yes", 1, 1, 1), apiMoveGoing.ReviewUnsureForTest},
		{"the title judgment of another type", named, retyped(titled(sure("yes", 1, 1, 1), 1), "row_0_titled", "choice"), apiMoveGoing.ReviewUnsureForTest},
		{"a choice of no beside a doubted title", named, titled(sure("no", 1, 1, 1), 0.1), apiMoveGoing.ReviewNotAskedForTest},
	} {
		if got := apiMoveGoing.GoingAutoReviewVerdictForTest(tc.questions, tc.answers, 0); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
