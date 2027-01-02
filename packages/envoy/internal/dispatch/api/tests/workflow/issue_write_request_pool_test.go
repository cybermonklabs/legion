//go:build testhooks

package workflow_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func onRequestPoolWithClosedTasks(t *testing.T, rig *testserver.RouteTour, rowSecurity bool, write func()) {
	t.Helper()
	role := store.OpenRole
	if rowSecurity {
		role = store.RequestRole
		storetest.TurnRowSecurityOn(t, rig.Database)
	}
	testserver.CloseToRequests(t, rig.Database, "workflow_task_slots", "workflow_task_attempts")
	api.ServerDepsForTest(rig.Served).Requests = storetest.RequestAsReleased(t, rig.Database)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	system := rig.Handler
	rig.Handler = testserver.MovedToRequests(t, rig.Served, system, &roles, "PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}")
	write()
	rig.Handler = system
	roles.Load().Require(t, "the write of the issue", role)
}

// TestAReopeningOnTheRequestPoolStartsTheFixThatItsTaskOwes fails a check of a task while its issue is closed, and a person
// reopens the issue, or the closed child below it, with the route on the request pool. The fix starts, though no request
// may read a stored task.
func TestAReopeningOnTheRequestPoolStartsTheFixThatItsTaskOwes(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name               string
		rowSecurity, above bool
	}{
		{"the issue, with row security off", false, false},
		{"the issue, with row security on", true, false},
		{"the issue above, with row security on", true, true},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			m := reviewedWorkAt(t, apitest.TaskWorkflowHead, "")
			_, cancel, reopen := cancelThroughParent(t, m.TaskWorkflowRig, "in_progress")
			settled := func() {
				t.Helper()
				apitest.SeedExec(t, m.Database, "the check-state settler has read the new parent's Verification", `
					update check_state_serials set parent_verification_owed = null where issue_key = $1`, m.Issue.Key)
			}
			settled()
			var child string
			if state.above {
				child = m.closedChild(t)
			}
			cancel()
			settled()
			m.publish("no", "fail", "failure")
			m.requireFailedCheck(t)
			m.requireNoFix(t, "while the issue is closed")
			onRequestPoolWithClosedTasks(t, m.RouteTour, state.rowSecurity, func() {
				if state.above {
					m.reopenChildUnderTheRule(t, child)
				} else {
					reopen()
				}
			})
			m.returnHeldWork(t, nil, "startup")
			m.requireOneFixStarted(t)
		})
	}
}

// TestAFoldOnTheRequestPoolRevokesTheAttemptOfItsTask folds an issue whose task runs, with the route on the request pool. The
// attempt is revoked, though no request may read a stored task.
func TestAFoldOnTheRequestPoolRevokesTheAttemptOfItsTask(t *testing.T) {
	t.Parallel()
	for name, rowSecurity := range map[string]bool{"with row security off": false, "with row security on": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			apitest.WantStatus(t, "move the issue to testing", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
				map[string]any{"status": "testing"}), http.StatusOK)
			parent, _, _ := cancelThroughParent(t, rig, "testing")
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			attempt := rig.Take(t, "work", uuid.NewString())
			revoked := func() (is bool) {
				t.Helper()
				if err := rig.Database.Pool.QueryRow(t.Context(), `select a.task->'revoked_by_fold' is not distinct from 'true'::jsonb
					from workflow_task_attempts a where a.issue_key = $1 and a.id = $2::uuid`, rig.Issue.Key, attempt).Scan(&is); err != nil {
					t.Fatalf("read the attempt %s: %v", attempt, err)
				}
				return is
			}
			if revoked() {
				t.Fatalf("the attempt %s is revoked before the fold", attempt)
			}
			architect := rig.Worker(t, "session-cancelling-architect")
			onRequestPoolWithClosedTasks(t, rig.RouteTour, rowSecurity, func() {
				apitest.WantStatus(t, "the parent's architect folds the issue", rig.Call(t, http.MethodPatch, "", architect, map[string]any{
					"status": "done", "folded_into": parent.Issue.Key, "fold_reason": "The parent carries the remaining work.",
					"expected_sequence": apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key),
				}), http.StatusOK)
			})
			if !revoked() {
				t.Errorf("the fold leaves the attempt %s in force", attempt)
			}
		})
	}
}

// TestARepositoryAndAGateOnTheRequestPoolMoveTheTasksOfTheIssue: the issue's new repository starts its running task again, and
// its new design gate makes the task wait, though no request may read a stored task.
func TestARepositoryAndAGateOnTheRequestPoolMoveTheTasksOfTheIssue(t *testing.T) {
	t.Parallel()
	const before, after = "acme/widgets", "acme/gadgets"
	for name, rowSecurity := range map[string]bool{"with row security off": false, "with row security on": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(before)
			rig.ServeRepositoryRead(after)
			write := func(as testserver.TourCaller, what string, fields map[string]any) {
				t.Helper()
				apitest.WantStatus(t, what, rig.Call(t, http.MethodPatch, "", as, fields), http.StatusOK)
			}
			person := testserver.TourPerson("alice")
			write(person, "give the issue a repository", map[string]any{"repo": before})
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			rig.Take(t, "work", uuid.NewString())
			apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
			attempts := func() int64 {
				t.Helper()
				return apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_attempts where issue_key = $1`, rig.Issue.Key)
			}
			source := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "work-scope.md", "# Scope\n\nThe cited work.\n").Artifact.ID
			attemptsBefore, revisionBefore := attempts(), rig.Revision(t, "work")
			var revisionBetween int64
			onRequestPoolWithClosedTasks(t, rig.RouteTour, rowSecurity, func() {
				write(person, "give the issue another repository", map[string]any{"repo": after})
				revisionBetween = apitest.CountRows(t, rig.Database, `select readiness_revision from workflow_task_slots where issue_key = $1 and task_id = 'work'`, rig.Issue.Key)
				write(rig.Daemon, "publish the issue's gate", map[string]any{
					"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": source, "holds": true}},
				})
			})
			if got := attempts(); got != attemptsBefore+1 {
				t.Errorf("the task has %d attempts after the issue's new repository, want %d", got, attemptsBefore+1)
			}
			if revisionBetween <= revisionBefore {
				t.Errorf("the new repository leaves the task's readiness at revision %d, want it above %d", revisionBetween, revisionBefore)
			}
			if got := rig.Revision(t, "work"); got <= revisionBetween {
				t.Errorf("the gate leaves the task's readiness at revision %d, want it above %d", got, revisionBetween)
			}
		})
	}
}

// TestTheDaemonOnTheRequestPoolLeavesTheDisplayOfATaskIssueToItsArchitect: whether the issue runs tasks decides the daemon's
// move to testing, and no request may read a stored task.
func TestTheDaemonOnTheRequestPoolLeavesTheDisplayOfATaskIssueToItsArchitect(t *testing.T) {
	t.Parallel()
	for name, rowSecurity := range map[string]bool{"with row security off": false, "with row security on": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			apitest.WantStatus(t, "give the issue to Legion", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
				map[string]any{"labels": []string{"legion"}}), http.StatusOK)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			rig.Take(t, "work", uuid.NewString())
			requireRefused := func() {
				t.Helper()
				apitest.RequireRefused(t, rig.Call(t, http.MethodPatch, "", rig.Daemon, map[string]any{"status": "testing"}),
					http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", "only the issue architect's proven session can move it to testing")
			}
			requireRefused()
			onRequestPoolWithClosedTasks(t, rig.RouteTour, rowSecurity, requireRefused)
		})
	}
}
