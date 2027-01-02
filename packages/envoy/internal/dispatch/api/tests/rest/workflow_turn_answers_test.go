//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	waitedRepo = "acme/widgets"
	waitedPull = 73
)

type waitedWrite struct {
	release  func()
	answered <-chan *httptest.ResponseRecorder
}

func sendWhileHeld(t *testing.T, tour *testserver.RouteTour, release func(), write *http.Request) waitedWrite {
	t.Helper()
	answered := apitest.StartResultRequest(tour.Handler, write)
	if response, early := storetest.AwaitWriterInMemory(t, tour.Database, "the write", answered); early {
		t.Fatalf("the write answered while its issue was busy: %d %s", response.Code, response.Body)
	}
	return waitedWrite{release: release, answered: answered}
}

func sendBehind(t *testing.T, tour *testserver.RouteTour, issue string, write *http.Request) waitedWrite {
	t.Helper()
	return sendWhileHeld(t, tour, recordHold(t, tour.Database, store.IssueOwner(issue)), write)
}

func (w waitedWrite) answer(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	w.release()
	return testwait.Receive(t, "the write that waited to answer", w.answered)
}

func (w waitedWrite) overtakenBy(t *testing.T, handler http.Handler, later *http.Request) (overtaking, waited *httptest.ResponseRecorder) {
	t.Helper()
	overtaking = testwait.Receive(t, "the later write to answer while the first one waits", apitest.StartResultRequest(handler, later))
	return overtaking, w.answer(t)
}

func otherProcess(t *testing.T, tour *testserver.RouteTour) http.Handler {
	t.Helper()
	handler, _ := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(tour.Served))
	return handler
}

func waitedRig(t *testing.T, tour *testserver.RouteTour) testserver.TaskWorkflowRig {
	t.Helper()
	issue := tour.Issue(t)
	return testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
}

func waitedPullRigs(t *testing.T) (waiting, other testserver.TaskWorkflowRig) {
	t.Helper()
	tour := testserver.NewRouteTour(t)
	waiting, other = waitedRig(t, tour), waitedRig(t, tour)
	waiting.ServeRepositoryRead(waitedRepo)
	for _, rig := range []testserver.TaskWorkflowRig{waiting, other} {
		testserver.SetDefaultRepository(t, tour.Handler, core.LegionProjectOfForTest(rig.Issue.Key), waitedRepo)
	}
	testserver.ServeOriginalPull(t, other, http.StatusOK, waitedRepo)
	return waiting, other
}

func waitedPullPlan(t *testing.T, rig testserver.TaskWorkflowRig) *http.Request {
	t.Helper()
	return rig.RequestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "check", "role": "reviewer", "repository": waitedRepo, "pull_request": waitedPull}},
	})
}

func olderServer(t *testing.T, database *store.Store) (leaves func()) {
	t.Helper()
	instance := apitest.RegisterQualifiedNeedFixtureProcess(t, database, 24)
	lastSeen := func(ago time.Duration) {
		apitest.SeedExec(t, database, "the older server's last heartbeat",
			`update server_processes set heartbeat_at = clock_timestamp() - make_interval(secs => $2) where instance = $1::uuid`, instance, ago.Seconds())
	}
	lastSeen(time.Minute)
	departed := []string{instance}
	apitest.FinishQualifiedNeedFixtureActivation(t, database, apitest.BeginQualifiedNeedFixtureActivation(t, database, departed), departed)
	return func() { lastSeen(processes.PruneAge) }
}

