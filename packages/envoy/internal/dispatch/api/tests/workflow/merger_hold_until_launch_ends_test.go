//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAClosedMergerHoldsTheWorkItMergesUntilItsLaunchEnds launches a merger on the settlement pull
// request at TaskWorkflowHead: a generated merger of passing, reviewed work, or a merger that the
// import converted from the older workflow. A release closes the merger's task first and ends its
// launch after, so for a while the task is closed and the merger's worker still runs. In that
// window the verification's required check "CI / Startup" fails at that head. The failure starts
// no separate fix of the work the merger merges, because the merger's worker can still write to
// the pull request's branch. A check that failed while the task was open and fails again in a new
// run after the close is held the same way. The hold ends when Dispatch retires the launch, by
// either of the daemon's two writes: it retires the launch, or it opens the task with the launch's
// end proof.
// Recording the end alone keeps the hold open for the merger's report. The daemon then opens
// the task and takes the grouped Return. The control retires the launch before the check fails,
// so the grouped Return is available as soon as the check fails.
func TestAClosedMergerHoldsTheWorkItMergesUntilItsLaunchEnds(t *testing.T) {
	t.Parallel()
	const before = "ended before the failure"
	const again = "task opened, the check failed before the close and failed again after it"
	for _, kind := range []struct {
		name    string
		fixture func(*testing.T) boundMergerFixture
	}{
		{name: "generated", fixture: newBoundMergerFixture},
		{name: "converted", fixture: func(t *testing.T) boundMergerFixture { m, _ := heldConvertedMerger(t, nil); return m }},
	} {
		for _, end := range []string{"retired", "end recorded", "task opened", again, before} {
			t.Run(kind.name+" merger, launch "+end, func(t *testing.T) {
				t.Parallel()
				m := kind.fixture(t)
				task := "/tasks/" + url.PathEscape(apitest.TaskAttemptIn(t, m.Workflow(t), m.merger).TaskKey)
				if end == again {
					m.publish("no", "fail", "failure")
					m.requireHeldFailure(t)
				}
				closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the merger's task while its launch is live",
					m.Call(t, http.MethodPost, task+"/release/close", m.Daemon, report.TaskCloseInput{TeamRun: m.Team, Attempt: m.merger}), http.StatusOK))
				if closed.ClosedAt == nil || !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: m.merger, Number: 1}}) {
					t.Fatalf("the close did not name the merger's live launch 1: %+v", closed)
				}
				endLaunch := func(end string) {
					t.Helper()
					switch end {
					case "retired":
						apitest.WantStatus(t, "the daemon retires the merger's launch 1", m.Call(t, http.MethodDelete,
							"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
					case "end recorded":
						apitest.WantStatus(t, "the daemon records the end of the merger's launch 1", m.Call(t, http.MethodPut,
							"/runs/"+m.merger+"/launches/1/execution", m.Daemon, report.LaunchExecution{
								TeamRun: m.Team, BindingID: m.binding, EndedAt: new(time.Now()),
							}), http.StatusOK)
						m.requireHeldFailure(t)
						fallthrough
					case "task opened", again:
						apitest.WantStatus(t, "the daemon opens the merger's task with the end proof of launch 1", m.Call(t, http.MethodPost,
							task+"/release/open", m.Daemon, report.TaskOpenInput{TeamRun: m.Team, ReleaseID: closed.ReleaseID,
								Ended: []report.LaunchEnd{{Attempt: m.merger, Number: 1, BindingID: m.binding}}}), http.StatusOK)
					}
				}
				if end == before {
					endLaunch("retired")
				}
				if end == again {
					m.publish("no", "no_result", "not_completed")
				}
				m.publish("no", "fail", "failure")
				if end != before {
					m.requireHeldFailure(t)
					endLaunch(end)
				}
				m.returnHeldWork(t, nil, "startup")
				m.requireOneFixStarted(t)
			})
		}
	}
}

func (m boundMergerFixture) recordMergerEnd(t *testing.T, at time.Time) {
	t.Helper()
	apitest.WantStatus(t, "the daemon records the end of the merger's launch 1", m.Call(t, http.MethodPut,
		"/runs/"+m.merger+"/launches/1/execution", m.Daemon, report.LaunchExecution{
			TeamRun: m.Team, BindingID: m.binding, EndedAt: &at,
		}), http.StatusOK)
}

