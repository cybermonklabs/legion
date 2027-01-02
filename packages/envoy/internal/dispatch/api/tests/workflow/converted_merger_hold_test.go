//go:build testhooks

package workflow_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestALiveConvertedMergerHoldsItsProducersWork imports a converted plan on the settlement pull
// request at TaskWorkflowHead: an implementer whose pass at that head binds the pull request, and
// a converted merger with launch 1 there. The verification's required check "CI / Startup" then
// fails at that head. While the merger's launch is live, the failure starts no separate fix of the
// implementer's work, as for a generated merger (mergerHolds): the merger reads the failure, and
// two workers must not write to one branch. After the daemon ends the merger's launch, a grouped
// Return grants the fix. The same holds when the daemon closes the merger's task and opens it
// with the exact end proof of its launch. The merger's accepted failing report stays with the
// held work until launch 1 ends, then the Return grants the fix with that receipt. A failing
// report that names the pull request gets a 400 and leaves the work held. The control ends the
// merger's launch before the check fails, so the Return can grant the fix as soon as it fails.
func TestALiveConvertedMergerHoldsItsProducersWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, end string }{
		{name: "the merger's launch is live", end: "retire"},
		{name: "the merger's task is closed and opened", end: "release"},
		{name: "the live merger returns the work", end: "return"},
		{name: "the live merger's failing report names its pull request", end: "named"},
		{name: "the merger's launch ended before the failure", end: "before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, _ := heldConvertedMerger(t, nil)
			end := func() {
				t.Helper()
				apitest.WantStatus(t, "the daemon ends the converted merger's launch 1", m.Call(t, http.MethodDelete,
					"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
			}
			if tc.end == "before" {
				end()
			}
			m.publish("no", "fail", "failure")
			if tc.end != "before" {
				m.requireHeldFailure(t)
			}
			if tc.end == "return" {
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the converted merger's own return",
					m.Submit(t, m.merger, m.binding, m.mergerWorker, m.returnFacts(t)), http.StatusOK))
				m.requireLiveMergerHoldingWork(t, m.Workflow(t))
				m.recordMergerEnd(t, time.Now().UTC())
				m.returnHeldWork(t, []string{receipt.ID}, "startup")
				m.requireOneReturn(t, receipt.ID)
				return
			}
			if tc.end == "named" {
				facts := m.returnFacts(t)
				facts.PullRequest = &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
				apitest.RequireRefused(t, m.Submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
				m.requireHeldFailure(t)
				return
			}
			switch tc.end {
			case "retire":
				end()
			case "release":
				closed := m.closeTask(t, m.merger)
				m.requireHeldFailure(t)
				m.openTask(t, closed)
			}
			m.returnHeldWork(t, nil, "startup")
			m.requireOneFixStarted(t)
		})
	}
}