// If this test fails because it is brittle, delete it.
func TestAPlanThatWaitedTellsTheTeamThatHoldsTheWaitingIssueThen(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	producer, waiter := testserver.NewDependencyPlanIssue(t, tour, "work", "remaining"), testserver.NewDependencyPlanIssue(t, tour, "work")
	seedHeldQualifiedNeed(t, tour.Database, waiter, producer)
	testserver.SetDefaultRepository(t, tour.Handler, core.LegionProjectOfForTest(waiter.Issue.Key), "acme/source")
	apitest.SetIssueStatus(t, tour.Handler, waiter.Issue.Key, "backlog")
	taker, team := testserver.ActiveTaskTeam(t, tour)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(taker.Issue.Key))
	revision := testserver.ReadDependencyWorkflow(t, waiter.TaskWorkflowRig).PlanCustody.ReadinessRevision
	slot := lockstep.HoldRow(t, tour.Database, &lockstep.Hold{Name: "the waiting issue's plan slot"},
		`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)
		on conflict (issue_key, task_key) do update set task_id = excluded.task_id`, waiter.Issue.Key, workflowstore.PlanningTaskKey)
	taken := apitest.StartResultRequest(tour.Handler, waiter.RequestFor(t, http.MethodPost, "/tasks/@plan/take", taker.Daemon,
		apitest.OutsideTaskTakeBody(taker.Issue.Key, team, revision, "acme/source", "planner")))
	testwait.UntilBeforeAnswer(t, "the take to hold its issues and wait for the plan slot", "the take", taken, func() (int, bool) {
		waiting, err := storetest.LockWaiters(testwait.ReadingContext(t), slot.Tx)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	plan := sendWhileHeld(t, tour, slot.Release, producer.Selection(t, uuid.NewString(), 2, apitest.GraphTask("remaining"))).answer(t)
	apitest.RequireTaken(t, "the plan that removes the needed task", plan, http.StatusOK)
	apitest.RequireTaken(t, "the take of the waiting issue's plan", testwait.Receive(t, "the take to answer", taken), http.StatusOK)
	for issue, want := range map[string]int64{taker.Issue.Key: 1, waiter.Issue.Key: 0} {
		if told := apitest.CountRows(t, tour.Database, `select count(*) from comments where issue_key = $1 and author ->> 'id' = 'task-dependencies'`, issue); told != want {
			t.Errorf("%s is told %d times that the task is gone, want %d", issue, told, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAPlanThatWaitedTellsTheIssuesThatItBlocksThen(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, before, meanwhile string
		told                    int
	}{
		{"one that closed meanwhile", "in_progress", "done", 0},
		{"one that reopened meanwhile", "done", "in_progress", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			blocker, blocked := testserver.NewDependencyPlanIssue(t, tour, "work"), waitedRig(t, tour)
			apitest.EditToVersion(t, tour.Handler, blocker.Issue.Document, 2, map[string]any{
				"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
			})
			testserver.WriteRule7Issue(t, blocked, blocked.Issue.Key, map[string]any{"blocked_by": []string{blocker.Issue.Key}})
			testserver.WriteRule7Issue(t, blocked, blocked.Issue.Key, map[string]any{"status": test.before})
			told := func() int {
				return len(slices.DeleteFunc(apitest.IssueEventTypes(t, tour.Handler, blocked.Issue.Key), func(event string) bool {
					return event != model.IssueEligibilityChangedEventType
				}))
			}
			before := told()
			moved, plan := sendBehind(t, tour, blocker.Issue.Key, blocker.VersionSelection(t, blocker.Plan, 1, 2, apitest.GraphTask("work"))).
				overtakenBy(t, otherProcess(t, tour), blocked.RequestFor(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"status": test.meanwhile}))
			apitest.RequireTaken(t, "the plan", plan, http.StatusOK)
			apitest.RequireTaken(t, "the status of the blocked issue", moved, http.StatusOK)
			if got := told() - before; got != test.told {
				t.Errorf("the plan told the blocked issue %d times, want %d", got, test.told)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAPlanThatWaitedIsRefusedAPullRequestThatChanged(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		later   func(t *testing.T, waiting, other testserver.TaskWorkflowRig) (http.Handler, *http.Request)
		status  int
		refused string
	}{
		{
			name: "its head moved", status: http.StatusConflict, refused: "RUN_REPORT_CONFLICT",
			later: func(t *testing.T, waiting, _ testserver.TaskWorkflowRig) (http.Handler, *http.Request) {
				elsewhere := storetest.SingleConnection(t, waiting.Database)
				repositoryID, pullID := apitest.TestPullIDs(waitedRepo, waitedPull)
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if err := pgx.BeginFunc(r.Context(), elsewhere.Pool, func(tx pgx.Tx) error {
						if _, err := tx.Exec(r.Context(), `select pg_advisory_xact_lock(`+store.PullRequestHeadLockKey+`) from (values ($2::bigint)) pr(number)`, waitedRepo, waitedPull); err != nil {
							return err
						}
						_, err := tx.Exec(r.Context(), `
							insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, pull_repository_id, pull_request_id,
								event_at, checked_at, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
								verified_repository_pull_repository_id, verified_repository_pull_request_id)
							select $1, $2, $3, 'deps/x', 'main', 'open', $4, $5, at, at, $1, $3, at, $4, $5 from (values ('2026-12-01T02:00:00Z'::timestamptz)) moved(at)
							on conflict (lower(repo), number) do update set head_sha = excluded.head_sha, event_at = excluded.event_at, checked_at = excluded.checked_at,
								verified_repository_head_sha = excluded.verified_repository_head_sha, verified_repository_event_at = excluded.verified_repository_event_at,
								verified_repository_pull_repository_id = excluded.verified_repository_pull_repository_id, verified_repository_pull_request_id = excluded.verified_repository_pull_request_id`,
							waitedRepo, waitedPull, apitest.OriginalPullBaseCommit, repositoryID, pullID)
						return err
					}); err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
					}
				}), httptest.NewRequest(http.MethodPost, "/", nil)
			},
		},
		{
			name: "another issue's plan took it", status: http.StatusBadRequest, refused: "PLAN_INPUT",
			later: func(t *testing.T, waiting, other testserver.TaskWorkflowRig) (http.Handler, *http.Request) {
				return otherProcess(t, waiting.RouteTour), waitedPullPlan(t, other)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			waiting, other := waitedPullRigs(t)
			handler, later := test.later(t, waiting, other)
			changed, plan := sendBehind(t, waiting.RouteTour, waiting.Issue.Key, waitedPullPlan(t, waiting)).overtakenBy(t, handler, later)
			apitest.RequireRefused(t, plan, test.status, test.refused)
			apitest.RequireTaken(t, "the change of the pull request", changed, http.StatusOK)
			if bound := apitest.CountRows(t, waiting.Database, `select count(*) from workflow_task_pull_requests where issue_key = $1`, waiting.Issue.Key); bound != 0 {
				t.Errorf("the refused plan holds %d pull requests, want none", bound)
			}
		})
	}
}

func waitedLaunch(t *testing.T, rig testserver.TaskWorkflowRig) *http.Request {
	t.Helper()
	source, attempt, team, worker := uuid.NewString(), uuid.NewString(), uuid.NewString(), rig.Worker(t, "session-waited-input")
	place := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: waitedRepo}
	prepared := place
	prepared.Revision, prepared.PullRequest = apitest.TaskWorkflowHead, waitedPull
	apitest.WantStatus(t, "import the workflow with its prepared launch", rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": uuid.NewString(),
		"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "work", "role": "implementer", "merges": false},
			{"id": "check", "role": "reviewer", "merges": false, "needs": []string{"work"}, "repository": waitedRepo, "pull_request": waitedPull},
		}},
		"attempts": []map[string]any{
			{
				"id": source, "task": "work", "team_run": team, "current": true, "legacy_task": "work", "legacy_place": 1, "decision": "pass",
				"launches": []map[string]any{{"number": 1, "session": worker.Token, "retired": true, "binding_id": uuid.NewString(), "placement": place}},
				"report": map[string]any{"id": uuid.NewString(), "issue": rig.Issue.Key, "run": source, "launch": 1,
					"session": worker.Token, "status": report.Applied, "summary": "Finished", "commit": apitest.PreparedFixtureI},
			},
			{
				"id": attempt, "task": "check", "team_run": team, "current": true,
				"inputs": []map[string]any{{"attempt": source, "attests": false}}, "prepared_placement": prepared,
			},
		},
	}), http.StatusOK)
	return rig.RequestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, report.Binding{
		TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, attempt),
		Repository: waitedRepo, Revision: apitest.TaskWorkflowHead, PullRequest: waitedPull,
	})
}