// TestAConvertedMergersPassHoldsTheWorkUntilItsWorkerStops imports a converted plan on the
// settlement pull request at TaskWorkflowHead, with the converted merger's launch 1 live there
// (heldConvertedMerger). The merger reports a pass with no merge commit, which Dispatch accepts
// from a converted merger, while its worker can still write to the branch. The required check
// "CI / Startup" that fails after the pass starts no separate fix of the producer's work. The hold
// ends when the worker stops: the daemon cancels launch 1, closes the merger's task and opens it
// with the end proof of launch 1, or records the end of launch 1. A pass that comes after the
// recorded end ends the hold too, also after a plan kept the merger, stopped the producer's work
// from merging by itself and added an implementer's task that needs the work and merges: the
// merger still holds that work, though it no longer merges it (MergedWork). The daemon takes the
// grouped Return when the hold ends, and a repeated record of the same end starts no other fix.
func TestAConvertedMergersPassHoldsTheWorkUntilItsWorkerStops(t *testing.T) {
	t.Parallel()
	const passAfterEnd = "the pass comes after the recorded end"
	const passAfterPlan = "a plan gives the work to a dependent, and the pass comes after the recorded end"
	for _, end := range []string{"the launch is cancelled", "the task is released", "the end of the launch is recorded", passAfterEnd, passAfterPlan} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			m, task := heldConvertedMerger(t, nil)
			at := time.Now().UTC().Truncate(time.Microsecond)
			pass := func() {
				t.Helper()
				m.ReportFor(t, m.merger, m.binding, m.mergerWorker, report.Facts{Summary: "The converted merger finished its work.",
					Commit: apitest.TaskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}})
			}
			if end != passAfterEnd && end != passAfterPlan {
				pass()
			}
			m.publish("no", "fail", "failure")
			m.requireHeldFailure(t)
			switch end {
			case "the launch is cancelled":
				apitest.WantStatus(t, "the daemon cancels the converted merger's launch 1", m.Call(t, http.MethodDelete,
					"/runs/"+m.merger+"/launches/1?cancel=true", m.Daemon, nil), http.StatusOK)
			case "the task is released":
				m.closeAndOpenTask(t)
			case "the end of the launch is recorded":
				m.recordMergerEnd(t, at)
			case passAfterEnd:
				m.recordMergerEnd(t, at)
				m.requireHeldFailure(t)
				pass()
			case passAfterPlan:
				m.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false},
					map[string]any{"id": "next", "role": "implementer", "needs": []string{"work"}, "merges": true},
					map[string]any{"id": task, "role": "merger", "merges": false, "repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull})
				w, err := workflowstore.ReadTaskWorkflow(t.Context(), m.Database.Pool, m.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				if merger := w.Attempt(m.merger); merger == nil || !merger.Current || w.MergedWork(merger) != nil {
					t.Fatalf("UNKNOWN: after the plan the converted merger is %+v, want a current merger that merges no work (MergedWork)", merger)
				}
				// The plan write leaves the issue's check scope owed (check_state_pull_scope_owed, or a
				// scope stamp that no longer matches): until the settler publishes the scope again, no
				// check set of the issue is current (scopeCurrent) and no failed check starts a fix. In
				// production the write wakes the settler at once; here it publishes the same failure.
				m.publish("no", "fail", "failure")
				m.requireHeldFailure(t)
				m.recordMergerEnd(t, at)
				m.requireHeldFailure(t)
				pass()
			}
			m.returnHeldWork(t, nil, "startup")
			m.requireOneFixStarted(t)
			if end == "the end of the launch is recorded" {
				m.recordMergerEnd(t, at)
				m.requireOneFixStarted(t)
			}
		})
	}
}