// TestAnImportedFailingReportOfALiveConvertedMergerReturnsWorkOnlyForAFailedCheck imports a
// converted plan on the settlement pull request at TaskWorkflowHead: an implementer whose pass at
// that head binds the pull request, and a converted merger whose live launch 1 there filed a
// failing report that the older workflow did not decide. The import decides that report by the
// merger's return rule, as Dispatch decides a live merger's report (ValidateMergerReturn). With no
// failed required check, the report returns no work: only the merger's own attempt fails, and the
// implementer's pass stands. The control records the failure of "CI / Startup" at that head
// before the import. The accepted report keeps the work held until launch 1 ends, then the
// grouped Return grants one fix of that check with the imported receipt.
//
// With that failed check, the rule refuses the return of a report that names another commit than
// the head, or no commit, or that names the pull request, as a live merger's report of that shape
// gets a 400. It refuses a report that names the merger's own task too. The import takes each of
// these reports whole: only the merger's own attempt fails, and the implementer's pass stands.
func TestAnImportedFailingReportOfALiveConvertedMergerReturnsWorkOnlyForAFailedCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		failed, returns bool
		change          func(facts map[string]any, merger string)
	}{
		{name: "no failed check"},
		{name: "a failed check", failed: true, returns: true},
		{name: "a failed check, the report at another commit", failed: true, change: func(facts map[string]any, _ string) {
			facts["commit"] = apitest.LifecycleNextHead
		}},
		{name: "a failed check, the report with no commit", failed: true, change: func(facts map[string]any, _ string) {
			delete(facts, "commit")
		}},
		{name: "a failed check, the report names the pull request", failed: true, change: func(facts map[string]any, _ string) {
			facts["pull_request"] = map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}
		}},
		{name: "a failed check, the report names the merger's own task", failed: true, change: func(facts map[string]any, merger string) {
			facts["failed_tasks"] = []string{merger}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			receipt := uuid.NewString()
			m, _ := heldConvertedMerger(t, func(m boundMergerFixture, tasks, attempts []map[string]any) {
				if tc.failed {
					m.publish("no", "fail", "failure")
				}
				facts := map[string]any{"id": receipt, "issue": m.Issue.Key, "run": m.merger, "launch": 1,
					"session": m.mergerWorker.Token, "status": report.Applied, "verdict": "fail", "commit": apitest.TaskWorkflowHead,
					"summary": "Required check CI / Startup failed at this head on the change alone."}
				if tc.change != nil {
					tc.change(facts, tasks[1]["id"].(string))
				}
				attempts[1]["report"] = facts
			})
			if tc.returns {
				m.requireLiveMergerHoldingWork(t, m.Workflow(t))
				m.recordMergerEnd(t, time.Now().UTC())
				m.returnHeldWork(t, []string{receipt}, "startup")
				m.requireOneReturn(t, receipt)
				return
			}
			w := m.Workflow(t)
			if merger := apitest.TaskAttemptIn(t, w, m.merger); merger.Report == nil || merger.Report.ID != receipt || merger.Decision != report.TaskFail {
				t.Fatalf("the import left the converted merger %+v; want its failing report %s decided as its own failure", merger, receipt)
			}
			if work := apitest.TaskAttemptIn(t, w, m.work); apitest.TaskSlotIn(t, w, "work").Attempt != m.work || !work.Current || !work.PassStands ||
				len(w.CIFailures) != 0 || slices.ContainsFunc(w.Attempts, func(a workflowstore.TaskAttempt) bool { return a.Previous == m.work }) ||
				slices.ContainsFunc(w.FailureRounds, func(round workflowstore.TaskFailureRound) bool { return slices.Contains(round.Failed, m.work) }) {
				t.Fatalf("the merger's failing report that the rule refuses returned the implementer's work %+v: failures=%+v rounds=%+v",
					work, w.CIFailures, w.FailureRounds)
			}
		})
	}
}

// TestAConvertedMergersNextAttemptIsAConvertedMergerToo imports a converted plan on the settlement
// pull request at TaskWorkflowHead, as TestALiveConvertedMergerHoldsItsProducersWork does. The
// merger's team then takes the merger's task again. The new attempt follows the imported attempt
// through Previous, and it keeps the rules of a converted merger (ConvertedMerger).
//
// After a return: the required check "CI / Startup" fails and the live merger reports the failure.
// After the daemon ends launch 1, the grouped Return grants the implementer's fix. While the fix
// has a live launch, the second merger's launch is refused and its slot has launch_ready false.
// The fix then reports at a new head where the check passes, and the second merger launches there.
//
// After a release: the daemon closes the merger's task and opens it with the end proof of its
// launch, and the second merger launches at the same head.
//
// In both, GitHub merges the pull request on its protected base, and Dispatch accepts the second
// merger's report with the merge commit, as it accepts the first merger's.
func TestAConvertedMergersNextAttemptIsAConvertedMergerToo(t *testing.T) {
	t.Parallel()
	const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, returned := range []bool{true, false} {
		name := "after a release"
		if returned {
			name = "after a return"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, task := heldConvertedMerger(t, nil)
			apitest.SeedExec(t, m.Database, "the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
				apitest.SettlementRepo, strings.Repeat("b", 40))
			head, merged := apitest.TaskWorkflowHead, m.work
			var fix workflowstore.TaskAttempt
			var fixBinding string
			implementer := m.Worker(t, "session-converted-fix")
			if returned {
				m.publish("no", "fail", "failure")
				m.requireHeldFailure(t)
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the converted merger's own return",
					m.Submit(t, m.merger, m.binding, m.mergerWorker, m.returnFacts(t)), http.StatusOK))
				m.requireLiveMergerHoldingWork(t, m.Workflow(t))
				m.recordMergerEnd(t, time.Now().UTC())
				m.returnHeldWork(t, []string{receipt.ID}, "startup")
				fix = m.requireOneReturn(t, receipt.ID)
				head, merged = apitest.LifecycleNextHead, fix.ID
				m.observeHead(t, head)
				fixBinding = m.ConfirmAt(t, fix.ID, implementer, head)
			} else {
				m.closeAndOpenTask(t)
			}
			second := m.Take(t, task, m.Team)
			if row := apitest.TaskAttemptIn(t, m.Workflow(t), second); row.Previous != m.merger {
				t.Fatalf("the merger's second attempt %+v does not follow its imported attempt %s", row, m.merger)
			}
			worker := m.Worker(t, "session-second-merger")
			if returned {
				response, _ := m.LaunchAt(t, second, worker, head)
				apitest.WantStatus(t, "the second merger's launch while the implementer's fix has a live launch", response, http.StatusConflict)
				m.RequireLaunchReady(t, second, false)
				m.ReportFor(t, fix.ID, fixBinding, implementer, report.Facts{Summary: "Repaired the startup banner", Commit: head, Body: "{}"})
				m.publishHead(head, "yes", "", "success")
			}
			m.RequireLaunchReady(t, second, true)
			binding := m.ConfirmAt(t, second, worker, head)
			mergeTaskPull(t, m.TaskSettlementFixture, apitest.SettlementPull, head, merge)
			receipt := m.ReportFor(t, second, binding, worker, report.Facts{Summary: "GitHub merged the converted work.", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, MergeCommit: merge}})
			w := m.Workflow(t)
			if kept := apitest.TaskAttemptIn(t, w, second); kept.Report == nil || kept.Report.ID != receipt.ID || !kept.PassStands ||
				!apitest.TaskAttemptIn(t, w, merged).Delivered {
				t.Fatalf("the second merger's report %s left it %+v and the merged work %+v; want its pass standing and the work delivered",
					receipt.ID, kept, apitest.TaskAttemptIn(t, w, merged))
			}
		})
	}
}

