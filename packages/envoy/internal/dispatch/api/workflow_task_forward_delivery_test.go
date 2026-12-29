package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskDeliveryNeedsTheExactForwardedHeadAndProtectedBase(t *testing.T) {
	for _, tc := range []struct {
		name, mergeBase string
		wrongHead       bool
		wantDelivered   bool
		releaseProducer bool
	}{
		{name: "carried head on protected base", mergeBase: "main", wantDelivered: true},
		{name: "retained carried head on protected base", mergeBase: "main", wantDelivered: true, releaseProducer: true},
		{name: "carried head on intermediate base", mergeBase: "integration"},
		{name: "different head on protected base", mergeBase: "main", wrongHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"),
				map[string]any{"id": "downstream", "role": "implementer", "needs": []string{"join"}})
			h := mergewindowtest.NewHarness(t, f.database)
			const repo, pull = mergewindowtest.Repo, 70
			f.serveTaskPullIdentity(repo, pull)
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			reported := h.Origin.SHA("p11")
			writeHead(t, f.database, repo, pull, reported, "open", f.issue.Key)
			verifyFixturePullRepository(t, f.database, repo, pull)

			finish := func(task, session, body string) (string, string) {
				t.Helper()
				attempt := f.take(t, task, f.team)
				worker := f.worker(t, session)
				binding := uuid.NewString()
				wantStatus(t, "bind exact repository and report head", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
					"team_run": f.team, "session": session, "agent_key": session, "binding_id": binding,
					"repository": repo, "pull_request": pull, "revision": reported, "readiness_revision": f.launchRevision(t, attempt),
				}), http.StatusOK)
				f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Completed " + task, Verdict: "pass", Commit: reported, Body: body})
				return attempt, binding
			}
			producer, producerBinding := finish("join", "session-joiner", "")
			finish("review", "session-reviewer", "{}")
			if tc.releaseProducer {
				path := "/tasks/join/release/"
				closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the exact reporting launch before merge",
					f.call(t, http.MethodPost, path+"close", f.daemon, map[string]string{"team_run": f.team, "attempt": producer}), http.StatusOK))
				if !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: producer, Number: 1}}) {
					t.Fatalf("release named the wrong process: %+v", closed)
				}
				open := func(ends []workflowstore.LaunchEnd) *httptest.ResponseRecorder {
					return f.call(t, http.MethodPost, path+"open", f.daemon, map[string]any{
						"team_run": f.team, "release_id": closed.ReleaseID, "ended": ends,
					})
				}
				wantStatus(t, "refuse a launch list without the retained process binding",
					open(closed.Launches), http.StatusConflict)
				ended := slices.Clone(closed.Launches)
				ended[0].BindingID = producerBinding
				wantStatus(t, "release after the exact reporting process ends", open(ended), http.StatusOK)
				if slot := taskSlotIn(t, f.workflow(t), "join"); slot.Attempt != "" || slot.ClosedAt != nil {
					t.Fatalf("the fixture did not release the completed work: %+v", slot)
				}
			}
			work := h.Origin.Clone(t)
			base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance main", map[string]string{"base.txt": "base work\n"})
			h.Origin.Git(t, work, "checkout", "--quiet", "--detach", reported)
			h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
			carried := h.Origin.Git(t, work, "rev-parse", "HEAD")
			h.Origin.Push(t, work, carried)
			writeHead(t, f.database, repo, pull, carried, "open", f.issue.Key)
			verifyFixturePullRepository(t, f.database, repo, pull)
			h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, repo)
			deps := f.served.deps
			deps.GitHub = h.GitHubClient()
			gate := NewGateReader(deps, h.Evaluator.Worker)
			decision, err := gate.ResultsAt(t.Context(), f.issue.Key, carried, repo, base, pull)
			if err != nil || !decision.Read || !decision.AcceptancePassed || len(decision.Failing) != 0 {
				t.Fatalf("the existing merge gate refused the real forward proof for %s: %+v %v", carried, decision, err)
			}
			if open := f.workflow(t); taskAttemptIn(t, open, producer).Delivered || taskSlotIn(t, open, "downstream").Ready {
				t.Fatalf("a gate pass marked the open pull request as delivered: %+v", open)
			}

			landedHead := carried
			if tc.wrongHead {
				landedHead = h.Origin.Commit(t, work, carried, "ordinary edit", map[string]string{"own.txt": "unreviewed\n"})
				h.Origin.Push(t, work, landedHead)
				writeHead(t, f.database, repo, pull, landedHead, "open", f.issue.Key)
				verifyFixturePullRepository(t, f.database, repo, pull)
				rejected, err := gate.ResultsAt(t.Context(), f.issue.Key, landedHead, repo, base, pull)
				if err != nil || !slices.Contains(rejected.Failing, "task_delivery_head") {
					t.Fatalf("gate failed to distinguish an ordinary descendant from a forward merge: %+v %v", rejected, err)
				}
			}
			h.Origin.Git(t, work, "checkout", "--quiet", "--detach", base)
			h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", landedHead)
			merge := h.Origin.Git(t, work, "rev-parse", "HEAD")
			when := time.Now()
			repositoryID, pullID := testPullIDs(repo, pull)
			if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
				Repo: repo, Number: pull, HeadSHA: landedHead, HeadRef: "legion/" + f.issue.Key, BaseRef: tc.mergeBase,
				PullRepositoryID: repositoryID, PullRequestID: pullID,
				IssueKey: &f.issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "merged", MergeCommitSHA: merge,
				MergedAt: &when, EventAt: &when, CheckedAt: &when, VerifiedHeadRepository: repo,
			}); err != nil {
				t.Fatal(err)
			}
			snapshot := f.workflow(t)
			merged := slices.IndexFunc(snapshot.PullRequests, func(got workflowstore.TaskPull) bool {
				return got.Repository == repo && got.Number == pull && got.Head == landedHead && got.Merge == merge && got.Base == tc.mergeBase && got.State == "merged"
			})
			if merged < 0 || snapshot.PullRequests[merged].Protected != (tc.mergeBase == "main") {
				t.Fatalf("the snapshot did not read the exact stored merge or its protection: %+v", snapshot.PullRequests)
			}
			attempt := taskAttemptIn(t, snapshot, producer)
			downstream := taskSlotIn(t, snapshot, "downstream")
			if attempt.Delivered != tc.wantDelivered || downstream.Ready != tc.wantDelivered || attempt.Report.Commit != reported {
				t.Fatalf("eligibility and delivery after observed merge are %t/%t, want %t; report=%s carried=%s merged=%+v", downstream.Ready, attempt.Delivered, tc.wantDelivered, attempt.Report.Commit, carried, snapshot.PullRequests[merged])
			}
		})
	}
}

