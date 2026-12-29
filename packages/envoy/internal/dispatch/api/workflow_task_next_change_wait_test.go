package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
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
	for _, test := range []struct {
		name                             string
		waiting, openRetro, releaseRetro bool
		correctiveLaunch                 string
	}{
		{name: "a current task is unfinished and another waits", waiting: true},
		{name: "only the generated retro is unfinished", openRetro: true},
		{name: "the retro is releasing its original launch", openRetro: true, releaseRetro: true},
		{name: "a later retro keeps an already-bound correction eligible", correctiveLaunch: "bound"},
		{name: "a later retro holds retry of a retired correction", correctiveLaunch: "retired"},
		{name: "a later retro holds registration of an unbound correction", correctiveLaunch: "unbound"},
		{name: "control: every current task finished"},
	} {
		t.Run(test.name, func(t *testing.T) {
			const repo = mergewindowtest.Repo
			current := []map[string]any{joinedTask(), reviewOfJoin("review")}
			if test.waiting {
				current = append(current,
					map[string]any{"id": "c", "role": "reviewer"},
					map[string]any{"id": "w", "role": "reviewer", "needs": []string{"c"}})
			}
			f := newTaskSettlementFixture(t, current...)
			h := mergewindowtest.NewHarness(t, f.database)
			f.serveTaskPullIdentity(repo, settlementPull)
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			writeTaskCarryHead(t, f, repo, taskWorkflowHead, "")
			joined := f.take(t, "join", f.team)
			joiner := f.worker(t, "session-joiner")
			f.reportFor(t, joined, f.confirm(t, joined, f.team, joiner), joiner, report.Facts{
				Summary: "Joined work", Commit: taskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: repo, Number: settlementPull},
			})
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-reviewer")
			binding := f.confirm(t, review, f.team, reviewer)
			writeTaskCarryHead(t, f, repo, taskWorkflowHead, h.Origin.SHA("main"))
			if got := taskAttemptIn(t, f.workflow(t), joined); !got.Delivered {
				t.Fatalf("UNKNOWN: setup did not deliver the join: %+v", got)
			}
			var retro, retroBinding string
			var retroWorker tourCaller
			startRetro := func() {
				t.Helper()
				generated := generatedRoleSlots(f.workflow(t), "join", "review")
				index := slices.IndexFunc(generated, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" })
				if index < 0 || !generated[index].Ready {
					t.Fatalf("the delivered work must have a ready retro: %+v", generated)
				}
				retro = takeGeneratedRolesTask(t, f, generated[index])
				retroWorker = f.worker(t, "session-next-change-retro")
				retroBinding = f.confirm(t, retro, f.team, retroWorker)
			}
			if test.openRetro {
				startRetro()
			}
			late := f.reportReview(t, review, binding, reviewer, "fail")
			closeReportedTask(t, f, "review", review)
			recorded := f.workflow(t)
			if !slices.ContainsFunc(recorded.Defects, func(d report.TaskDefect) bool { return d.Attempt == joined && d.Receipt == late.ID }) {
				t.Fatalf("UNKNOWN: the failed review of delivered work recorded no defect: %+v", recorded.Defects)
			}
			if test.waiting {
				if c, w := taskSlotIn(t, recorded, "c"), taskSlotIn(t, recorded, "w"); c.Attempt != "" || w.Ready || w.Attempt != "" {
					t.Fatalf("UNKNOWN: setup wants c unfinished and w waiting, got c %+v, w %+v", c, w)
				}
			}
			if test.openRetro {
				held := taskAttemptIn(t, recorded, retro)
				if !held.Current || held.Report != nil || len(held.Launches) != 1 || held.Launches[0].Retired ||
					held.Launches[0].Session != retroWorker.Token {
					t.Fatalf("the defect must leave the original retro running: %+v", held)
				}
				if reviewSlot := taskSlotIn(t, recorded, "review"); reviewSlot.ClosedAt == nil {
					t.Fatalf("the reported review must be closed before measuring the retro: %+v", reviewSlot)
				}
			}
			f.setPlan(t, append(slices.Clone(current), map[string]any{"id": "x", "role": "reviewer", "fixes_defect": late.ID})...)
			x := taskSlotIn(t, f.workflow(t), "x")
			t.Logf("after the next change: x ready %t, launch-ready %t, attempt %q", x.Ready, x.LaunchReady, x.Attempt)
			if test.waiting || test.openRetro {
				if x.Ready || x.LaunchReady || x.Attempt != "" {
					t.Errorf("the next change became ready before the current task finished: %+v", x)
				}
			} else if !x.Ready {
				t.Errorf("control: with every current task finished the next change is not ready: %+v", x)
			}
			if test.correctiveLaunch != "" {
				correction := f.take(t, "x", f.team)
				worker := f.worker(t, "session-corrective-worker")
				binding := uuid.NewString()
				path := "/runs/" + correction + "/launches/1"
				launch := report.Binding{TeamRun: f.team, Session: worker.Token, BindingID: binding,
					ReadinessRevision: f.launchRevision(t, correction)}
				if test.correctiveLaunch == "unbound" {
					launch.Session = ""
				}
				wantStatus(t, "confirm the correction before taking retro",
					f.call(t, http.MethodPut, path+durableReportBind, f.daemon, launch), http.StatusOK)
				startRetro()
				if test.correctiveLaunch != "bound" {
					if test.correctiveLaunch == "retired" {
						wantStatus(t, "retire the original corrective launch",
							f.call(t, http.MethodDelete, path+"?cancel=true", f.daemon, nil), http.StatusOK)
						path = "/runs/" + correction + "/launches/2"
						launch.BindingID = uuid.NewString()
					}
					launch.Session = worker.Token
					launch.ReadinessRevision = f.launchRevision(t, correction)
					wantStatus(t, "retro holds a corrective launch without a running worker",
						f.call(t, http.MethodPut, path+durableReportBind, f.daemon, launch), http.StatusConflict)
					saved := taskAttemptIn(t, f.workflow(t), correction)
					if len(saved.Launches) != 1 || saved.Launches[0].Number != 1 ||
						(saved.Launches[0].Session == "") != (test.correctiveLaunch == "unbound") ||
						saved.Launches[0].Retired != (test.correctiveLaunch == "retired") {
						t.Fatalf("the refused confirmation changed the corrective launch: %+v", saved.Launches)
					}
					f.reportFor(t, retro, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the delivered work"})
					launch.ReadinessRevision = f.launchRevision(t, correction)
					wantStatus(t, "confirm the corrective worker after retro reports",
						f.call(t, http.MethodPut, path+durableReportBind, f.daemon, launch), http.StatusOK)
					return
				}
				omitted := launch
				omitted.Session = ""
				omittedReply := f.call(t, http.MethodPut, path+durableReportBind, f.daemon, omitted)
				wantStatus(t, "replay the exact bound correction while retro runs",
					f.call(t, http.MethodPut, path+durableReportBind, f.daemon, launch), http.StatusOK)
				request := f.requestFor(t, http.MethodGet, path+"?task=x", f.daemon, nil)
				request.Header.Set("X-Dispatch-Task-Session", worker.Token)
				request.Header.Set("X-Dispatch-Task-Team", f.team)
				request.Header.Set("X-Dispatch-Task-Binding", binding)
				wantStatus(t, "the daemon can still deliver work to its original corrective launch",
					f.serve(request), http.StatusOK)
				wantStatus(t, "refuse corrective preparation that omits the running worker session while the earlier retro holds",
					omittedReply, http.StatusConflict)
				return
			}
			if test.openRetro {
				wantStatus(t, "refuse a corrective take while the current retro owes a report",
					f.call(t, http.MethodPost, "/tasks/x/take", f.daemon,
						takeTaskBody(f.team, uuid.NewString(), x.ReadinessRevision)), http.StatusConflict)
				if test.releaseRetro {
					key := taskAttemptIn(t, f.workflow(t), retro).TaskKey
					task := url.PathEscape(key)
					closed := closeReportedTask(t, f, task, retro)
					releasing := taskSlotIn(t, f.workflow(t), "x")
					wantStatus(t, "refuse a corrective take before the retro's launch-end proof",
						f.call(t, http.MethodPost, "/tasks/x/take", f.daemon,
							takeTaskBody(f.team, uuid.NewString(), releasing.ReadinessRevision)), http.StatusConflict)
					ended := slices.Clone(closed.Launches)
					ended[0].BindingID = retroBinding
					wantStatus(t, "release retro with its exact launch-end proof",
						f.call(t, http.MethodPost, "/tasks/"+task+"/release/open", f.daemon, map[string]any{
							"team_run": f.team, "release_id": closed.ReleaseID, "ended": ended,
						}), http.StatusOK)
				} else {
					f.reportFor(t, retro, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the delivered work"})
				}
				ready := taskSlotIn(t, f.workflow(t), "x")
				if !ready.Ready || ready.Attempt != "" {
					t.Errorf("finishing the retro must make the next change ready: %+v", ready)
				}
				correction := f.take(t, "x", f.team)
				if a := taskAttemptIn(t, f.workflow(t), correction); a.TaskKey != x.Key || a.TeamRun != f.team {
					t.Fatalf("the corrective take granted the wrong work after retro: %+v", a)
				}
			}
		})
	}
}

func TestDefectRemedyCannotBeTakenDuringOutsideTaskRelease(t *testing.T) {
	f, defect := newRemedyCustodyFixture(t)
	plan := selectRemedyCustodyPlan(t, f, defect, 2, map[string]any{"id": "b", "role": "reviewer"})
	outside, team := activeTaskTeam(t, f.routeTour)
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		return readRemedyCustodyWorkflow(t, f, outside.daemon, plan, defect)
	}
	initial := read()
	b := taskSlotIn(t, initial, "b")
	if !b.Ready || b.Attempt != "" || b.ReadinessRevision < 1 || team == f.team || outside.issue.Key == f.issue.Key {
		t.Fatalf("fixture needs an untaken current task and a distinct executing team: B=%+v issue=%s team=%s", b, outside.issue.Key, team)
	}
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "the outside team takes B in the source workflow",
		f.call(t, http.MethodPost, "/tasks/b/take", outside.daemon,
			outsideTaskTakeBody(outside.issue.Key, team, b.ReadinessRevision, settlementRepo, "reviewer")), http.StatusOK))
	if grant.Task != "default/b" || grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("outside take did not commit B's grant: %+v", grant)
	}
	worker := outside.worker(t, "session-remedy-outside-b")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		Repository: settlementRepo, Revision: taskWorkflowHead, ReadinessRevision: f.launchRevision(t, grant.Attempt)}
	wantStatus(t, "confirm launch 1 for the outside team's B", f.call(t, http.MethodPut,
		"/runs/"+grant.Attempt+"/launches/1"+durableReportBind, outside.daemon, binding), http.StatusOK)
	beforeClose := read()
	if held := taskSlotIn(t, beforeClose, "b"); held.Attempt != grant.Attempt || !held.LaunchReady || held.ClosedAt != nil {
		t.Fatalf("B must be held and launch-ready before release-close: %+v", held)
	}
	if x := taskSlotIn(t, beforeClose, "x"); x.Ready || x.LaunchReady || x.Attempt != "" {
		t.Fatalf("the confirmed unfinished B must hold X before release-close: %+v", x)
	}

	release := report.TaskCloseInput{TeamRun: team, Attempt: grant.Attempt, ReleaseID: uuid.NewString()}
	closed := decodeBody[report.TaskRelease](t, wantStatus(t, "commit B's release-close", f.call(t, http.MethodPost,
		"/tasks/b/release/close", outside.daemon, release), http.StatusOK))
	if closed.Task != grant.Task || closed.ReleaseID != release.ReleaseID || closed.ClosedAt == nil ||
		!closed.ScopeEndCensus || len(closed.RetiredWithoutEnd) != 0 ||
		!slices.Equal(closed.Launches, []report.LaunchEnd{{Attempt: grant.Attempt, Number: 1}}) {
		t.Fatalf("release-close did not commit B's exact release and launch census: %+v", closed)
	}
	gap := read()
	b = taskSlotIn(t, gap, "b")
	held := taskAttemptIn(t, gap, grant.Attempt)
	launch := held.LatestLaunch()
	wantPlacement := report.Placement{Workspace: "issue", PlaceKey: f.issue.Key, Repository: settlementRepo, Revision: taskWorkflowHead}
	if gap.Revision <= beforeClose.Revision || b.Key != grant.Task || b.Attempt != grant.Attempt || b.TeamRun != team ||
		b.ReleaseID != release.ReleaseID || b.ClosedAt == nil || !b.ClosedAt.Equal(*closed.ClosedAt) ||
		b.Cancelled || b.LaunchReady || held.Current || held.Report != nil || held.PassStands || held.Delivered ||
		held.PlanID != plan || held.TeamIssue != outside.issue.Key || held.TeamProject != legionProjectOf(outside.issue.Key) ||
		held.TeamRun != team || held.TaskKey != grant.Task || len(held.Launches) != 1 || launch == nil ||
		launch.Number != 1 || launch.Session != worker.Token || launch.BindingID != binding.BindingID ||
		launch.ReadinessRevision != binding.ReadinessRevision || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil ||
		launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil || *launch.Placement != wantPlacement {
		t.Fatalf("release-close must leave the original outside custody and launch scope pending: slot=%+v attempt=%+v launch=%+v",
			b, held, launch)
	}
	x := taskSlotIn(t, gap, "x")
	if x.Key != "default/x" || x.ReadinessRevision < 1 || x.ClosedAt != nil || x.Cancelled {
		t.Fatalf("X must be an open, selected remedy in the release gap: %+v", x)
	}
	if x.Ready || x.LaunchReady || x.Attempt != "" {
		t.Errorf("X escaped while B's release is closed and its launch has no end proof: %+v", x)
	}
	request := uuid.NewString()
	take := f.call(t, http.MethodPost, "/tasks/x/take", f.daemon, takeTaskBody(f.team, request, x.ReadinessRevision))
	requireRefused(t, take, http.StatusConflict, "RUN_REPORT_CONFLICT")
	after := read()
	if got := taskSlotIn(t, after, "x"); got.Attempt != "" || after.Revision != gap.Revision {
		t.Errorf("the take during B's release committed custody or changed the workflow revision: X=%+v before=%d after=%d",
			got, gap.Revision, after.Revision)
	}
	if rows := countRows(t, f.database, `select count(*) from workflow_task_take_requests where issue_key = $1 and request_id = $2`,
		f.issue.Key, request); rows != 0 {
		t.Errorf("the refused take committed %d request rows for X", rows)
	}
}