// If this test fails because it is brittle, delete it.
func TestALaunchIsTakenWhileAPlanThatNamesItsPullRequestWaits(t *testing.T) {
	t.Parallel()
	waiting, launching := waitedPullRigs(t)
	launched, planned := sendBehind(t, waiting.RouteTour, waiting.Issue.Key, waitedPullPlan(t, waiting)).
		overtakenBy(t, waiting.Handler, waitedLaunch(t, launching))
	apitest.RequireTaken(t, "the launch", launched, http.StatusOK)
	apitest.RequireTaken(t, "the plan that waited", planned, http.StatusOK)
	if stored := apitest.CountRows(t, waiting.Database, `select count(*) from workflow_run_launches where issue_key = $1 and placement ->> 'pull_request' = $2`, launching.Issue.Key, "73"); stored != 1 {
		t.Errorf("%d launches of the pull request are stored, want one", stored)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it installs a process-wide document writer schema.
func TestAPlanThatWaitedAddsANeedByWhatItFindsThen(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	t.Run("the needed issue came to need this one", func(t *testing.T) {
		tour := testserver.NewRouteTour(t)
		apitest.ActivateQualifiedNeedFixture(t, tour.Database)
		waiting, other := testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work")
		needed, plan := sendBehind(t, tour, waiting.Issue.Key, waiting.Selection(t, uuid.NewString(), 2, apitest.GraphTask("work", other.Need("work")))).
			overtakenBy(t, otherProcess(t, tour), other.Selection(t, uuid.NewString(), 2, apitest.GraphTask("work", waiting.Need("work"))))
		apitest.RequireRefused(t, plan, http.StatusBadRequest, "PLAN_INPUT")
		apitest.RequireTaken(t, "the plan that needs the waiting plan's work", needed, http.StatusOK)
		waiting.AssertSelected(t, waiting.Plan)
	})
	t.Run("the last server of an older release left", func(t *testing.T) {
		tour := testserver.NewRouteTour(t)
		leaves := olderServer(t, tour.Database)
		waiting, other := testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work")
		selected := uuid.NewString()
		plan := sendBehind(t, tour, waiting.Issue.Key, waiting.Selection(t, selected, 2, apitest.GraphTask("work", other.Need("work"))))
		leaves()
		apitest.RequireTaken(t, "the plan", plan.answer(t), http.StatusOK)
		waiting.AssertSelected(t, selected)
	})
}

func takeThatNeedsAnotherIssue(t *testing.T, waiting, needed testserver.DependencyPlanIssue) *http.Request {
	t.Helper()
	team := uuid.NewString()
	take := func(rig testserver.DependencyPlanIssue) *http.Request {
		body := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))
		for _, slot := range testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig).Tasks {
			if slot.ID == "work" && len(slot.DependencyInputs) != 0 {
				body["dependency_inputs"] = slot.DependencyInputs
			}
		}
		return rig.RequestFor(t, http.MethodPost, "/tasks/"+testserver.SelectedDependencyTaskPath(t, rig, "work")+"/take", rig.Daemon, body)
	}
	source := apitest.GraphTask("work")
	source["repository"] = "example/producer"
	apitest.WantStatus(t, "select the needed work's repository", needed.Serve(needed.Selection(t, uuid.NewString(), 2, source)), http.StatusOK)
	seedHeldQualifiedNeed(t, needed.Database, waiting, needed)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the needed work", needed.Serve(take(needed)), http.StatusOK))
	worker := needed.Worker(t, "session-needed-work")
	binding := needed.Confirm(t, grant.Attempt, team, worker)
	apitest.WantStatus(t, "report the needed work", needed.Submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	return take(waiting)
}

