package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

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
		waiting, openRetro, pendingMerge bool
	}{
		{name: "a current task is unfinished and another waits", waiting: true},
		{name: "only the generated retro is unfinished", openRetro: true},
		{name: "a standing result still needs its separate merge", pendingMerge: true},
		{name: "control: every current task finished"},
	} {
		t.Run(test.name, func(t *testing.T) {
			const repo = mergewindowtest.Repo
			const pendingPull = settlementPull + 1
			current := []map[string]any{joinedTask(), reviewOfJoin("review")}
			if test.waiting {
				current = append(current,
					map[string]any{"id": "c", "role": "reviewer"},
					map[string]any{"id": "w", "role": "reviewer", "needs": []string{"c"}})
			}
			if test.pendingMerge {
				current = append(current, map[string]any{"id": "pending", "role": "implementer", "merges": true})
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
			if test.openRetro {
				before := f.workflow(t)
				retro = takeGeneratedRolesTask(t, f, readyGeneratedRoleFor(t, before, "retro", taskSlotIn(t, before, "join").Key))
				retroWorker = f.worker(t, "session-next-change-retro")
				retroBinding = f.confirm(t, retro, f.team, retroWorker)
			}
			late := f.reportReview(t, review, binding, reviewer, "fail")
			closeReportedTask(t, f, "review", review)
			var pending string
			if test.pendingMerge {
				f.serveTaskPullIdentity(repo, pendingPull)
				writeHead(t, f.database, repo, pendingPull, lifecycleNextHead, "open", f.issue.Key)
				verifyFixturePullRepository(t, f.database, repo, pendingPull)
				seedExec(t, f.database, "complete attribution of the open pull", `
					update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, repo, pendingPull)
				pending = f.take(t, "pending", f.team)
				worker := f.worker(t, "session-merge-still-pending")
				f.reportFor(t, pending, f.confirm(t, pending, f.team, worker), worker, report.Facts{
					Summary: "Ready to merge", Body: "{}", Commit: lifecycleNextHead,
					PullRequest: &report.ResultPullRequest{Repository: repo, Number: pendingPull},
				})
			}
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
					held.Launches[0].Session != retroWorker.Token || !slices.Equal(held.Inputs, []report.AttemptInput{{Attempt: joined}}) {
					t.Fatalf("the defect must leave the post-merge retro running with its original producer: %+v", held)
				}
				if reviewSlot := taskSlotIn(t, recorded, "review"); reviewSlot.ClosedAt == nil {
					t.Fatalf("the reported review must be closed before measuring the retro: %+v", reviewSlot)
				}
			}
			if test.pendingMerge {
				if work := taskAttemptIn(t, recorded, pending); !work.PassStands || work.Delivered {
					t.Fatalf("an ordinary task must have a standing report and an undelivered pull: %+v", work)
				}
			}
			f.setPlan(t, append(slices.Clone(current), map[string]any{"id": "x", "role": "reviewer", "fixes_defect": late.ID})...)
			x := taskSlotIn(t, f.workflow(t), "x")
			t.Logf("after the next change: x ready %t, launch-ready %t, attempt %q", x.Ready, x.LaunchReady, x.Attempt)
			if test.waiting || test.openRetro || test.pendingMerge {
				if x.Ready || x.LaunchReady || x.Attempt != "" {
					t.Errorf("the next change became ready before the current task finished: %+v", x)
				}
			} else if !x.Ready {
				t.Errorf("control: with every current task finished the next change is not ready: %+v", x)
			}
			if test.openRetro {
				f.reportFor(t, retro, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the delivered work"})
				ready := taskSlotIn(t, f.workflow(t), "x")
				if !ready.Ready || ready.Attempt != "" {
					t.Errorf("the original retro's report must make the next change ready: %+v", ready)
				}
			}
			if test.pendingMerge {
				writeKnownMergeOnBase(t, f.database, repo, pendingPull, lifecycleNextHead, f.issue.Key, "main", strings.Repeat("e", 40))
				verifyFixturePullRepository(t, f.database, repo, pendingPull)
				after := f.workflow(t)
				if !taskAttemptIn(t, after, pending).Delivered || !taskSlotIn(t, after, "x").Ready {
					t.Fatal("the original task's protected delivery must make the next change ready")
				}
			}
		})
	}
}

func TestPreMergeRetroHoldsTheNextChangeAfterDelivery(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t)
	current := []map[string]any{joinedTask(), reviewOfJoin("review")}
	selectPlan := func(tasks []map[string]any) {
		t.Helper()
		wantStatus(t, "select the plan with production verification", f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon,
			map[string]any{"source": "default", "generation": 1, "production_check_role": "tester", "tasks": tasks}), http.StatusOK)
	}
	selectPlan(current)
	writeTaskCarryHead(t, f, settlementRepo, taskWorkflowHead, "")
	seedExec(t, f.database, "make the producer UUID sort after the reviewer UUID", `
		alter table workflow_task_attempts alter column id set default 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid`)
	join := f.take(t, "join", f.team)
	seedExec(t, f.database, "restore the attempt UUID default", `
		alter table workflow_task_attempts alter column id set default gen_random_uuid()`)
	joiner := f.worker(t, "session-pre-merge-retro-joiner")
	f.reportFor(t, join, f.confirmAt(t, join, joiner, taskWorkflowHead), joiner, report.Facts{
		Summary: "Joined work", Commit: taskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-pre-merge-retro-reviewer")
	pass := f.reportReview(t, review, f.confirmAt(t, review, reviewer, taskWorkflowHead), reviewer, "pass")
	before := f.workflow(t)
	joined := taskAttemptIn(t, before, join)
	if standing := taskAttemptIn(t, before, review); joined.Delivered || !standing.PassStands ||
		standing.Report == nil || standing.Report.ID != pass.ID || !slices.Contains(standing.Independent, joined.TaskKey) {
		t.Fatalf("the open pull must have a standing independent review: join=%+v review=%+v", joined, standing)
	}
	retro := takeGeneratedRolesTask(t, f, readyGeneratedRoleFor(t, before, "retro", joined.TaskKey))
	retroWorker := f.worker(t, "session-pre-merge-retro")
	retroBinding := f.confirmAt(t, retro, retroWorker, taskWorkflowHead)
	wantInputs := []report.AttemptInput{{Attempt: review}, {Attempt: join}}
	if held := taskAttemptIn(t, f.workflow(t), retro); !held.Current || held.Report != nil ||
		held.LatestLaunch() == nil || held.LatestLaunch().Session != retroWorker.Token ||
		!slices.Equal(held.Inputs, wantInputs) {
		t.Fatalf("the bound retro must save the reviewer UUID before the producer UUID: %+v", held)
	}

	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
	delivered := f.workflow(t)
	if !taskAttemptIn(t, delivered, join).Delivered {
		t.Fatal("the original join did not reach protected delivery")
	}
	production := takeGeneratedRolesTask(t, f, readyGeneratedRoleFor(t, delivered, "tester", joined.TaskKey))
	tester := f.worker(t, "session-pre-merge-retro-production")
	defect := f.reportFor(t, production, f.confirmAt(t, production, tester, mergeCommit), tester, report.Facts{
		Summary: "Production check found a defect", Body: "{}", Verdict: "fail", Commit: mergeCommit, FailedTasks: []string{"join"},
	})
	selectPlan(append(slices.Clone(current), map[string]any{"id": "fix", "role": "reviewer", "fixes_defect": defect.ID}))
	during := f.workflow(t)
	if !slices.Contains(during.Defects, report.TaskDefect{Attempt: join, Receipt: defect.ID}) {
		t.Fatalf("the production failure did not record the delivered join's defect: %+v", during.Defects)
	}
	if held := taskAttemptIn(t, during, retro); !held.Current || held.Report != nil || !slices.Equal(held.Inputs, wantInputs) {
		t.Fatalf("delivery and defect selection must preserve the original retro and its inputs: %+v", held)
	}
	heldFix := taskSlotIn(t, during, "fix")
	if heldFix.Ready || heldFix.LaunchReady || heldFix.Attempt != "" {
		t.Fatalf("the next change became ready before the pre-merge retro reported: %+v", heldFix)
	}
	wantStatus(t, "refuse the corrective take before the original retro reports", f.call(t, http.MethodPost, "/tasks/fix/take",
		f.daemon, takeTaskBody(f.team, uuid.NewString(), heldFix.ReadinessRevision)), http.StatusConflict)
	f.reportFor(t, retro, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the delivered work"})
	fix := f.take(t, "fix", f.team)
	f.confirmRevision(t, fix, f.worker(t, "session-pre-merge-retro-fix"), taskWorkflowHead)
}

func readyGeneratedRoleFor(t *testing.T, workflow workflowstore.TaskWorkflow, role, serves string) workflowstore.TaskSlot {
	t.Helper()
	for _, slot := range workflow.Tasks {
		if slot.Role == role && slot.Serves != nil && *slot.Serves == serves && slot.Ready {
			return slot
		}
	}
	t.Fatalf("no ready generated %s serves %s: %+v", role, serves, workflow.Tasks)
	return workflowstore.TaskSlot{}
}

func TestARemedyRetroDoesNotHoldAnotherTaskOfTheSameRemedy(t *testing.T) {
	t.Parallel()
	f, defect := newRemedyCustodyFixture(t)
	const generation = 2
	tasks := []map[string]any{joinedTask(), reviewOfJoin("review"),
		{"id": "x", "role": "reviewer", "fixes_defect": defect.Receipt},
		{"id": "fix", "role": "implementer", "merges": true, "fixes_defect": defect.Receipt},
	}
	selectPlan := func() {
		t.Helper()
		planID := uuid.NewString()
		wantStatus(t, "select the remedy plan with production verification", f.call(t, http.MethodPut, "/plans/"+planID, f.daemon,
			map[string]any{"source": "default", "generation": generation, "production_check_role": "tester", "tasks": tasks}), http.StatusOK)
		view := decodeBody[report.IssueWorkflowSnapshot](t, wantStatus(t, "read the selected remedy plan",
			f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
		if got := view.Plan; got == nil || got.ID != planID || got.Generation != generation {
			t.Fatalf("the new remedy plan must be selected in generation %d: %+v", generation, got)
		}
	}
	selectPlan()
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	const fixPull = settlementPull + 1
	head, merge := lifecycleNextHead, strings.Repeat("d", 40)
	f.serveTaskPullIdentity(settlementRepo, fixPull)
	recordPull := func(state string) {
		t.Helper()
		if state == "open" {
			writeHead(t, f.database, settlementRepo, fixPull, head, "open", f.issue.Key)
		} else {
			writeKnownMergeOnBase(t, f.database, settlementRepo, fixPull, head, f.issue.Key, "main", merge)
		}
		verifyFixturePullRepository(t, f.database, settlementRepo, fixPull)
		seedExec(t, f.database, "complete attribution of the corrective pull", `
			update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, settlementRepo, fixPull)
	}
	recordPull("open")
	fix := f.take(t, "fix", f.team)
	worker := f.worker(t, "session-first-fix")
	f.reportFor(t, fix, f.confirm(t, fix, f.team, worker), worker, report.Facts{
		Summary: "Delivered part of the repair", Body: "{}", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: fixPull},
	})
	recordPull("merged")
	delivered := f.workflow(t)
	if !taskAttemptIn(t, delivered, fix).Delivered || !taskSlotIn(t, delivered, "x").Ready {
		t.Fatal("the first fix must deliver while the other corrective task is ready")
	}
	fixKey := taskAttemptIn(t, delivered, fix).TaskKey
	retro := takeGeneratedRolesTask(t, f, readyGeneratedRoleFor(t, delivered, "retro", fixKey))
	retroWorker := f.worker(t, "session-corrective-retro")
	retroBinding := f.confirm(t, retro, f.team, retroWorker)
	production := takeGeneratedRolesTask(t, f, readyGeneratedRoleFor(t, f.workflow(t), "tester", fixKey))
	tester := f.worker(t, "session-corrective-production")
	failure := f.reportFor(t, production, f.confirm(t, production, f.team, tester), tester, report.Facts{
		Summary: "Production check found a defect in the delivered fix", Body: "{}", Verdict: "fail", Commit: merge, FailedTasks: []string{"fix"},
	})
	tasks = append(tasks, map[string]any{"id": "follow-up", "role": "reviewer", "fixes_defect": failure.ID})
	selectPlan()
	during := f.workflow(t)
	if failure.ID == defect.Receipt || !slices.Contains(during.Defects, report.TaskDefect{Attempt: fix, Receipt: failure.ID}) {
		t.Fatalf("the production check must record a distinct defect on the first fix: %+v", during.Defects)
	}
	if held := taskAttemptIn(t, during, retro); !held.Current || held.Report != nil || len(held.Launches) != 1 {
		t.Fatalf("before taking the second fix the original retro must still be running: %+v", held)
	}
	if next := taskSlotIn(t, during, "x"); !next.Ready || next.Attempt != "" {
		t.Fatalf("the first fix's retro delayed the other task for the same defect: %+v", next)
	}
	next := f.take(t, "x", f.team)
	sibling := f.worker(t, "session-second-fix")
	siblingBinding := f.confirmRevision(t, next, sibling, taskWorkflowHead)
	f.reportReview(t, next, siblingBinding, sibling, "pass")
	if slot := taskSlotIn(t, f.workflow(t), "follow-up"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("the next remedy started while the earlier remedy's retro was unfinished: %+v", slot)
	}
	f.reportFor(t, retro, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the first fix"})
	followUp := f.take(t, "follow-up", f.team)
	f.confirmRevision(t, followUp, f.worker(t, "session-subsequent-remedy"), taskWorkflowHead)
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

func TestEarlierRetroPreservesTheBoundCorrectiveLaunchAndWait(t *testing.T) {
	t.Parallel()
	f, defect := newRemedyCustodyFixture(t)
	selectRemedyCustodyPlan(t, f, defect, 2, map[string]any{"id": "y", "role": "reviewer", "fixes_defect": defect.Receipt})
	before := f.workflow(t)
	source := taskAttemptIn(t, before, defect.Attempt)
	i := slices.IndexFunc(before.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "retro" && slot.Serves != nil && *slot.Serves == source.TaskKey
	})
	if i < 0 || !before.Tasks[i].Ready || before.Tasks[i].Attempt != "" {
		t.Fatalf("setup must leave the delivered task's retro ready and untaken: %+v", before.Tasks)
	}
	retro := before.Tasks[i]
	x, y := taskSlotIn(t, before, "x"), taskSlotIn(t, before, "y")
	if !x.Ready || x.Attempt != "" || !y.Ready || y.Attempt != "" {
		t.Fatalf("both corrective tasks must be ready before the retro is taken: x=%+v y=%+v", x, y)
	}

	attempt := f.take(t, "x", f.team)
	worker := f.worker(t, "session-corrective-wait")
	binding := f.confirmRevision(t, attempt, worker, taskWorkflowHead)
	waitID := uuid.NewString()
	declaration := report.TaskWaitDeclaration{
		TaskWaitProof: report.TaskWaitProof{
			Task: x.Key, Attempt: attempt, Launch: 1, Session: worker.Token, TeamRun: f.team, BindingID: binding,
		},
		WaitingOn: "a timed review check",
		WakeAt:    f.served.clock().Now().UTC().Truncate(time.Microsecond).Add(time.Hour),
	}
	wantStatus(t, "declare the bound corrective launch's timed wait",
		f.call(t, http.MethodPut, "/workflow/waits/"+waitID, f.daemon, workflowWaitRequest{TaskWait: &declaration}), http.StatusOK)

	checkCorrection := func(when string) {
		t.Helper()
		request := f.requestFor(t, http.MethodGet, "/runs/"+attempt+"/launches/1?task=x", f.daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", worker.Token)
		request.Header.Set("X-Dispatch-Task-Team", f.team)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		if reply := f.serve(request); reply.Code != http.StatusOK {
			t.Errorf("%s: bound corrective eligibility returned %d %s, want 200", when, reply.Code, reply.Body)
		} else if !decodeBody[report.TaskLaunchEligibility](t, reply).Eligible {
			t.Errorf("%s: Dispatch did not mark the original corrective launch eligible", when)
		}
		view := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the corrective task's timed wait",
			f.call(t, http.MethodGet, "/workflow", f.daemon, nil), http.StatusOK))
		i := slices.IndexFunc(view.People.Waits, func(wait workflowstore.WorkflowWait) bool { return wait.ID == waitID })
		if i < 0 {
			t.Errorf("%s: workflow omitted corrective wait %s", when, waitID)
			return
		}
		entry := view.People.Waits[i]
		wait := entry.TaskWait
		if !entry.Current || wait == nil || !wait.Current || wait.EndedAt != nil || wait.Attempt != attempt ||
			wait.Task != x.Key || wait.Launch != 1 || wait.Session != worker.Token ||
			wait.WaitingOn != declaration.WaitingOn || !wait.WakeAt.Equal(declaration.WakeAt) {
			t.Errorf("%s: corrective wait must remain current for the original launch and deadline: %+v", when, wait)
		}
	}
	checkCorrection("before the earlier retro took custody")
	if t.Failed() {
		t.FailNow()
	}

	retroAttempt := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), retro.ID))
	retroWorker := f.worker(t, "session-earlier-retro")
	retroBinding := f.confirm(t, retroAttempt, f.team, retroWorker)
	during := f.workflow(t)
	if held := taskAttemptIn(t, during, retroAttempt); !held.Current || held.Report != nil ||
		!slices.Equal(held.Inputs, []report.AttemptInput{{Attempt: defect.Attempt}}) {
		t.Fatalf("the earlier retro must hold the delivered producer without a report: %+v", held)
	}
	checkCorrection("after the earlier retro took custody")
	y = taskSlotIn(t, during, "y")
	requireRefused(t, f.call(t, http.MethodPost, "/tasks/y/take", f.daemon,
		takeTaskBody(f.team, uuid.NewString(), y.ReadinessRevision)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	f.reportFor(t, retroAttempt, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the earlier delivery"})
	if after := taskSlotIn(t, f.workflow(t), "y"); !after.Ready || after.Attempt != "" {
		t.Errorf("finishing the earlier retro must make the untaken correction ready: %+v", after)
	}
}