func TestDefectRemedyCannotConfirmAfterAddingUnfinishedTask(t *testing.T) {
	f, defect := newRemedyCustodyFixture(t)
	originalPlan := selectRemedyCustodyPlan(t, f, defect, 2)
	read := func(plan string) workflowstore.TaskWorkflow {
		t.Helper()
		return readRemedyCustodyWorkflow(t, f, f.daemon, plan, defect)
	}
	before := read(originalPlan)
	x := taskSlotIn(t, before, "x")
	if x.Key != "default/x" || !x.Ready || x.Attempt != "" || x.ReadinessRevision < 1 {
		t.Fatalf("X must be ready to take before B is added: %+v", x)
	}
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take X before adding B", f.call(t, http.MethodPost,
		"/tasks/x/take", f.daemon, takeTaskBody(f.team, uuid.NewString(), x.ReadinessRevision)), http.StatusOK))
	if grant.Task != x.Key || grant.Attempt == "" || grant.TeamRun != f.team {
		t.Fatalf("take returned the wrong grant for X: %+v", grant)
	}
	taken := read(originalPlan)
	original := taskAttemptIn(t, taken, grant.Attempt)
	if !taskSlotIn(t, taken, "x").LaunchReady || !original.Current || original.PlanID != originalPlan ||
		original.TaskKey != grant.Task || original.TeamRun != f.team || original.TeamProject != legionProjectOf(f.issue.Key) ||
		original.Definition.FixesDefect != defect.Receipt || len(original.Inputs) != 0 || len(original.Launches) != 0 {
		t.Fatalf("X must hold its original launch-ready grant with no launch: %+v", original)
	}

	changedPlan := selectRemedyCustodyPlan(t, f, defect, 3, map[string]any{"id": "b", "role": "reviewer"})
	changed := read(changedPlan)
	b := taskSlotIn(t, changed, "b")
	x = taskSlotIn(t, changed, "x")
	if b.Key != "default/b" || !b.Ready || b.Attempt != "" || b.ClosedAt != nil || b.Cancelled ||
		x.Key != grant.Task || x.Attempt != grant.Attempt || x.TeamRun != grant.TeamRun || x.ReadinessRevision < 1 ||
		x.ClosedAt != nil || x.Cancelled || x.ReleaseRequired {
		t.Fatalf("the plan must add unfinished B and retain X's original custody: B=%+v X=%+v", b, x)
	}
	if x.LaunchReady {
		t.Errorf("X remained launch-ready after the selected plan added unfinished B: %+v", x)
	}
	worker := f.worker(t, "session-remedy-x")
	binding := report.Binding{TeamRun: f.team, Session: worker.Token, BindingID: uuid.NewString(),
		Repository: settlementRepo, Revision: taskWorkflowHead, ReadinessRevision: x.ReadinessRevision}
	path := "/runs/" + grant.Attempt + "/launches/1" + durableReportBind
	confirm := f.call(t, http.MethodPut, path, f.daemon, binding)
	requireRefused(t, confirm, http.StatusConflict, "RUN_REPORT_CONFLICT")
	after := read(changedPlan)
	kept := taskAttemptIn(t, after, grant.Attempt)
	if !kept.Current || kept.PlanID != originalPlan || kept.TaskKey != grant.Task || kept.TeamRun != grant.TeamRun ||
		kept.TeamProject != original.TeamProject || kept.TeamIssue != original.TeamIssue ||
		kept.Definition.FixesDefect != defect.Receipt || len(kept.Inputs) != 0 || kept.Report != nil || len(kept.Launches) != 0 ||
		taskSlotIn(t, after, "x").Attempt != grant.Attempt || after.Revision != changed.Revision {
		t.Errorf("the refused launch changed X's saved grant, wrote a launch or advanced the workflow: %+v", kept)
	}
	if t.Failed() {
		return
	}

	controlPlan := selectRemedyCustodyPlan(t, f, defect, 4)
	unblocked := taskSlotIn(t, read(controlPlan), "x")
	if unblocked.Attempt != grant.Attempt || !unblocked.LaunchReady {
		t.Fatalf("removing unfinished B must allow the same X to launch: %+v", unblocked)
	}
	binding.ReadinessRevision = unblocked.ReadinessRevision
	accepted := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the same X launch after removing B",
		f.call(t, http.MethodPut, path, f.daemon, binding), http.StatusOK))
	wantPlacement := report.Placement{Workspace: "issue", PlaceKey: f.issue.Key, Repository: settlementRepo, Revision: taskWorkflowHead}
	if accepted.Placement == nil || *accepted.Placement != wantPlacement || accepted.ReportWriteRoute != report.DurableWriteRoute {
		t.Fatalf("positive control did not confirm X's original scope: %+v", accepted)
	}
	launched := taskAttemptIn(t, read(controlPlan), grant.Attempt)
	launch := launched.LatestLaunch()
	if len(launched.Launches) != 1 || launch == nil || launch.Number != 1 || launch.Session != worker.Token ||
		launch.ReadinessRevision != binding.ReadinessRevision || launch.Placement == nil || *launch.Placement != wantPlacement {
		t.Fatalf("positive control did not commit the exact launch for X: %+v", launched)
	}
}