// If this test fails because it is brittle, delete it.
func TestATakeThatWaitedIsJudgedByWhatItFindsThen(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T) (source testserver.TaskWorkflowRig, take *httptest.ResponseRecorder)
	}{
		{"its team's issue was admitted", func(t *testing.T) (testserver.TaskWorkflowRig, *httptest.ResponseRecorder) {
			source := testserver.NewTaskWorkflowRig(t)
			source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
			team := waitedRig(t, source.RouteTour)
			testserver.WriteRule7Issue(t, team, team.Issue.Key, map[string]any{"status": "todo", "labels": []string{"legion"}})
			apitest.WantStatus(t, "publish the team's architect", team.Call(t, http.MethodPut, "/role-holder-session-set", team.Daemon,
				map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-architect"}}}), http.StatusOK)
			admission := team.RequestFor(t, http.MethodPatch, "", team.Daemon, map[string]any{
				"status": "in_progress", "check_admission": true,
				"expected_sequence": apitest.CountRows(t, source.Database, `select last_seq from issues where key = $1`, team.Issue.Key),
			})
			admitted, take := sendBehind(t, source.RouteTour, source.Issue.Key, source.RequestFor(t, http.MethodPost, "/tasks/work/take", team.Daemon,
				apitest.OutsideTaskTakeBody(team.Issue.Key, uuid.NewString(), source.Revision(t, "work"), "acme/source", "implementer"))).
				overtakenBy(t, otherProcess(t, source.RouteTour), admission)
			if admitted.Code != http.StatusOK {
				t.Errorf("the admission of the team's issue: status=%d body=%s, want 200", admitted.Code, admitted.Body)
			}
			return source, take
		}},
		{"the last server of an older release left", func(t *testing.T) (testserver.TaskWorkflowRig, *httptest.ResponseRecorder) {
			tour := testserver.NewRouteTour(t)
			leaves := olderServer(t, tour.Database)
			waiting, needed := testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work")
			take := sendBehind(t, tour, waiting.Issue.Key, takeThatNeedsAnotherIssue(t, waiting, needed))
			leaves()
			return waiting.TaskWorkflowRig, take.answer(t)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source, take := test.scene(t)
			apitest.RequireTaken(t, "the take", take, http.StatusOK)
			if held := apitest.CountRows(t, source.Database, `select count(*) from workflow_task_attempts where issue_key = $1`, source.Issue.Key); held != 1 {
				t.Errorf("the source issue has %d attempts, want one", held)
			}
		})
	}
}

func TestATakeForATeamsIssueThatIsCreatedPastItsLocksIsRefused(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	team := waitedRig(t, source.RouteTour)
	project, number, _ := strings.Cut(team.Issue.Key, "-")
	last, err := strconv.Atoi(number)
	if err != nil {
		t.Fatalf("read the number of %s: %v", team.Issue.Key, err)
	}
	later, created := fmt.Sprintf("%s-%d", project, last+1), ""
	gate := storetest.NewStatementGate()
	config := source.Database.Pool.Config()
	config.ConnConfig.Tracer = gate
	_, handler, _ := testserver.OneConnectionServerOn(t, *api.ServerDepsForTest(source.Served), config)
	take := source.RequestFor(t, http.MethodPost, "/tasks/work/take", team.Daemon,
		apitest.OutsideTaskTakeBody(later, uuid.NewString(), source.Revision(t, "work"), "acme/source", "implementer"))
	gate.Arm(func(statement pgx.TraceQueryStartData) bool {
		return strings.Contains(statement.SQL, "select i.project_key, i.closed_at is null, i.last_seq, i.status")
	}, func(context.Context, *pgx.Conn) { created = source.IssueIn(t, project).Key })
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, take)
	if created != later {
		t.Fatalf("while the take read its task, %q was created, want %s", created, later)
	}
	apitest.RequireRefused(t, response, http.StatusForbidden, apicode.RunReportForbidden.Name(), "its own team's issue")
}