func TestConcurrentTakesKeepOneMergerAfterLegacyRelease(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	m := checkedSettlement(t, f)
	m.work, m.merger, m.binding = uuid.NewString(), uuid.NewString(), uuid.NewString()
	m.mergerWorker = f.Worker(t, "session-released-merger")
	tasks, attempts := convertedSettlement(f, m.work, m.merger, m.binding, f.Worker(t, "session-released-work"), m.mergerWorker)
	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, map[string]any{
		"import_id": importID, "team_run": f.Team, "attempts": attempts,
		"plan": map[string]any{"id": planID, "source": "default", "plan_group": "owner-alone", "generation": 1, "tasks": tasks},
	}), importID, planID, 1)
	m.publish("yes", "", "success")
	m.closeAndOpenTask(t)

	const generated = "generated/merger/1/default/work"
	legacy := tasks[len(tasks)-1]["id"].(string)
	legacyKey := "default/" + legacy
	state, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	generatedSlot := state.Slot(generated)
	if generatedSlot == nil || generatedSlot.ReadinessRevision <= 0 {
		t.Fatalf("no persisted readiness revision for %s", generated)
	}
	requests := []*http.Request{
		f.RequestFor(t, http.MethodPost, "/tasks/"+url.PathEscape(legacyKey)+"/take", f.Daemon,
			apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, legacy))),
		f.RequestFor(t, http.MethodPost, "/tasks/"+url.PathEscape(legacyKey)+"/take", f.Daemon,
			apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, legacy))),
		f.RequestFor(t, http.MethodPost, "/tasks/"+url.PathEscape(generated)+"/take", f.Daemon,
			apitest.TakeTaskBody(f.Team, uuid.NewString(), generatedSlot.ReadinessRevision)),
	}
	hold, err := f.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(t.Context()) }()
	if err := store.LockOwner(t.Context(), hold, store.IssueOwner(f.Issue.Key)); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	replies := make([]chan *httptest.ResponseRecorder, len(requests))
	for i, request := range requests {
		replies[i] = make(chan *httptest.ResponseRecorder, 1)
		go func() {
			<-start
			replies[i] <- f.Serve(request)
		}()
	}
	close(start)
	testwait.Until(t, "all three takes reach the held PostgreSQL owner lock", func() (int, bool) {
		var blocked int
		err := hold.QueryRow(t.Context(), `select count(*) from pg_locks
			where locktype = 'advisory' and not granted and pg_backend_pid() = any(pg_blocking_pids(pid))`).Scan(&blocked)
		return blocked, err == nil && blocked == len(requests)
	})
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := testwait.Receive(t, "the first retained take", replies[0])
	second := testwait.Receive(t, "the second retained take", replies[1])
	competing := testwait.Receive(t, "the generated take", replies[2])
	if second.Code == http.StatusOK {
		first, second = second, first
	}
	apitest.WantStatus(t, "one successor of the retained merger", first, http.StatusOK)
	apitest.WantStatus(t, "a second take of the converted slot", second, http.StatusConflict)
	apitest.WantStatus(t, "a take of the generated slot for the same pull", competing, http.StatusConflict)
	id := apitest.DecodeBody[apitest.TaskTakeResult](t, first).Attempt
	w := m.Workflow(t)
	if next := apitest.TaskAttemptIn(t, w, id); next.Previous != m.merger || !next.Current {
		t.Fatalf("successor %s is current=%t after %q, want one current successor of %s", id, next.Current, next.Previous, m.merger)
	}
	for _, slot := range w.Tasks {
		if slot.Key == generated {
			t.Fatalf("workflow shows another merger for the same pull: %+v", slot)
		}
	}
}