// TestACancelledConvertedMergerHoldsTheWorkUntilItsWorkerStops imports a converted plan on the
// settlement pull request at TaskWorkflowHead with the converted merger's launch 1 live there, and
// fails the required check "CI / Startup" at that head while the merger holds the producer's work.
// A new plan keeps the work and cancels the converted merger. A plan write does not stop a
// worker, so the cancelled merger holds the work until the daemon records the end of launch 1.
// When the end was recorded first, the cancel ends the hold. The daemon then takes the grouped
// Return. Each cancel stores its events, announces and counts each once and names each in its
// answer, including the workflow.task.changed when the cancel makes the Return available.
func TestACancelledConvertedMergerHoldsTheWorkUntilItsWorkerStops(t *testing.T) {
	t.Parallel()
	const cancelFirst = "cancelled, then its end is recorded"
	for _, order := range []string{cancelFirst, "its end is recorded, then cancelled"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			m, task := heldConvertedMerger(t, nil)
			at := time.Now().UTC().Truncate(time.Microsecond)
			m.publish("no", "fail", "failure")
			m.requireHeldFailure(t)
			cancel := func(changed int64) {
				t.Helper()
				plan := "/plans/" + uuid.NewString()
				requireEveryEventAnnounced(t, m, changed, func() *httptest.ResponseRecorder {
					return m.Call(t, http.MethodPut, plan, m.Daemon, map[string]any{"source": "default", "generation": 1,
						"tasks":         []map[string]any{{"id": "work", "role": "implementer", "merges": true}},
						"cancellations": []map[string]string{{"task": task, "reason": "The plan no longer merges through this merger."}},
					})
				})
				if slot := apitest.TaskSlotIn(t, m.Workflow(t), task); !slot.Cancelled {
					t.Fatalf("UNKNOWN: the plan did not cancel the converted merger: %+v", slot)
				}
			}
			if order == cancelFirst {
				cancel(0)
				m.requireHeldFailure(t)
				m.recordMergerEnd(t, at)
			} else {
				m.recordMergerEnd(t, at)
				m.requireHeldFailure(t)
				cancel(1)
			}
			m.returnHeldWork(t, nil, "startup")
			m.requireOneFixStarted(t)
		})
	}
}

// requireEveryEventAnnounced sends a write and holds that m's process announces and counts each
// event that the write stores, once (apitest.TallyEvents), that the answer names each of them, and
// that the write stores changed workflow.task.changed events.
func requireEveryEventAnnounced(t *testing.T, m boundMergerFixture, changed int64, send func() *httptest.ResponseRecorder) {
	t.Helper()
	tally, end := apitest.TallyEvents(t, api.ServerDepsForTest(m.Served).Events, m.Database)
	defer end()
	answer := apitest.WantStatus(t, "the write", send(), http.StatusOK)
	_, stored := tally.AwaitCounted(t, "after the write")
	ids := tally.Require(t, "after the write", stored)
	if stored[report.TaskChangedEvent] != changed {
		t.Errorf("the write stored %v, want %d of %s", stored, changed, report.TaskChangedEvent)
	}
	if named := slices.Sorted(slices.Values(apitest.NamedEventIDs(t, answer))); !slices.Equal(named, ids) {
		t.Errorf("the answer names the events %v, want the stored %v", named, ids)
	}
}

// TestARunningDependentHearsOfTheFixThatAMergersReleaseStarts launches a generated merger on the
// settlement pull request at TaskWorkflowHead, and a tester that needs the merged work and runs
// beside the merger. The required check "CI / Startup" fails while the merger holds the work, so
// no fix starts and the tester hears of none. The daemon retires the launch or opens the task
// with its end proof. The tester hears once which CI fix is active after the daemon takes the
// grouped Return.
func TestARunningDependentHearsOfTheFixThatAMergersReleaseStarts(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"the launch is retired", "the task is released"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			m := takeUnconfirmedMergerAt(t, apitest.TaskWorkflowHead, "", map[string]any{"id": "tester", "role": "tester", "needs": []string{"work"}})
			m.binding = m.ConfirmAt(t, m.merger, m.mergerWorker, apitest.TaskWorkflowHead)
			tester := m.Take(t, "tester", m.Team)
			worker := m.Worker(t, "session-held-dependent")
			m.ConfirmAt(t, tester, worker, apitest.TaskWorkflowHead)
			fixNotices := func() []string {
				t.Helper()
				rows, err := m.Database.Pool.Query(t.Context(), `select c.body from comments c join comment_mentions m on m.comment_id = c.id
					where c.issue_key = $1 and m.target = $2 order by c.created_at, c.id`,
					m.Issue.Key, "session:"+worker.Token)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var bodies []string
				for rows.Next() {
					var body string
					if err := rows.Scan(&body); err != nil {
						t.Fatal(err)
					}
					if strings.Contains(body, "only its agent pushes to the input's branch until it reports") {
						bodies = append(bodies, body)
					}
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				return bodies
			}
			m.publish("no", "fail", "failure")
			m.requireHeldFailure(t)
			if held := fixNotices(); len(held) != 0 {
				t.Fatalf("the tester heard of a CI fix while the merger held the work: %q", held)
			}
			switch end {
			case "the launch is retired":
				apitest.WantStatus(t, "the daemon retires the merger's launch 1", m.Call(t, http.MethodDelete,
					"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
			case "the task is released":
				m.closeAndOpenTask(t)
			}
			if pending := fixNotices(); len(pending) != 0 {
				t.Fatalf("the tester heard of an active fix before the daemon took the Return: %q", pending)
			}
			m.returnHeldWork(t, nil, "startup")
			m.requireOneFixStarted(t)
			fix := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt
			if told := fixNotices(); len(told) != 1 || !strings.Contains(told[0], "on check `startup`") || !strings.Contains(told[0], "attempt `"+fix+"`") {
				t.Fatalf("the running tester was not told once which CI fix of work is active (attempt %s): %q", fix, told)
			}
		})
	}
}