func TestTaskCarryRechecksStandingEvidenceUnderTheIssueLock(t *testing.T) {
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	join := joinedTask()
	join["needs"] = []string{"work"}
	f := newTaskSettlementFixture(t, work, join, map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	h := mergewindowtest.NewHarness(t, f.database)
	const repo = mergewindowtest.Repo
	const firstHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const secondHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	f.serveTaskPullIdentity(repo, settlementPull)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
	writeTaskCarryHead(t, f, repo, taskWorkflowHead, "")
	input := f.take(t, "work", f.team)
	implementer := f.worker(t, "session-implementer")
	f.reportFor(t, input, f.confirm(t, input, f.team, implementer), implementer,
		report.Facts{Summary: "Made the input", Commit: taskWorkflowHead, Body: "{}"})
	joined := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	receipt := f.reportFor(t, joined, f.confirm(t, joined, f.team, worker), worker,
		report.Facts{Summary: "Joined its input", Commit: taskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: repo, Number: settlementPull}})
	gate := NewGateReader(f.served.deps, nil)
	carries := func(head string, want bool) {
		t.Helper()
		writeTaskCarryHead(t, f, repo, head, "")
		// The evidence names the receipt as deciding. Only the recheck under the issue lock can
		// refuse it once a failed input leaves the report standing no longer.
		err := gate.recordTaskCarry(t.Context(), f.issue.Key, repo, settlementPull, h.Origin.SHA("main"), head,
			joinedCarryEvidence(t, gate, f.issue.Key, receipt.ID), true)
		if err != nil && (want || !errors.Is(err, errReportStale)) {
			t.Fatal(err)
		}
		var got bool
		if err := f.database.Pool.QueryRow(t.Context(), `select exists(select 1 from workflow_task_carried_heads
			where issue_key = $1 and receipt_id = $2 and head_sha = $3)`, f.issue.Key, receipt.ID, head).Scan(&got); err != nil || got != want {
			t.Fatalf("carry of %s at %s = %t, want %t: %v", receipt.ID, head, got, want, err)
		}
	}
	carries(firstHead, true)
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	f.reportReview(t, review, f.confirm(t, review, f.team, reviewer), reviewer, "fail")
	if got := taskAttemptIn(t, f.workflow(t), joined); !got.Current || got.PassStands {
		t.Fatalf("expected a selected but stale report after replacing its failed input: %+v", got)
	}
	carries(secondHead, false)
}

