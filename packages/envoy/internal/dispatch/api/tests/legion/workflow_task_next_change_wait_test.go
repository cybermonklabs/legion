//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// R22 (spec.md:187): "Dispatch records a failed check after delivery as a defect for a new task. ...
// The next change does not interrupt current tasks. It does not start while any current task is
// unfinished, including a waiting task." The current change's join is delivered (its pull request
// merged), and a review of it then fails, which records a defect. Reviewer c is still unfinished and
// reviewer w waits on c. The architect then records the next change on the same issue: x, which needs
// nothing and fixes the recorded defect. x must be neither ready nor launch-ready, so no daemon takes
// or launches it. The control: with no current task left unfinished, the same next change makes x
// ready at once.
//
// The fault it catches is a ready-slot condition that reads only the slot's own inputs and ignores the
// current change's unfinished and waiting tasks.
func TestTheNextChangeDoesNotStartWhileACurrentTaskIsUnfinished(t *testing.T) {
	for _, waits := range []bool{true, false} {
		name := "a current task is unfinished and another waits"
		if !waits {
			name = "control: every current task finished"
		}
		t.Run(name, func(t *testing.T) {
			const repo = mergewindowtest.Repo
			current := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("review")}
			if waits {
				current = append(current,
					map[string]any{"id": "c", "role": "reviewer"},
					map[string]any{"id": "w", "role": "reviewer", "needs": []string{"c"}})
			}
			f := testserver.NewTaskSettlementFixture(t, current...)
			h := mergewindowtest.NewHarness(t, f.Database)
			f.ServeTaskPullIdentity(repo, apitest.SettlementPull)
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			testserver.WriteTaskCarryHead(t, f, repo, apitest.TaskWorkflowHead, "")
			joined := f.Take(t, "join", f.Team)
			joiner := f.Worker(t, "session-joiner")
			f.ReportFor(t, joined, f.Confirm(t, joined, f.Team, joiner), joiner, report.Facts{
				Summary: "Joined work", Commit: apitest.TaskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: repo, Number: apitest.SettlementPull},
			})
			review := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-reviewer")
			binding := f.Confirm(t, review, f.Team, reviewer)
			testserver.WriteTaskCarryHead(t, f, repo, apitest.TaskWorkflowHead, h.Origin.SHA("main"))
			if got := apitest.TaskAttemptIn(t, f.Workflow(t), joined); !got.Delivered {
				t.Fatalf("UNKNOWN: setup did not deliver the join: %+v", got)
			}
			late := f.ReportReview(t, review, binding, reviewer, "fail")
			testserver.CloseReportedTask(t, f, "review", review)
			recorded := f.Workflow(t)
			if !slices.ContainsFunc(recorded.Defects, func(d report.TaskDefect) bool { return d.Attempt == joined && d.Receipt == late.ID }) {
				t.Fatalf("UNKNOWN: the failed review of delivered work recorded no defect: %+v", recorded.Defects)
			}
			if waits {
				if c, w := apitest.TaskSlotIn(t, recorded, "c"), apitest.TaskSlotIn(t, recorded, "w"); c.Attempt != "" || w.Ready || w.Attempt != "" {
					t.Fatalf("UNKNOWN: setup wants c unfinished and w waiting, got c %+v, w %+v", c, w)
				}
			}
			f.SetPlan(t, append(slices.Clone(current), map[string]any{"id": "x", "role": "reviewer", "fixes_defect": late.ID})...)
			x := apitest.TaskSlotIn(t, f.Workflow(t), "x")
			t.Logf("after the next change: x ready %t, launch-ready %t, attempt %q", x.Ready, x.LaunchReady, x.Attempt)
			if waits && (x.Ready || x.LaunchReady || x.Attempt != "") {
				t.Errorf("the next change's x is ready %t, launch-ready %t, attempt %q while c is unfinished and w waits; want it held until the current tasks finish (R22)",
					x.Ready, x.LaunchReady, x.Attempt)
			}
			if !waits && !x.Ready {
				t.Errorf("control: with every current task finished the next change's x is not ready: %+v", x)
			}
		})
	}
}