// TestAMergerRetiredWhileItsIssueIsClosedReleasesTheFailureAtTheReopen launches a generated merger
// on the settlement pull request at TaskWorkflowHead and fails the required check "CI / Startup"
// there while the merger holds the work. The parent's architect then cancels the issue, and the
// daemon retires the merger's launch while the issue is closed. A closed issue starts no fix. A
// person reopens the issue with no new check result. The daemon can then take the grouped Return
// for the failure the merger held.
func TestAMergerRetiredWhileItsIssueIsClosedReleasesTheFailureAtTheReopen(t *testing.T) {
	t.Parallel()
	m := newBoundMergerFixture(t)
	_, cancel, reopen := cancelThroughParent(t, m.TaskWorkflowRig, "in_progress")
	apitest.SeedExec(t, m.Database, "the check-state settler has read the new parent's Verification", `
		update check_state_serials set parent_verification_owed = null where issue_key = $1`, m.Issue.Key)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	cancel()
	apitest.WantStatus(t, "the daemon retires the merger's launch 1 while the issue is closed", m.Call(t, http.MethodDelete,
		"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
	if closed := m.Workflow(t); len(closed.CIFailures) != 0 {
		t.Fatalf("the closed issue started a fix: %+v", closed.CIFailures)
	}
	reopen()
	m.returnHeldWork(t, nil, "startup")
	m.requireOneFixStarted(t)
}

// TestAFailureAMergerHeldLeadsToItsFixAfterAStopReleasesEveryTask launches a generated merger on
// the settlement pull request at TaskWorkflowHead and fails the required check "CI / Startup" there
// while the merger holds the work. The parent's architect then cancels the issue, and the daemon
// stops the issue as it does: it closes every task the team holds, the producer's and the
// merger's, and opens each with the end proof of its launch after a person reopens the issue. Each
// row closes and opens the two tasks in one order. The failure the merger held is not lost: it
// starts the work's one fix, which the release leaves to the next take, and that take runs it.
func TestAFailureAMergerHeldLeadsToItsFixAfterAStopReleasesEveryTask(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"producer", "merger"} {
		t.Run("the "+first+"'s task first", func(t *testing.T) {
			t.Parallel()
			m := newBoundMergerFixture(t)
			_, cancel, reopen := cancelThroughParent(t, m.TaskWorkflowRig, "in_progress")
			apitest.SeedExec(t, m.Database, "the check-state settler has read the new parent's Verification", `
				update check_state_serials set parent_verification_owed = null where issue_key = $1`, m.Issue.Key)
			m.publish("no", "fail", "failure")
			m.requireHeldFailure(t)
			cancel()
			attempts := []string{m.work, m.merger}
			if first == "merger" {
				slices.Reverse(attempts)
			}
			releases := make([]workflowstore.TaskRelease, len(attempts))
			for i, attempt := range attempts {
				releases[i] = m.closeTask(t, attempt)
			}
			m.requireNoFix(t, "while the issue is closed")
			reopen()
			for _, closed := range releases {
				m.openTask(t, closed)
			}
			m.requireNextTakeRunsTheFix(t)
		})
	}
}

// TestAFailureWhileTheIssueIsClosedStartsTheProducersFixAtTheReopen passes a producer's work on the
// settlement pull request at TaskWorkflowHead, with no merger of it launched. The parent's architect
// cancels the issue, and the required check "CI / Startup" fails at that head while the issue is
// closed. A closed issue starts no fix. A person reopens the issue with no new check result, and
// the failure then starts the work's one fix:
//   - the producer's team holds its task across the close and the reopen: the daemon takes the grouped Return;
//   - the daemon released the producer's task before the close: its kept result's fix waits for the
//     next take, and that take runs it;
//   - the daemon closes the producer's task while the issue is closed and opens it after the reopen:
//     the open starts the fix, which waits for the next take, and that take runs it;
//   - the issue has a child that a person closed before the cancel, and the person reopens that
//     child where the parent-status rule holds: the write reopens the issue as the child's closed
//     ancestor, and the daemon takes the grouped Return;
//
// The control fails the check and takes the grouped Return while the issue is open.
func TestAFailureWhileTheIssueIsClosedStartsTheProducersFixAtTheReopen(t *testing.T) {
	t.Parallel()
	const ancestor = "a reopen of the issue's child reopens the issue above it"
	for _, row := range []string{
		"the team holds the task",
		"the task was released before the close",
		"the task closes while the issue is closed and opens after the reopen",
		ancestor,
		"control: the issue is open",
	} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			m := reviewedWorkAt(t, apitest.TaskWorkflowHead, "")
			_, cancel, reopen := cancelThroughParent(t, m.TaskWorkflowRig, "in_progress")
			settled := func() {
				t.Helper()
				apitest.SeedExec(t, m.Database, "the check-state settler has read the new parent's Verification", `
					update check_state_serials set parent_verification_owed = null where issue_key = $1`, m.Issue.Key)
			}
			settled()
			if row == "control: the issue is open" {
				m.publish("no", "fail", "failure")
				m.requireFailedCheck(t)
				m.returnHeldWork(t, nil, "startup")
				m.requireOneFixStarted(t)
				return
			}
			if row == "the task was released before the close" {
				m.openTask(t, m.closeTask(t, m.work))
			}
			var child string
			if row == ancestor {
				child = m.closedChild(t)
			}
			cancel()
			var closed workflowstore.TaskRelease
			if row == "the task closes while the issue is closed and opens after the reopen" {
				closed = m.closeTask(t, m.work)
			}
			settled()
			m.publish("no", "fail", "failure")
			m.requireFailedCheck(t)
			m.requireNoFix(t, "while the issue is closed")
			if row == ancestor {
				m.reopenChildUnderTheRule(t, child)
			} else {
				reopen()
			}
			switch row {
			case "the team holds the task", ancestor:
				m.returnHeldWork(t, nil, "startup")
				m.requireOneFixStarted(t)
			case "the task was released before the close":
				m.requireNextTakeRunsTheFix(t)
			default:
				m.requireNoFix(t, "while the producer's task is closed")
				m.openTask(t, closed)
				m.requireNextTakeRunsTheFix(t)
			}
		})
	}
}