func TestSignedRetainedMergerSettlesOnlyAfterItsOriginalLaunchEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, fault string }{
		{name: "the original pull"},
		{name: "another pull of the same repository", fault: "number"},
		{name: "another immutable pull at the same name and number", fault: "pull"},
		{name: "another repository at the same name", fault: "repository"},
		{name: "another head on the assigned pull", fault: "head"},
		{name: "a merge attributed to another issue", fault: "issue"},
		{name: "an unprotected merge", fault: "unprotected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			observe := startSignedPullIntake(t, f.TaskWorkflowRig)
			m := boundMergerFixture{TaskSettlementFixture: f, work: uuid.NewString(), merger: uuid.NewString(), binding: uuid.NewString()}
			m.mergerWorker = f.Worker(t, "session-retained-merge")
			const repo = apitest.SettlementRepo
			number := apitest.SettlementPull
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Second)
			body := "Dispatch: " + f.Issue.Key
			ref := func(head map[string]any) { head["ref"] = "legion/" + f.Issue.Key }
			repositoryID, pullID := apitest.TestPullIDs(repo, number)
			observe(repo, number, repositoryID, pullID, at, "opened", body, ref)
			protectedBase := "main"
			if tc.fault == "unprotected" {
				protectedBase = "release"
			}
			apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, $2, $3, '{}', now())`,
				repo, protectedBase, signedPullBase)
			tasks, attempts := convertedSettlement(f, m.work, m.merger, m.binding,
				f.Worker(t, "session-retained-work"), m.mergerWorker)
			attempts[1]["started_at"] = time.Now().UTC()
			importConvertedPlan(t, f.TaskWorkflowRig, f.Team, tasks, attempts)
			legacy := tasks[len(tasks)-1]["id"].(string)
			waitID := uuid.NewString()
			wait := report.TaskWaitDeclaration{TaskWaitProof: report.TaskWaitProof{
				Task: apitest.TaskSlotIn(t, f.Workflow(t), legacy).Key, Attempt: m.merger, Launch: 1,
				Session: m.mergerWorker.Token, TeamRun: f.Team, BindingID: m.binding,
			}, WaitingOn: "the exact protected merge", WakeAt: time.Now().UTC().Add(time.Hour)}
			apitest.WantStatus(t, "the original launch can declare its wait",
				f.Call(t, http.MethodPut, "/workflow/waits/"+waitID, f.Daemon, map[string]any{"task_wait": wait}), http.StatusOK)
			switch tc.fault {
			case "number":
				pullID, number = apitest.TestPullID(repositoryID, number+1), number+1
			case "pull":
				pullID++
			case "repository":
				repositoryID++
			case "head":
				ref = func(head map[string]any) {
					head["ref"], head["sha"] = "legion/"+f.Issue.Key, apitest.LifecycleNextHead
				}
			case "issue":
				other := apitest.CreateIssue(t, f.Handler, map[string]any{
					"project": core.LegionProjectOfForTest(f.Issue.Key), "title": "Other issue", "spec": "Other work\n",
				}, "alice")
				body = "Dispatch: " + other.Key
				ref = func(head map[string]any) { head["ref"] = "legion/" + other.Key }
			}
			observe(repo, number, repositoryID, pullID, at.Add(time.Second), "closed", body, ref)
			if slot := apitest.TaskSlotIn(t, f.Workflow(t), legacy); slot.CompletedWithoutCommit {
				t.Fatal("protected delivery settled the merger while its original worker still held the launch")
			}
			endedAt := time.Now().UTC()
			end := report.LaunchExecution{TeamRun: m.Team, BindingID: m.binding, EndedAt: &endedAt}
			endPath := "/runs/" + m.merger + "/launches/1/execution"
			f.Call(t, http.MethodPut, endPath, f.Daemon, end)

			recovered := testserver.NewRouteTourOnStore(t, f.Database)
			credential, found := f.BrokerAnswer(f.Daemon.Token)
			if !found {
				t.Fatal("the original daemon is not registered in the fixture")
			}
			recovered.BrokerSays(f.Daemon.Token, credential)
			f.RouteTour = recovered
			apitest.WantStatus(t, "a new server replays the launch end whose response was lost",
				f.Call(t, http.MethodPut, endPath, f.Daemon, end), http.StatusOK)

			w := f.Workflow(t)
			a := apitest.TaskAttemptIn(t, w, m.merger)
			slot := apitest.TaskSlotIn(t, w, legacy)
			matching := tc.fault == ""
			if slot.CompletedWithoutCommit != matching || a.Delivered != matching ||
				a.Report != nil || a.PassStands || len(a.Launches) != 1 || a.Launches[0].Number != 1 ||
				a.Launches[0].Session != m.mergerWorker.Token || a.Launches[0].EndedAt == nil ||
				matching && (slot.Ready || slot.LaunchReady) {
				t.Fatalf("match = %t: retained launch and settlement = %+v, slot = %+v", matching, a, slot)
			}
			close := testserver.CloseRig{RouteTour: recovered, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			if !matching {
				apitest.WantStatus(t, "verified close refuses a delivery that does not match the assignment",
					close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict)
				return
			}
			var retros []workflowstore.TaskSlot
			workKey := apitest.TaskSlotIn(t, w, "work").Key
			for _, slot := range w.Tasks {
				if slot.Role == "retro" && slot.Serves != nil && *slot.Serves == workKey {
					retros = append(retros, slot)
				}
			}
			if len(retros) != 1 || !retros[0].Ready || retros[0].MergeOccurrence == nil || *retros[0].MergeOccurrence == "" {
				t.Fatalf("protected delivery offered retrospectives %+v, want one for the imported work", retros)
			}
			retro := testserver.TakeGeneratedRolesTask(t, f, retros[0])
			worker := f.Worker(t, "session-retained-retrospective")
			binding := f.ConfirmAt(t, retro, worker, apitest.TaskWorkflowHead)
			receipt := f.ReportFor(t, retro, binding, worker, report.Facts{Summary: "Retrospective of the protected merge"})
			requireVerifiedCloseOnce(t, close)
			if mark := close.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
				t.Fatalf("Dispatch did not record a verified close: %+v", mark)
			}
			closed := f.Workflow(t)
			retrospective := apitest.TaskAttemptIn(t, closed, retro)
			if len(retrospective.Inputs) != 1 || retrospective.Inputs[0].Attempt != m.work ||
				retrospective.Report == nil || retrospective.Report.ID != receipt.ID {
				t.Fatalf("verified close kept the wrong retrospective: %+v", retrospective)
			}
			for _, slot := range closed.Tasks {
				if slot.Role == "retro" && slot.Serves != nil && *slot.Serves == workKey &&
					(slot.Key != retros[0].Key || slot.Ready || slot.LaunchReady) {
					t.Fatalf("verified close offered another retrospective: %+v", slot)
				}
			}
		})
	}
}

// TestAConvertedMergerReportsTheMergeCommitOfItsPullRequest imports a converted plan on the
// settlement pull request at TaskWorkflowHead: an implementer whose pass at that head binds the
// pull request, and a converted merger with live launch 1 there. GitHub merges the pull request on
// its protected base. The merger reports the merge with the pull request's merge commit, as its
// role prompt says, and Dispatch accepts the report as a generated merger's: the merger's pass
// stands, and the implementer's work is delivered. The control is the same report with no merge
// commit, which Dispatch accepts too.
//
// The daemon's import writes no GitHub ids into a placement (legacyTaskWorkflow.placement). When
// the implementer's launch holds none, no observation delivers its work (R34), and the merger's
// report with the merge commit is accepted when the merged head holds the implementer's report:
// the merger's pass stands, and the work stays undelivered. When the implementer reported another
// commit than the merged head, that report is refused.
func TestAConvertedMergerReportsTheMergeCommitOfItsPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		merge, unanchored bool
		reported          string
		want              int
	}{
		{name: "with the merge commit", merge: true, want: http.StatusOK},
		{name: "with no merge commit", want: http.StatusOK},
		{name: "with the merge commit, from an implementer whose launch holds no GitHub ids", merge: true, unanchored: true, want: http.StatusOK},
		{name: "with no merge commit, from an implementer whose launch holds no GitHub ids", unanchored: true, want: http.StatusOK},
		{name: "with the merge commit of a head without the report of an implementer whose launch holds no GitHub ids", merge: true,
			unanchored: true, reported: apitest.LifecycleNextHead, want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t)
			apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
				apitest.SettlementRepo, strings.Repeat("b", 40))
			work, merger, binding := uuid.NewString(), uuid.NewString(), uuid.NewString()
			worker := f.Worker(t, "session-merged-merger")
			tasks, attempts := convertedSettlement(f, work, merger, binding, f.Worker(t, "session-merged-implementer"), worker)
			if tc.unanchored {
				placement := attempts[0]["launches"].([]map[string]any)[0]["placement"].(map[string]any)
				delete(placement, "repository_id")
				delete(placement, "pull_id")
			}
			if tc.reported != "" {
				attempts[0]["report"].(map[string]any)["commit"] = tc.reported
			}
			importConvertedPlan(t, f.TaskWorkflowRig, f.Team, tasks, attempts)
			const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			mergeTaskPull(t, f, apitest.SettlementPull, apitest.TaskWorkflowHead, merge)
			pull := &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
			if tc.merge {
				pull.MergeCommit = merge
			}
			facts := report.Facts{Summary: "GitHub merged the converted work.", Commit: apitest.TaskWorkflowHead, PullRequest: pull}
			if tc.want != http.StatusOK {
				apitest.WantStatus(t, "the merger's report with the merge commit of a head without the implementer's report",
					f.Submit(t, merger, binding, worker, facts), tc.want)
				return
			}
			receipt := f.ReportFor(t, merger, binding, worker, facts)
			w := f.Workflow(t)
			if kept := apitest.TaskAttemptIn(t, w, merger); kept.Report == nil || kept.Report.ID != receipt.ID || !kept.PassStands ||
				apitest.TaskAttemptIn(t, w, work).Delivered == tc.unanchored {
				t.Fatalf("the converted merger's report %s left the merger %+v and the implementer's work %+v; want the merger's pass "+
					"standing and the work delivered only when its launch holds GitHub ids (%t)", receipt.ID, kept, apitest.TaskAttemptIn(t, w, work), !tc.unanchored)
			}
		})
	}
}

// TestAConvertedMergerWithNoProducerSaysSoForAFailingReport imports a converted merger with live
// launch 1 on the settlement pull request at TaskWorkflowHead, and no task whose result binds that
// pull request. A failing report of the merger would return the work it merges, but it merges
// none: Dispatch refuses the report, and the refusal says that no single producer's result binds
// the pull request.
func TestAConvertedMergerWithNoProducerSaysSoForAFailingReport(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	merger, binding := uuid.NewString(), uuid.NewString()
	worker := f.Worker(t, "session-lone-merger")
	tasks, attempts := convertedSettlement(f, uuid.NewString(), merger, binding, f.Worker(t, "session-lone-implementer"), worker)
	importConvertedPlan(t, f.TaskWorkflowRig, f.Team, tasks[1:], attempts[1:])
	refused := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, apitest.WantStatus(t, "the converted merger's failing report with no producer", f.Submit(t, merger, binding, worker,
		report.Facts{Summary: "Required check CI / Startup failed at this head.", Commit: apitest.TaskWorkflowHead, Verdict: "fail"}),
		http.StatusConflict))
	if refused.Code != "RUN_REPORT_CONFLICT" || refused.Error != "no single producer's result binds this merger's pull request, so it has no work to return" {
		t.Fatalf("the converted merger's failing report with no producer was refused with %+v", refused)
	}
}

func convertedSettlement(f testserver.TaskSettlementFixture, work, merger, binding string, implementer, worker testserver.TourCaller) (tasks, attempts []map[string]any) {
	task := "converted-" + uuid.NewString()
	placement := map[string]any{"workspace": "issue", "place_key": f.Issue.Key, "repository": apitest.SettlementRepo,
		"pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead}
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	anchored := maps.Clone(placement)
	anchored["repository_id"], anchored["pull_id"] = repositoryID, pullID
	tasks = []map[string]any{
		{"id": "work", "role": "implementer", "merges": true},
		{"id": task, "role": "merger", "merges": false, "repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull},
	}
	attempts = []map[string]any{
		{"id": work, "task": "work", "team_run": f.Team, "current": true, "legacy_task": "default", "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": implementer.Token, "retired": true, "binding_id": uuid.NewString(),
				"agent_key": "legion-converted-implementer", "placement": anchored}},
			"report": map[string]any{"id": uuid.NewString(), "issue": f.Issue.Key, "run": work, "launch": 1, "session": implementer.Token,
				"status": report.Applied, "summary": "Converted the work", "verdict": "pass", "commit": apitest.TaskWorkflowHead,
				"pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}}},
		{"id": merger, "task": task, "team_run": f.Team, "current": true, "legacy_task": "default",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"agent_key": "legion-converted-merger", "placement": placement}}},
	}
	return tasks, attempts
}

func heldConvertedMerger(t *testing.T, beforeImport func(m boundMergerFixture, tasks, attempts []map[string]any)) (boundMergerFixture, string) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	m := checkedSettlement(t, f)
	m.work, m.merger, m.binding = uuid.NewString(), uuid.NewString(), uuid.NewString()
	m.mergerWorker = f.Worker(t, "session-held-merger")
	tasks, attempts := convertedSettlement(f, m.work, m.merger, m.binding, f.Worker(t, "session-held-implementer"), m.mergerWorker)
	if beforeImport != nil {
		beforeImport(m, tasks, attempts)
	}
	importConvertedPlan(t, f.TaskWorkflowRig, f.Team, tasks, attempts)
	return m, tasks[len(tasks)-1]["id"].(string)
}

// TestAConvertedMergerThatAPlanRemovesReleasesTheHeldFailure imports a converted plan on the
// settlement pull request at TaskWorkflowHead, as TestALiveConvertedMergerHoldsItsProducersWork
// does, and the required check "CI / Startup" fails at that head while the converted merger's
// launch is live, so the merger holds the implementer's work. A plan then removes the merger, and
// the removed merger holds the work until the end of its launch is recorded. A grouped Return then
// grants the fix. A plan adds the merger again and the daemon retires launch 1. The same fix stays.
func TestAConvertedMergerThatAPlanRemovesReleasesTheHeldFailure(t *testing.T) {
	t.Parallel()
	m, task := heldConvertedMerger(t, nil)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	work := map[string]any{"id": "work", "role": "implementer", "merges": true}
	m.SetPlan(t, work)
	m.requireHeldFailure(t)
	apitest.WantStatus(t, "the daemon records the end of the removed merger's launch 1", m.Call(t, http.MethodPut,
		"/runs/"+m.merger+"/launches/1/execution", m.Daemon,
		report.LaunchExecution{BindingID: m.binding, TeamRun: m.Team, EndedAt: new(time.Now().UTC())}), http.StatusOK)
	m.returnHeldWork(t, nil, "startup")
	m.requireOneFixStarted(t)
	fix := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt
	m.SetPlan(t, work, map[string]any{"id": task, "role": "merger", "merges": false,
		"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull})
	apitest.WantStatus(t, "the daemon ends the merger's launch 1", m.Call(t, http.MethodDelete,
		"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
	m.requireOneFixStarted(t)
	if again := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt; again != fix {
		t.Fatalf("the merger's return to the plan or its launch's end replaced the fix %s with %s", fix, again)
	}
}

// TestAPlanThatRemovesAConvertedMergerSettlesItsHeldFailure imports a converted plan on the
// settlement pull request at TaskWorkflowHead, and the required check "CI / Startup" fails at that
// head while the converted merger's launch is live, so the merger holds the implementer's work.
// One plan write then removes the merger. The removed merger's worker still runs, so the merger
// holds the work until the daemon records the end of its launch, and the same failed check
// settles again after that.
//
// When the plan removes the merger alone, the work still merges by itself and a grouped Return can
// grant the fix after the launch ends. When the plan adds an implementer's task that needs the
// work and merges instead, the Return also grants the fix after the launch ends. When the plan
// adds a reviewer that attests the work and merges, the failure goes to that checker and no fix
// of the work starts. The second settlement starts no other fix.
// In every row the workflow read names the producer's work as the work the removed merger holds
// (held_work) while its worker runs, so the daemon holds back its CI notice of the failure too:
// no worker that can write to the pull request's branch hears of it before the merger stops. After
// the recorded end, the read names no work that the merger holds.
//
// The plan write stores its plan.recorded alone, since no fix starts there; it announces and counts
// it once and names it in its answer (wantPlanEvents). The same plan again stores nothing more.
func TestAPlanThatRemovesAConvertedMergerSettlesItsHeldFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tasks []map[string]any
		fix   bool
	}{
		{name: "the plan removes the merger alone", fix: true,
			tasks: []map[string]any{{"id": "work", "role": "implementer", "merges": true}}},
		{name: "the plan also adds an implementer's task that needs the work and merges", fix: true,
			tasks: []map[string]any{{"id": "work", "role": "implementer", "merges": false},
				{"id": "next", "role": "implementer", "needs": []string{"work"}, "merges": true}}},
		{name: "the plan also adds a reviewer's task that attests the work and merges",
			tasks: []map[string]any{{"id": "work", "role": "implementer", "merges": false},
				{"id": "check", "role": "reviewer", "attests": []string{"work"}, "merges": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, _ := heldConvertedMerger(t, nil)
			m.publish("no", "fail", "failure")
			m.requireHeldFailure(t)
			plan, body := "/plans/"+uuid.NewString(), map[string]any{"source": "default", "generation": 1, "tasks": tc.tasks}
			wantPlanEvents(t, m.TaskWorkflowRig, map[string]int64{model.PlanRecorded.Type(): 1}, func() *httptest.ResponseRecorder {
				return m.Call(t, http.MethodPut, plan, m.Daemon, body)
			})
			m.requireNoFix(t, "while the removed merger's worker runs")
			heldWork := func() (string, bool) {
				t.Helper()
				held := apitest.TaskAttemptIn(t, m.Workflow(t), m.merger).HeldWork
				if held == nil {
					return "", false
				}
				return *held, true
			}
			if held, named := heldWork(); !named || held != m.work {
				t.Fatalf("the workflow read names %q (present %t) as the work the removed merger holds while its worker runs, want %s", held, named, m.work)
			}
			m.recordMergerEnd(t, time.Now().UTC())
			if held, named := heldWork(); !named || held != "" {
				t.Fatalf("the workflow read names %q (present %t) as the work the removed merger holds after its recorded end, want a present, empty held_work", held, named)
			}
			if !tc.fix {
				m.requireNoFix(t, "after the plan gave the work to its checker")
				m.publish("no", "fail", "failure")
				m.requireNoFix(t, "when the failed check settled again")
				return
			}
			m.returnHeldWork(t, nil, "startup")
			m.requireOneFixStarted(t)
			fix := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt
			m.publish("no", "fail", "failure")
			m.requireOneFixStarted(t)
			if again := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt; again != fix {
				t.Fatalf("the second settlement replaced the fix %s with %s", fix, again)
			}
		})
	}
}

func (m boundMergerFixture) requireOneFixStarted(t *testing.T) {
	t.Helper()
	w := m.Workflow(t)
	fix := apitest.TaskSlotIn(t, w, "work").Attempt
	if returned := apitest.TaskAttemptIn(t, w, fix); fix == m.work || returned.Previous != m.work || returned.FixCheck != "startup" ||
		len(w.CIFailures) != 1 || w.CIFailures[0].Source != m.work || w.CIFailures[0].Fix != fix || w.CIFailures[0].Check != "startup" ||
		w.CIFailures[0].Head != apitest.TaskWorkflowHead {
		t.Fatalf("the failed check returned the merged work as %+v with CI failures %+v; want one fix of startup at %s from %s",
			returned, w.CIFailures, apitest.TaskWorkflowHead, m.work)
	}
}

func (m boundMergerFixture) closeAndOpenTask(t *testing.T) {
	t.Helper()
	m.openTask(t, m.closeTask(t, m.merger))
}

func (m boundMergerFixture) closeTask(t *testing.T, attempt string) workflowstore.TaskRelease {
	t.Helper()
	task := "/tasks/" + url.PathEscape(apitest.TaskAttemptIn(t, m.Workflow(t), attempt).TaskKey)
	return apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the daemon closes the task of attempt "+attempt,
		m.Call(t, http.MethodPost, task+"/release/close", m.Daemon, report.TaskCloseInput{TeamRun: m.Team, Attempt: attempt}), http.StatusOK))
}

func (m boundMergerFixture) openTask(t *testing.T, closed workflowstore.TaskRelease) {
	t.Helper()
	m.openTaskEnding(t, closed, map[string]string{m.work: m.workBinding, m.merger: m.binding})
}

func (m boundMergerFixture) openTaskEnding(t *testing.T, closed workflowstore.TaskRelease, bindings map[string]string) {
	t.Helper()
	ended := []report.LaunchEnd{}
	for _, launch := range closed.Launches {
		ended = append(ended, report.LaunchEnd{Attempt: launch.Attempt, Number: launch.Number, BindingID: bindings[launch.Attempt]})
	}
	apitest.WantStatus(t, "the daemon opens the task "+closed.Task+" with the end proof of its launches", m.Call(t, http.MethodPost,
		"/tasks/"+url.PathEscape(closed.Task)+"/release/open", m.Daemon,
		report.TaskOpenInput{TeamRun: m.Team, ReleaseID: closed.ReleaseID, Ended: ended}), http.StatusOK)
}
