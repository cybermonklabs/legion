//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTaskConfirmationRetriesAtALaterReadyRevisionWithoutTakingAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	originalBase := strings.Repeat("b", 40)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	if _, err := rig.Database.Pool.Exec(t.Context(), storetest.WindowSeed(`
		insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`), repo, originalBase); err != nil {
		t.Fatal(err)
	}
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	initial := rig.LaunchRevision(t, attempt)
	worker := rig.Worker(t, "session-0123456789abcdef")
	binding := uuid.NewString()
	confirm := func(team string, revision int64, status int, operation string) *report.Confirmation {
		t.Helper()
		response := apitest.WantStatus(t, operation, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": revision,
			"repository": repo, "revision": apitest.TaskWorkflowHead,
		}), status)
		if status != http.StatusOK {
			return nil
		}
		confirmation := apitest.DecodeBody[report.Confirmation](t, response)
		return &confirmation
	}

	apitest.WantStatus(t, "select a revised plan with the same work", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": true}},
	}), http.StatusOK)
	confirm(team, initial, http.StatusConflict, "refuse a pre-edit confirmation")
	after := rig.Snapshot(t)
	if len(after.Tasks) != 1 || after.Tasks[0].Attempt != attempt || after.Tasks[0].TeamRun != team || after.Tasks[0].ReadinessRevision <= initial {
		t.Fatalf("refused confirmation changed the grant or lacked a new readiness revision: %+v", after.Tasks)
	}
	if slot := after.Tasks[0]; slot.Ready || slot.LaunchReady == nil || !*slot.LaunchReady {
		t.Fatalf("later snapshot must show the held grant ready to launch without making it available to take: %+v", slot)
	}
	if len(after.Attempts) != 1 || after.Attempts[0].ID != attempt || len(after.Attempts[0].Launches) != 0 {
		t.Fatalf("refused confirmation recorded a launch or changed the attempt: %+v", after.Attempts)
	}
	current := after.Tasks[0].ReadinessRevision
	confirm(uuid.NewString(), current, http.StatusConflict, "refuse a different team at the current revision")
	launch := confirm(team, current, http.StatusOK, "confirm the original grant on the later revision")
	if launch.ReviewBase != originalBase {
		t.Fatalf("the initial confirmation carried review base %q, want %q", launch.ReviewBase, originalBase)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		update workflow_task_readiness_base_tips set sha = $2, observed_at = clock_timestamp() where repo = $1`, repo, strings.Repeat("c", 40)); err != nil {
		t.Fatal(err)
	}
	retried := confirm(team, current, http.StatusOK, "confirm the same launch after the repository base moved")
	if retried.ReviewBase != originalBase {
		t.Fatalf("the retry replaced the original review base %q with %q", originalBase, retried.ReviewBase)
	}
	confirmed := rig.Snapshot(t)
	if len(confirmed.Attempts) != 1 || confirmed.Attempts[0].ID != attempt {
		t.Fatalf("confirmation created another attempt: %+v", confirmed.Attempts)
	}
	launches := confirmed.Attempts[0].Launches
	if len(launches) != 1 || launches[0].Number != 1 || launches[0].Session != worker.Token {
		t.Fatalf("want one confirmed launch of the original grant for %s, got %+v", worker.Token, launches)
	}

	for _, query := range []string{"", apitest.DurableReportBind} {
		name := "unmarked launch remains observation-only"
		if query != "" {
			name = "marked launch can submit after its worker binds"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-task-report-provenance")
			path := "/runs/" + attempt + "/launches/1"
			input := report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, attempt)}
			apitest.WantStatus(t, "confirm the launch before a worker session is known",
				rig.Call(t, http.MethodPut, path+query, rig.Daemon, input), http.StatusOK)
			facts := report.Facts{Summary: "Completed the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			unbound := report.Submission{Launch: 1, BindingID: input.BindingID, Facts: facts}
			apitest.RequireRefused(t, rig.Serve(rig.ReportRequest(t, attempt, rig.Daemon, unbound, uuid.NewString())),
				http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
			changedQuery := apitest.DurableReportBind
			if query != "" {
				changedQuery = ""
			}
			input.Session = worker.Token
			apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path+changedQuery, rig.Daemon, input),
				http.StatusConflict, "RUN_REPORT_CONFLICT")
			apitest.WantStatus(t, "bind the worker under the original confirmation query",
				rig.Call(t, http.MethodPut, path+query, rig.Daemon, input), http.StatusOK)
			apitest.WantStatus(t, "exactly replay the binding",
				rig.Call(t, http.MethodPut, path+query, rig.Daemon, input), http.StatusOK)
			apitest.WantStatus(t, "read eligibility for the proven bound worker",
				rig.Call(t, http.MethodGet, path+"?task=work", worker, nil), http.StatusOK)
			reply := rig.Submit(t, attempt, input.BindingID, worker, facts)
			if query == "" {
				apitest.RequireRefused(t, reply, http.StatusConflict, "RUN_REPORT_CONFLICT")
			} else {
				apitest.WantStatus(t, "submit evidence for the confirmed and bound launch", reply, http.StatusOK)
			}
		})
	}
}

func TestFirstTaskLaunchKeepsItsConfirmedReportRoute(t *testing.T) {
	t.Parallel()
	const marked = "?report_write_route=reports"
	const repository = "acme/widgets"
	for _, first := range []struct{ name, query, route string }{
		{"confirmed durable", marked, "reports"},
		{"earlier binding", "", ""},
	} {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repository)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-0123456789abcdef")
			path := "/runs/" + attempt + "/launches/1"
			binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(),
				ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: repository, Revision: apitest.TaskWorkflowHead}
			readSession := func() string {
				t.Helper()
				attempts := rig.Snapshot(t).Attempts
				if len(attempts) != 1 || attempts[0].ID != attempt || len(attempts[0].Launches) != 1 {
					t.Fatalf("expected one launch in the selected task attempt, got %+v", attempts)
				}
				if got := attempts[0].Launches[0].ReportWriteRoute; got != first.route {
					t.Fatalf("snapshot carried route %q for the held launch, want %q", got, first.route)
				}
				return attempts[0].Launches[0].Session
			}
			confirm := func(query, stage string) {
				t.Helper()
				answer := apitest.WantStatus(t, stage, rig.Call(t, http.MethodPut, path+query, rig.Daemon, binding), http.StatusOK)
				got := apitest.DecodeBody[struct {
					ReportWriteRoute string `json:"report_write_route"`
				}](t, answer)
				if got.ReportWriteRoute != first.route {
					t.Fatalf("%s returned route %q, want %q", stage, got.ReportWriteRoute, first.route)
				}
			}
			confirm(first.query, "confirm the launch before a worker is known")
			if got := readSession(); got != "" {
				t.Fatalf("the initial confirmation unexpectedly bound %q", got)
			}
			binding.Session = worker.Token
			changed := marked
			if first.query != "" {
				changed = ""
			}
			apitest.WantStatus(t, "refuse a different route while binding the worker",
				rig.Call(t, http.MethodPut, path+changed, rig.Daemon, binding), http.StatusConflict)
			if got := readSession(); got != "" {
				t.Fatalf("the refused change filled the worker session %q", got)
			}
			confirm(first.query, "bind the worker under the original route")
			confirm(first.query, "replay the exact worker binding")
			if got := readSession(); got != worker.Token {
				t.Fatalf("the exact binding recorded %q, want %q", got, worker.Token)
			}
		})
	}
}