func TestTaskCarryKeepsAStoppedPassWhenItsInputsStillStand(t *testing.T) {
	workTask := map[string]any{"id": "work", "role": "implementer", "merges": false}
	join := joinedTask()
	join["needs"] = []string{"work"}
	review := reviewOfJoin("review")
	review["attests"] = []string{"work", "join"}
	f := newTaskSettlementFixture(t, workTask, join, review)
	h := mergewindowtest.NewHarness(t, f.database)
	const repo = mergewindowtest.Repo
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
	setIssueStatus(t, f.handler, f.issue.Key, "in_progress")
	reported := h.Origin.SHA("p11")
	writeTaskCarryHead(t, f, repo, reported, "")
	finish := func(task, session string, pull int, verdict, body string) report.Receipt {
		t.Helper()
		attempt := f.take(t, task, f.team)
		worker := f.worker(t, session)
		binding := uuid.NewString()
		wantStatus(t, "bind exact repository and report head", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
			"team_run": f.team, "session": session, "agent_key": session, "binding_id": binding,
			"repository": repo, "pull_request": pull, "revision": reported, "readiness_revision": f.launchRevision(t, attempt),
		}), http.StatusOK)
		return f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Completed " + task, Verdict: verdict, Commit: reported, Body: body})
	}
	input := finish("work", "session-implementer", 0, "", "{}")
	receipt := finish("join", "session-joiner", settlementPull, "pass", "")
	finish("review", "session-reviewer", settlementPull, "pass", "{}")
	// The work's report is a joined input of the delivery, so the decision reads GitHub's compare,
	// commits and trees for it (JoinedComponentPreserved and the protected merge candidate). The
	// harness's GitHub fake answers a compare with commits alone and no merge base, so those reads
	// go to Git in a clone of the origin, as in the other joined-delivery tests.
	work := h.Origin.Clone(t)
	transport := &joinedContentGitTransport{dir: work, env: h.Origin.Environment(), compared: make(map[[2]string]int)}
	deps := f.served.deps
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, name, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	transport.contentsToken = token
	gate := NewGateReader(deps, h.Evaluator.Worker)
	active, err := gate.ResultsAt(t.Context(), f.issue.Key, reported, repo, h.Origin.SHA("main"), settlementPull)
	if err != nil || !active.Read || !active.AcceptanceRequired || !active.AcceptancePassed || len(active.Failing) != 0 {
		t.Fatalf("the gate refused the active producer at its reported revision: %+v %v", active, err)
	}

	base := h.Origin.Commit(t, work, h.Origin.SHA("main"), "advance main", map[string]string{"base.txt": "base work\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", reported)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
	carried := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Push(t, work, carried)
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, repo)
	writeTaskCarryHead(t, f, repo, carried, "")
	hasCarry := func() bool {
		t.Helper()
		var carry bool
		if err := f.database.Pool.QueryRow(t.Context(), `select exists(select 1 from workflow_task_carried_heads
			where issue_key = $1 and receipt_id = $2 and repository = $3 and pull_request = $4
			  and base_ref = 'main' and base_sha = $5 and head_sha = $6)`, f.issue.Key, receipt.ID, repo, settlementPull, base, carried).Scan(&carry); err != nil {
			t.Fatalf("read the carry of %s at %s: %v", receipt.ID, carried, err)
		}
		return carry
	}
	if hasCarry() {
		t.Fatal("the updated head already has a carry before the stop")
	}

	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "the person stops the exact reporting attempt",
		f.call(t, http.MethodPost, "/tasks/join/release/close", tourPerson("alice"), map[string]string{
			"team_run": f.team, "attempt": receipt.Run,
		}), http.StatusOK))
	if closed.ClosedAt == nil || closed.ReleaseID == "" ||
		!slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: receipt.Run, Number: 1}}) {
		t.Fatalf("the stop did not identify the exact reporting launch: %+v", closed)
	}
	setIssueStatus(t, f.handler, f.issue.Key, "backlog")
	issueStatus := func() string {
		t.Helper()
		return decodeBody[model.Issue](t, wantStatus(t, "read the stopped issue",
			dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+f.issue.Key, nil, "alice"), http.StatusOK)).Status
	}
	stopped := f.workflow(t)
	stoppedSlot := taskSlotIn(t, stopped, "join")
	if status := issueStatus(); status != "backlog" || stoppedSlot.ClosedAt == nil || !stoppedSlot.ClosedAt.Equal(*closed.ClosedAt) ||
		stoppedSlot.ReleaseID != closed.ReleaseID || stoppedSlot.Attempt != receipt.Run || stoppedSlot.LaunchReady {
		t.Fatalf("the fixture did not stop the reporting attempt in backlog: status=%s slot=%+v", status, stoppedSlot)
	}
	if got := taskAttemptIn(t, stopped, receipt.Run); got.Current || !got.PassStands ||
		got.Report == nil || got.Report.ID != receipt.ID || got.Report.Commit != reported ||
		!slices.Equal(got.Inputs, []workflowstore.AttemptInput{{Attempt: input.Run}}) ||
		!taskAttemptIn(t, stopped, input.Run).PassStands {
		t.Fatalf("expected the stopped producer's exact report and input to still stand: %+v", got)
	}
	if hasCarry() {
		t.Fatal("the stop recorded a carry before the gate read the updated head")
	}

	decision, err := gate.ResultsAt(t.Context(), f.issue.Key, carried, repo, base, settlementPull)
	if err != nil || !decision.Read || !decision.AcceptanceRequired || !decision.AcceptancePassed || len(decision.Failing) != 0 {
		t.Fatalf("the gate refused the stopped producer's exact forward merge at %s: %+v %v", carried, decision, err)
	}
	if !hasCarry() {
		t.Fatalf("the gate did not record the stopped producer's carry for %s at %s", receipt.ID, carried)
	}
	after := f.workflow(t)
	slot := taskSlotIn(t, after, "join")
	attempt := taskAttemptIn(t, after, receipt.Run)
	if attempt.Current || slot.ClosedAt == nil || !slot.ClosedAt.Equal(*closed.ClosedAt) ||
		slot.ReleaseID != closed.ReleaseID || slot.Attempt != receipt.Run || slot.Ready || slot.LaunchReady {
		t.Errorf("the clean carry reopened the stopped attempt: current=%t slot=%+v", attempt.Current, slot)
	}
	if !attempt.PassStands || attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Commit != reported {
		t.Errorf("the clean carry did not preserve the original standing receipt: %+v", attempt)
	}
	if status := issueStatus(); status != "backlog" {
		t.Errorf("the clean carry moved the stopped issue to %s, want backlog", status)
	}
	if len(after.Attempts) != len(stopped.Attempts) || slices.ContainsFunc(after.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.LaunchReady
	}) {
		t.Errorf("the clean carry started or authorized a launch while stopped: attempts=%+v slots=%+v", after.Attempts, after.Tasks)
	}

	unproven := h.Origin.Commit(t, work, carried, "ordinary edit", map[string]string{"own.txt": "unreviewed\n"})
	h.Origin.Push(t, work, unproven)
	writeTaskCarryHead(t, f, repo, unproven, "")
	decision, err = gate.ResultsAt(t.Context(), f.issue.Key, unproven, repo, base, settlementPull)
	if err != nil || !decision.Read || decision.AcceptancePassed || !slices.Equal(decision.Failing, []string{"task_delivery_head"}) {
		t.Fatalf("the gate did not refuse the stopped producer's unproven revision at %s: %+v %v", unproven, decision, err)
	}
	var carry bool
	if err := f.database.Pool.QueryRow(t.Context(), `select exists(select 1 from workflow_task_carried_heads
		where issue_key = $1 and receipt_id = $2 and head_sha = $3)`, f.issue.Key, receipt.ID, unproven).Scan(&carry); err != nil || carry {
		t.Fatalf("carry for the unproven revision %s = %t, want false: %v", unproven, carry, err)
	}
}

