//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
)

// TestAStoppedLaunchCannotDeclareATaskWait binds the local team's launch of one task and an outside
// team's launch of the issue's other task, then a person parks an issue while both processes still
// run. The daemon then relays a task wait of each launch's session, as it does for a session
// of a stopped run while it has not yet heard of the stop. The stopped team's wait is refused and
// records nothing, at the park and after a later todo; the team that was not stopped still declares
// its wait. The control declares both waits with no stop.
func TestAStoppedLaunchCannotDeclareATaskWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		moves, outsideMoves      []string
		localStopped, outsideOff bool
	}{
		{name: "control: no stop"},
		{name: "a person's backlog", moves: []string{"backlog"}, localStopped: true},
		{name: "a person's backlog, then todo", moves: []string{"backlog", "todo"}, localStopped: true},
		{name: "a person's backlog of the outside team", outsideMoves: []string{"backlog"}, outsideOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "moved", "role": "implementer"})
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/source")
			team := uuid.NewString()
			worker := rig.Worker(t, "session-0123456789abcdef")
			attempt := rig.Take(t, "work", team)
			binding := rig.Confirm(t, attempt, team, worker)

			taker, outside := testserver.ActiveTaskTeam(t, rig.RouteTour)
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "an outside team takes the other task",
				rig.Call(t, http.MethodPost, "/tasks/moved/take", taker.Daemon, apitest.OutsideTaskTakeBody(
					taker.Issue.Key, outside, rig.Revision(t, "moved"), "acme/source", "implementer")), http.StatusOK))
			holder := taker.Worker(t, "session-outside-holder")
			holderBinding := uuid.NewString()
			apitest.WantStatus(t, "confirm the outside launch", rig.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind,
				taker.Daemon, map[string]any{"team_run": outside, "session": holder.Token, "binding_id": holderBinding,
					"readiness_revision": rig.LaunchRevision(t, grant.Attempt)}), http.StatusOK)

			for _, status := range tc.moves {
				apitest.SetIssueStatus(t, rig.Handler, rig.Issue.Key, status)
			}
			for _, status := range tc.outsideMoves {
				apitest.SetIssueStatus(t, rig.Handler, taker.Issue.Key, status)
			}
			waits := func(attempt string) (count int) {
				t.Helper()
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_waits where issue_key = $1 and attempt = $2::uuid`,
					rig.Issue.Key, attempt).Scan(&count); err != nil {
					t.Fatalf("read the waits of attempt %s: %v", attempt, err)
				}
				return count
			}
			declare := func(what string, daemon testserver.TourCaller, attempt, session, team, binding string, refused bool) {
				t.Helper()
				var task string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select task_key from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
					rig.Issue.Key, attempt).Scan(&task); err != nil {
					t.Fatalf("read the task of attempt %s: %v", attempt, err)
				}
				before := waits(attempt)
				declared := rig.Call(t, http.MethodPut, "/workflow/waits/"+uuid.NewString(), daemon, map[string]any{
					"task_wait": report.TaskWaitDeclaration{
						TaskWaitProof: report.TaskWaitProof{Task: task, Attempt: attempt, Launch: 1, Session: session, TeamRun: team, BindingID: binding},
						WaitingOn:     "the check result", WakeAt: time.Now().Add(time.Hour),
					},
				})
				after := waits(attempt)
				if !refused {
					apitest.WantStatus(t, what+" declares its wait after "+tc.name, declared, http.StatusOK)
					if after != before+1 {
						t.Fatalf("%s holds %d waits after its declaration, want %d", what, after, before+1)
					}
					return
				}
				if code, _ := testserver.RefusalOf(t, declared); declared.Code != http.StatusConflict || code != apicode.RunReportConflict.Name() {
					t.Errorf("%s's wait after %s answered %d %s: %s; want 409 %s", what, tc.name, declared.Code, code,
						declared.Body.String(), apicode.RunReportConflict.Name())
				}
				if after != before {
					t.Fatalf("%s holds %d waits after the stopped launch's declaration, want %d", what, after, before)
				}
			}
			declare("the local launch", rig.Daemon, attempt, worker.Token, team, binding, tc.localStopped)
			declare("the outside launch", taker.Daemon, grant.Attempt, holder.Token, outside, holderBinding, tc.outsideOff)
		})
	}
}

// TestAStoppedArchitectCannotDeclareAnAskWait gives an issue a proven architect whose session holds
// the bound launch of its team's plan grant, or an architect with no launch, and opens one ask of a
// person. A person then parks the issue. The daemon defers the first start of a later architect
// while a current ask wait stands, so the stopped session's ask wait is refused and records
// nothing: at icebox, and after backlog and a later todo, which a bound launch dates before its
// binding's cutoff. An architect with no launch is refused while the issue stays stopped. The
// controls declare the wait with no stop.
func TestAStoppedArchitectCannotDeclareAnAskWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		moves          []string
		bound, refused bool
	}{
		{name: "control: a bound architect, no stop", bound: true},
		{name: "a bound architect, a person's icebox", moves: []string{"icebox"}, bound: true, refused: true},
		{name: "a bound architect, a person's backlog, then todo", moves: []string{"backlog", "todo"}, bound: true, refused: true},
		{name: "control: an architect with no launch, no stop"},
		{name: "an architect with no launch, a person's backlog", moves: []string{"backlog"}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			architect := rig.Worker(t, "session-architect-0123456789")
			if tc.bound {
				team := uuid.NewString()
				testserver.ActivateTaskTeamRun(t, rig, team)
				custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the team's plan grant",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
				if custody == nil || custody.Attempt == "" {
					t.Fatalf("premise: the team holds no plan grant: %+v", custody)
				}
				apitest.WantStatus(t, "bind the architect's plan launch", rig.Call(t, http.MethodPut, "/runs/"+custody.Attempt+"/launches/1"+apitest.DurableReportBind,
					rig.Daemon, map[string]any{"team_run": team, "session": architect.Token, "binding_id": uuid.NewString(),
						"readiness_revision": custody.ReadinessRevision}), http.StatusOK)
			}
			testserver.PublishPeopleArchitect(t, rig.RouteTour, rig.Issue.Key, architect.Token, rig.Daemon)
			var launches int
			var proven bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select
					(select count(*) from workflow_run_launches where issue_key = $1 and session = $2),
					coalesce((select daemon_proven from issue_role_session_holders where issue_key = $1 and session = $2 and role = 'architect'), false)`,
				rig.Issue.Key, architect.Token).Scan(&launches, &proven); err != nil {
				t.Fatalf("read the architect's launches and holder row: %v", err)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.bound]; launches != want || !proven {
				t.Fatalf("premise: the architect holds %d launches and is daemon-proven %t; want %d and proven", launches, proven, want)
			}
			people := testserver.PeopleReviewFixture{Tour: rig.RouteTour, Issue: rig.Issue, Architect: architect, Daemon: rig.Daemon,
				Person: testserver.TourPerson("alice"), Path: "/api/v2/issues/" + rig.Issue.Key}
			ask := people.Open(t)
			for _, status := range tc.moves {
				apitest.SetIssueStatus(t, rig.Handler, rig.Issue.Key, status)
			}
			waits := func() (count int) {
				t.Helper()
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_people_waits where issue_key = $1`,
					rig.Issue.Key).Scan(&count); err != nil {
					t.Fatalf("read the issue's ask waits: %v", err)
				}
				return count
			}
			declared := people.Declaration(t, ask, uuid.NewString(), nil)
			if !tc.refused {
				apitest.WantStatus(t, "the architect declares its ask wait after "+tc.name, declared, http.StatusOK)
				if got := waits(); got != 1 {
					t.Fatalf("the issue holds %d ask waits after the declaration, want 1", got)
				}
				return
			}
			if code, _ := testserver.RefusalOf(t, declared); declared.Code != http.StatusConflict || code != apicode.RunReportConflict.Name() {
				t.Errorf("the architect's ask wait after %s answered %d %s: %s; want 409 %s", tc.name, declared.Code, code,
					declared.Body.String(), apicode.RunReportConflict.Name())
			}
			if got := waits(); got != 0 {
				t.Fatalf("the issue holds %d ask waits after the stopped architect's declaration, want 0", got)
			}
		})
	}
}