// closedChild files a child of m's issue in the issue's project, and a person closes it.
func (m boundMergerFixture) closedChild(t *testing.T) string {
	t.Helper()
	child := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "file a child of the issue",
		apitest.DispatchRequest(t, m.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(m.Issue.Key), "parent": m.Issue.Key, "title": "A child of the work", "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "a person closes the child", apitest.DispatchRequest(t, m.Handler, http.MethodPatch, "/api/v2/issues/"+child.Key,
		map[string]any{"status": "done"}, "alice"), http.StatusOK)
	return child.Key
}

// reopenChildUnderTheRule has the parent-status rule hold in the project of m's issue, and a person
// reopens child. The rule reopens the closed issues above the child in that write.
func (m boundMergerFixture) reopenChildUnderTheRule(t *testing.T, child string) {
	t.Helper()
	api.ServerDepsForTest(m.Served).ParentStatusRule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{
		Projects: []string{core.LegionProjectOfForTest(m.Issue.Key)}})
	apitest.WantStatus(t, "a person reopens the child", apitest.DispatchRequest(t, m.Handler, http.MethodPatch, "/api/v2/issues/"+child,
		map[string]any{"status": "todo"}, "alice"), http.StatusOK)
	if closed := m.Workflow(t); !closed.Open {
		t.Fatalf("UNKNOWN: the child's reopen left the issue above it closed, so the row measures nothing")
	}
}

func (m boundMergerFixture) requireFailedCheck(t *testing.T) {
	t.Helper()
	if w := m.Workflow(t); !slices.ContainsFunc(w.Checks, func(set workflowstore.TaskCheckSet) bool {
		return set.Current && set.Repository == apitest.SettlementRepo && set.Head == apitest.TaskWorkflowHead &&
			slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
				return check.ID == "startup" && check.State == "no" && check.Reason == "fail" && check.Cursor > 0
			})
	}) {
		t.Fatalf("UNKNOWN: the required failure is not recorded at the producer's head: %+v", w.Checks)
	}
}

func (m boundMergerFixture) requireNextTakeRunsTheFix(t *testing.T) {
	t.Helper()
	released := m.requireReadyForOneFix(t)
	m.requireTakeHoldsTheFix(t, released, m.Take(t, "work", m.Team))
}