// joinedCarryEvidence is the gate's evidence for the joined task's carry of receipt, read from
// the issue's current workflow snapshot.
func joinedCarryEvidence(t *testing.T, gate *GateReader, issue, receipt string) taskGateResult {
	t.Helper()
	snapshot, err := gate.s.readIssueWorkflow(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	w := snapshot.TaskWorkflow
	return taskGateResult{snapshot: w, sourceTask: "join", carried: []string{receipt},
		basis: w.EvidenceBasis(mergewindowtest.Repo, settlementPull, []string{receipt})}
}

func TestLateFailedTaskReportRecordsOnlyTheDeliveredDefect(t *testing.T) {
	checkLateTaskDefect(t, false)
}

func TestLateFailedTaskReportAfterCloseKeepsOnlyTheReceipt(t *testing.T) {
	checkLateTaskDefect(t, true)
}

func checkLateTaskDefect(t *testing.T, closeFirst bool) {
	t.Helper()
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	h := mergewindowtest.NewHarness(t, f.database)
	const repo = mergewindowtest.Repo
	head := h.Origin.SHA("p11")
	f.serveTaskPullIdentity(repo, settlementPull)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
	writeTaskCarryHead(t, f, repo, head, "")
	joined := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	original := f.reportFor(t, joined, f.confirm(t, joined, f.team, worker), worker,
		report.Facts{Summary: "Joined work", Commit: head, PullRequest: &report.ResultPullRequest{Repository: repo, Number: settlementPull}})
	readReceipt := func(receipt report.Receipt, caller tourCaller) report.Receipt {
		return decodeBody[report.Receipt](t, wantStatus(t, "read the exact receipt by ID",
			f.call(t, http.MethodGet, "/runs/"+receipt.Run+"/reports/"+receipt.ID, caller, nil), http.StatusOK))
	}
	beforeStop := readReceipt(original, worker)
	if beforeStop.ID != original.ID || beforeStop.Status != "accepted" {
		t.Fatalf("the original accepted result did not stand before stopping the review: %+v", beforeStop)
	}
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	binding := f.confirm(t, review, f.team, reviewer)
	if closeFirst {
		closeReportedTask(t, f, "review", review)
	}
	unmerged := f.workflow(t)
	if !slices.ContainsFunc(unmerged.PullRequests, func(p workflowstore.TaskPull) bool {
		return p.Repository == repo && p.Number == settlementPull && p.Head == head &&
			p.State == "open" && p.Merge == "" && !p.Protected
	}) {
		t.Fatalf("workflow did not read the exact open pull before delivery: %+v", unmerged.PullRequests)
	}
	if got := taskAttemptIn(t, unmerged, joined); got.Delivered {
		t.Fatalf("the open pull already delivered the joined attempt %s: %+v", joined, got)
	}
	work := h.Origin.Clone(t)
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", h.Origin.SHA("main"))
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", head)
	merge := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Push(t, work, merge)
	writeTaskCarryHead(t, f, repo, head, merge)
	merged := f.workflow(t)
	if !slices.ContainsFunc(merged.PullRequests, func(p workflowstore.TaskPull) bool {
		return p.Repository == repo && p.Number == settlementPull && p.Head == head && p.Merge == merge && p.State == "merged" && p.Protected
	}) {
		t.Fatalf("workflow did not read the exact protected merge %s of %s: %+v", merge, head, merged.PullRequests)
	}
	if got := taskAttemptIn(t, merged, joined); !got.Delivered {
		t.Fatalf("workflow did not attribute the protected merge %s to the joined attempt %s: %+v", merge, joined, got)
	}
	facts := report.Facts{Summary: "Found a defect in delivered work", Commit: head, Verdict: "fail", Body: "{}"}
	submit := func() report.Receipt {
		return decodeBody[report.Receipt](t, wantStatus(t, "record or replay the review's original failure",
			f.submit(t, review, binding, reviewer, facts), http.StatusOK))
	}
	late := submit()
	wantState := "accepted"
	var wantDefects []report.TaskDefect
	if closeFirst {
		wantState = "historical"
	} else {
		wantDefects = []report.TaskDefect{{Attempt: joined, Receipt: late.ID}}
		closeReportedTask(t, f, "review", review)
	}
	wantStatus(t, "retire the review's exact launch", f.call(t, http.MethodDelete,
		"/runs/"+review+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
	replay := submit()
	view := f.workflow(t)
	if late.ID == "" || late.Status != wantState || replay.ID != late.ID || replay.Status != wantState ||
		!replay.Facts.SameAs(facts) || !slices.Equal(view.Defects, wantDefects) ||
		len(view.FailureRounds) != 0 || len(view.Attempts) != 2 || taskSlotIn(t, view, "join").Attempt != joined {
		t.Fatalf("closing or replaying changed the authority of the late report: receipt=%+v replay=%+v workflow=%+v", late, replay, view)
	}
	if stored := readReceipt(original, worker); !reflect.DeepEqual(stored, beforeStop) {
		t.Fatalf("retiring the review changed the original accepted result from %+v to %+v", beforeStop, stored)
	}
	if stored := readReceipt(late, reviewer); !reflect.DeepEqual(stored, late) {
		t.Fatalf("the named review receipt changed after retirement and replay: before %+v, after %+v", late, stored)
	}
	observed := taskAttemptIn(t, view, review)
	if launch := observed.LatestLaunch(); launch == nil || launch.Number != 1 || !launch.Retired {
		t.Fatalf("the review's original launch did not retire: %+v", launch)
	}
	if closeFirst && (observed.Report != nil || observed.PassStands || observed.Current) {
		t.Fatalf("the historical receipt changed current progress on the stopped review: %+v", observed)
	}
}

func writeTaskCarryHead(t *testing.T, f taskSettlementFixture, repo, head, merge string) {
	t.Helper()
	now := time.Now()
	pull := delivery.PullRequestHead{
		Repo: repo, Number: settlementPull, HeadSHA: head, HeadRef: "legion/" + f.issue.Key, BaseRef: "main",
		IssueKey: &f.issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "open", EventAt: &now,
		CheckedAt: &now, VerifiedHeadRepository: repo,
	}
	if merge != "" {
		pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &now
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, withTestPullIDs(pull)); err != nil {
		t.Fatal(err)
	}
}