func newRemedyCustodyFixture(t *testing.T) (taskSettlementFixture, report.TaskDefect) {
	t.Helper()
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	join := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-remedy-joiner")
	work := f.reportFor(t, join, f.confirmAt(t, join, joiner, taskWorkflowHead), joiner, report.Facts{
		Summary: "Joined the delivered work", Verdict: "pass", Commit: taskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-remedy-reviewer")
	binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
	before := f.workflow(t)
	requireNativeMergeKept(t, "before the review", before, join, work.ID)
	if !work.ForLaunch(f.issue.Key, join, 1, joiner.Token) || len(before.Defects) != 0 ||
		!slices.Equal(taskAttemptIn(t, before, review).Inputs, []report.AttemptInput{{Attempt: join, Attests: true}}) {
		t.Fatalf("fixture needs A's exact delivered report and a reviewer attesting only A: report=%+v workflow=%+v", work, before)
	}
	failure := report.Facts{Summary: "Review found a defect in delivered A", Verdict: "fail", Commit: taskWorkflowHead,
		Body: "{}", FailedTasks: []string{"join"}}
	receipt := f.reportFor(t, review, binding, reviewer, failure)
	defect := report.TaskDefect{Attempt: join, Receipt: receipt.ID}
	after := f.workflow(t)
	requireNativeMergeKept(t, "after the review", after, join, work.ID)
	reviewed := taskAttemptIn(t, after, review)
	if !receipt.ForLaunch(f.issue.Key, review, 1, reviewer.Token) || !receipt.Facts.SameAs(failure) ||
		!slices.Equal(after.Defects, []report.TaskDefect{defect}) || !reviewed.PassStands ||
		reviewed.Report == nil || reviewed.Report.ID != receipt.ID {
		t.Fatalf("fixture needs the exact persisted defect on A and a finished review: receipt=%+v attempt=%+v defects=%+v",
			receipt, reviewed, after.Defects)
	}
	return f, defect
}

func selectRemedyCustodyPlan(t *testing.T, f taskSettlementFixture, defect report.TaskDefect, generation int, other ...map[string]any) string {
	t.Helper()
	id := uuid.NewString()
	tasks := []map[string]any{joinedTask(), reviewOfJoin("review"), {"id": "x", "role": "reviewer", "fixes_defect": defect.Receipt}}
	wantStatus(t, "select the remedy plan", f.call(t, http.MethodPut, "/plans/"+id, f.daemon, map[string]any{
		"source": "default", "generation": generation, "tasks": append(tasks, other...),
	}), http.StatusOK)
	return id
}

func readRemedyCustodyWorkflow(t *testing.T, f taskSettlementFixture, caller tourCaller, plan string, defect report.TaskDefect) workflowstore.TaskWorkflow {
	t.Helper()
	view := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the original issue's workflow",
		f.call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK))
	if view.TaskWorkflow == nil || view.TaskWorkflow.Issue != f.issue.Key || view.Plan == nil || view.Plan.ID != plan ||
		!slices.ContainsFunc(view.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == "x" && task.FixesDefect == defect.Receipt }) ||
		!slices.Equal(view.Defects, []report.TaskDefect{defect}) || !taskAttemptIn(t, *view.TaskWorkflow, defect.Attempt).Delivered {
		t.Fatalf("workflow must select plan %s for the original issue %s with X fixing A's persisted defect %+v: %+v",
			plan, f.issue.Key, defect, view)
	}
	return *view.TaskWorkflow
}