func TestDefectRemedyCannotBeTakenDuringOutsideTaskRelease(t *testing.T) {
	f, defect := newRemedyCustodyFixture(t)
	plan := selectRemedyCustodyPlan(t, f, defect, 2, map[string]any{"id": "b", "role": "reviewer"})
	outside, team := testserver.ActiveTaskTeam(t, f.RouteTour)
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		return readRemedyCustodyWorkflow(t, f, outside.Daemon, plan, defect)
	}
	initial := read()
	b := apitest.TaskSlotIn(t, initial, "b")
	if !b.Ready || b.Attempt != "" || b.ReadinessRevision < 1 || team == f.Team || outside.Issue.Key == f.Issue.Key {
		t.Fatalf("fixture needs an untaken current task and a distinct executing team: B=%+v issue=%s team=%s", b, outside.Issue.Key, team)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "the outside team takes B in the source workflow",
		f.Call(t, http.MethodPost, "/tasks/b/take", outside.Daemon,
			apitest.OutsideTaskTakeBody(outside.Issue.Key, team, b.ReadinessRevision, apitest.SettlementRepo, "reviewer")), http.StatusOK))
	if grant.Task != "default/b" || grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("outside take did not commit B's grant: %+v", grant)
	}
	worker := outside.Worker(t, "session-remedy-outside-b")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: f.LaunchRevision(t, grant.Attempt)}
	apitest.WantStatus(t, "confirm launch 1 for the outside team's B", f.Call(t, http.MethodPut,
		"/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, outside.Daemon, binding), http.StatusOK)
	beforeClose := read()
	if held := apitest.TaskSlotIn(t, beforeClose, "b"); held.Attempt != grant.Attempt || !held.LaunchReady || held.ClosedAt != nil {
		t.Fatalf("B must be held and launch-ready before release-close: %+v", held)
	}
	if x := apitest.TaskSlotIn(t, beforeClose, "x"); x.Ready || x.LaunchReady || x.Attempt != "" {
		t.Fatalf("the confirmed unfinished B must hold X before release-close: %+v", x)
	}

	release := report.TaskCloseInput{TeamRun: team, Attempt: grant.Attempt, ReleaseID: uuid.NewString()}
	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "commit B's release-close", f.Call(t, http.MethodPost,
		"/tasks/b/release/close", outside.Daemon, release), http.StatusOK))
	if closed.Task != grant.Task || closed.ReleaseID != release.ReleaseID || closed.ClosedAt == nil ||
		!closed.ScopeEndCensus || len(closed.RetiredWithoutEnd) != 0 ||
		!slices.Equal(closed.Launches, []report.LaunchEnd{{Attempt: grant.Attempt, Number: 1}}) {
		t.Fatalf("release-close did not commit B's exact release and launch census: %+v", closed)
	}
	gap := read()
	b = apitest.TaskSlotIn(t, gap, "b")
	held := apitest.TaskAttemptIn(t, gap, grant.Attempt)
	launch := held.LatestLaunch()
	wantPlacement := report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead}
	if gap.Revision <= beforeClose.Revision || b.Key != grant.Task || b.Attempt != grant.Attempt || b.TeamRun != team ||
		b.ReleaseID != release.ReleaseID || b.ClosedAt == nil || !b.ClosedAt.Equal(*closed.ClosedAt) ||
		b.Cancelled || b.LaunchReady || held.Current || held.Report != nil || held.PassStands || held.Delivered ||
		held.PlanID != plan || held.TeamIssue != outside.Issue.Key || held.TeamProject != core.LegionProjectOfForTest(outside.Issue.Key) ||
		held.TeamRun != team || held.TaskKey != grant.Task || len(held.Launches) != 1 || launch == nil ||
		launch.Number != 1 || launch.Session != worker.Token || launch.BindingID != binding.BindingID ||
		launch.ReadinessRevision != binding.ReadinessRevision || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil ||
		launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil || *launch.Placement != wantPlacement {
		t.Fatalf("release-close must leave the original outside custody and launch scope pending: slot=%+v attempt=%+v launch=%+v",
			b, held, launch)
	}
	x := apitest.TaskSlotIn(t, gap, "x")
	if x.Key != "default/x" || x.ReadinessRevision < 1 || x.ClosedAt != nil || x.Cancelled {
		t.Fatalf("X must be an open, selected remedy in the release gap: %+v", x)
	}
	if x.Ready || x.LaunchReady || x.Attempt != "" {
		t.Errorf("X escaped while B's release is closed and its launch has no end proof: %+v", x)
	}
	request := uuid.NewString()
	take := f.Call(t, http.MethodPost, "/tasks/x/take", f.Daemon, apitest.TakeTaskBody(f.Team, request, x.ReadinessRevision))
	apitest.RequireRefused(t, take, http.StatusConflict, "RUN_REPORT_CONFLICT")
	after := read()
	if got := apitest.TaskSlotIn(t, after, "x"); got.Attempt != "" || after.Revision != gap.Revision {
		t.Errorf("the take during B's release committed custody or changed the workflow revision: X=%+v before=%d after=%d",
			got, gap.Revision, after.Revision)
	}
	if rows := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_take_requests where issue_key = $1 and request_id = $2`,
		f.Issue.Key, request); rows != 0 {
		t.Errorf("the refused take committed %d request rows for X", rows)
	}
}

func TestDefectRemedyCannotConfirmAfterAddingUnfinishedTask(t *testing.T) {
	f, defect := newRemedyCustodyFixture(t)
	originalPlan := selectRemedyCustodyPlan(t, f, defect, 2)
	read := func(plan string) workflowstore.TaskWorkflow {
		t.Helper()
		return readRemedyCustodyWorkflow(t, f, f.Daemon, plan, defect)
	}
	before := read(originalPlan)
	x := apitest.TaskSlotIn(t, before, "x")
	if x.Key != "default/x" || !x.Ready || x.Attempt != "" || x.ReadinessRevision < 1 {
		t.Fatalf("X must be ready to take before B is added: %+v", x)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take X before adding B", f.Call(t, http.MethodPost,
		"/tasks/x/take", f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), x.ReadinessRevision)), http.StatusOK))
	if grant.Task != x.Key || grant.Attempt == "" || grant.TeamRun != f.Team {
		t.Fatalf("take returned the wrong grant for X: %+v", grant)
	}
	taken := read(originalPlan)
	original := apitest.TaskAttemptIn(t, taken, grant.Attempt)
	if !apitest.TaskSlotIn(t, taken, "x").LaunchReady || !original.Current || original.PlanID != originalPlan ||
		original.TaskKey != grant.Task || original.TeamRun != f.Team || original.TeamProject != core.LegionProjectOfForTest(f.Issue.Key) ||
		original.Definition.FixesDefect != defect.Receipt || len(original.Inputs) != 0 || len(original.Launches) != 0 {
		t.Fatalf("X must hold its original launch-ready grant with no launch: %+v", original)
	}

	changedPlan := selectRemedyCustodyPlan(t, f, defect, 3, map[string]any{"id": "b", "role": "reviewer"})
	changed := read(changedPlan)
	b := apitest.TaskSlotIn(t, changed, "b")
	x = apitest.TaskSlotIn(t, changed, "x")
	if b.Key != "default/b" || !b.Ready || b.Attempt != "" || b.ClosedAt != nil || b.Cancelled ||
		x.Key != grant.Task || x.Attempt != grant.Attempt || x.TeamRun != grant.TeamRun || x.ReadinessRevision < 1 ||
		x.ClosedAt != nil || x.Cancelled || x.ReleaseRequired {
		t.Fatalf("the plan must add unfinished B and retain X's original custody: B=%+v X=%+v", b, x)
	}
	if x.LaunchReady {
		t.Errorf("X remained launch-ready after the selected plan added unfinished B: %+v", x)
	}
	worker := f.Worker(t, "session-remedy-x")
	binding := report.Binding{TeamRun: f.Team, Session: worker.Token, BindingID: uuid.NewString(),
		Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: x.ReadinessRevision}
	path := "/runs/" + grant.Attempt + "/launches/1" + apitest.DurableReportBind
	confirm := f.Call(t, http.MethodPut, path, f.Daemon, binding)
	apitest.RequireRefused(t, confirm, http.StatusConflict, "RUN_REPORT_CONFLICT")
	after := read(changedPlan)
	kept := apitest.TaskAttemptIn(t, after, grant.Attempt)
	if !kept.Current || kept.PlanID != originalPlan || kept.TaskKey != grant.Task || kept.TeamRun != grant.TeamRun ||
		kept.TeamProject != original.TeamProject || kept.TeamIssue != original.TeamIssue ||
		kept.Definition.FixesDefect != defect.Receipt || len(kept.Inputs) != 0 || kept.Report != nil || len(kept.Launches) != 0 ||
		apitest.TaskSlotIn(t, after, "x").Attempt != grant.Attempt || after.Revision != changed.Revision {
		t.Errorf("the refused launch changed X's saved grant, wrote a launch or advanced the workflow: %+v", kept)
	}
	if t.Failed() {
		return
	}

	controlPlan := selectRemedyCustodyPlan(t, f, defect, 4)
	unblocked := apitest.TaskSlotIn(t, read(controlPlan), "x")
	if unblocked.Attempt != grant.Attempt || !unblocked.LaunchReady {
		t.Fatalf("removing unfinished B must allow the same X to launch: %+v", unblocked)
	}
	binding.ReadinessRevision = unblocked.ReadinessRevision
	accepted := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the same X launch after removing B",
		f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK))
	wantPlacement := report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead}
	if accepted.Placement == nil || *accepted.Placement != wantPlacement || accepted.ReportWriteRoute != report.DurableWriteRoute {
		t.Fatalf("positive control did not confirm X's original scope: %+v", accepted)
	}
	launched := apitest.TaskAttemptIn(t, read(controlPlan), grant.Attempt)
	launch := launched.LatestLaunch()
	if len(launched.Launches) != 1 || launch == nil || launch.Number != 1 || launch.Session != worker.Token ||
		launch.ReadinessRevision != binding.ReadinessRevision || launch.Placement == nil || *launch.Placement != wantPlacement {
		t.Fatalf("positive control did not commit the exact launch for X: %+v", launched)
	}
}

func newRemedyCustodyFixture(t *testing.T) (testserver.TaskSettlementFixture, report.TaskDefect) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-remedy-joiner")
	work := f.ReportFor(t, join, f.ConfirmAt(t, join, joiner, apitest.TaskWorkflowHead), joiner, report.Facts{
		Summary: "Joined the delivered work", Verdict: "pass", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-remedy-reviewer")
	binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
	before := f.Workflow(t)
	apitest.RequireNativeMergeKept(t, "before the review", before, join, work.ID)
	if !work.ForLaunch(f.Issue.Key, join, 1, joiner.Token) || len(before.Defects) != 0 ||
		!slices.Equal(apitest.TaskAttemptIn(t, before, review).Inputs, []report.AttemptInput{{Attempt: join, Attests: true}}) {
		t.Fatalf("fixture needs A's exact delivered report and a reviewer attesting only A: report=%+v workflow=%+v", work, before)
	}
	failure := report.Facts{Summary: "Review found a defect in delivered A", Verdict: "fail", Commit: apitest.TaskWorkflowHead,
		Body: "{}", FailedTasks: []string{"join"}}
	receipt := f.ReportFor(t, review, binding, reviewer, failure)
	defect := report.TaskDefect{Attempt: join, Receipt: receipt.ID}
	after := f.Workflow(t)
	apitest.RequireNativeMergeKept(t, "after the review", after, join, work.ID)
	reviewed := apitest.TaskAttemptIn(t, after, review)
	if !receipt.ForLaunch(f.Issue.Key, review, 1, reviewer.Token) || !receipt.Facts.SameAs(failure) ||
		!slices.Equal(after.Defects, []report.TaskDefect{defect}) || !reviewed.PassStands ||
		reviewed.Report == nil || reviewed.Report.ID != receipt.ID {
		t.Fatalf("fixture needs the exact persisted defect on A and a finished review: receipt=%+v attempt=%+v defects=%+v",
			receipt, reviewed, after.Defects)
	}
	return f, defect
}

func selectRemedyCustodyPlan(t *testing.T, f testserver.TaskSettlementFixture, defect report.TaskDefect, generation int, other ...map[string]any) string {
	t.Helper()
	id := uuid.NewString()
	tasks := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("review"), {"id": "x", "role": "reviewer", "fixes_defect": defect.Receipt}}
	apitest.WantStatus(t, "select the remedy plan", f.Call(t, http.MethodPut, "/plans/"+id, f.Daemon, map[string]any{
		"source": "default", "generation": generation, "tasks": append(tasks, other...),
	}), http.StatusOK)
	return id
}

func readRemedyCustodyWorkflow(t *testing.T, f testserver.TaskSettlementFixture, caller testserver.TourCaller, plan string, defect report.TaskDefect) workflowstore.TaskWorkflow {
	t.Helper()
	view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the original issue's workflow",
		f.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK))
	if view.TaskWorkflow == nil || view.TaskWorkflow.Issue != f.Issue.Key || view.Plan == nil || view.Plan.ID != plan ||
		!slices.ContainsFunc(view.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == "x" && task.FixesDefect == defect.Receipt }) ||
		!slices.Equal(view.Defects, []report.TaskDefect{defect}) || !apitest.TaskAttemptIn(t, *view.TaskWorkflow, defect.Attempt).Delivered {
		t.Fatalf("workflow must select plan %s for the original issue %s with X fixing A's persisted defect %+v: %+v",
			plan, f.Issue.Key, defect, view)
	}
	return *view.TaskWorkflow
}
