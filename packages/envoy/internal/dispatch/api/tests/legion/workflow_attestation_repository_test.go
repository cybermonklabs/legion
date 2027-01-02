//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

func TestJoinedCheckRepositorySelectionAtPlanAndLaunch(t *testing.T) {
	const first, second = "acme/first", "acme/second"
	for _, tc := range []struct {
		name, invalid, valid string
		otherJoin            bool
		cause                string
	}{
		{"explicit repository without the joined inputs", second, first, false, "choose"},
		{"two joining repositories without a choice", "", second, true, "choose"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			producers := []struct{ task, repo, head string }{
				{"x1", first, strings.Repeat("a", 40)},
				{"x2", first, strings.Repeat("b", 40)},
				{"join-x", first, strings.Repeat("c", 40)},
				{"y1", second, strings.Repeat("d", 40)},
			}
			if tc.otherJoin {
				producers = append(producers, struct{ task, repo, head string }{"y2", second, strings.Repeat("e", 40)},
					struct{ task, repo, head string }{"join-y", second, strings.Repeat("f", 40)})
			}
			tasks := func(repo string) []map[string]any {
				attests, needs := []string{"x1", "x2", "y1"}, []string{"join-x"}
				definitions := []map[string]any{
					{"id": "x1", "role": "implementer", "repository": first, "merges": false},
					{"id": "x2", "role": "implementer", "repository": first, "merges": false},
					{"id": "join-x", "role": "joiner", "repository": first, "needs": []string{"x1", "x2"}, "merges": false},
					{"id": "y1", "role": "implementer", "repository": second, "merges": false},
				}
				if tc.otherJoin {
					attests, needs = append(attests, "y2"), append(needs, "join-y")
					definitions = append(definitions, map[string]any{"id": "y2", "role": "implementer", "repository": second, "merges": false},
						map[string]any{"id": "join-y", "role": "joiner", "repository": second, "needs": []string{"y1", "y2"}, "merges": false})
				}
				return append(definitions, map[string]any{"id": "check", "role": "reviewer", "repository": repo, "attests": attests, "needs": needs})
			}
			t.Run("registration", func(t *testing.T) {
				r := newJoinedInputRig(t)
				r.ServeRepositoryRead(first)
				r.ServeRepositoryRead(second)
				response := r.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), r.Daemon,
					map[string]any{"source": "default", "generation": 1, "tasks": tasks(tc.invalid)})
				apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
				for _, text := range []string{"task check", first, second, tc.cause} {
					if !strings.Contains(strings.ToLower(response.Body.String()), text) {
						t.Errorf("the rejection did not name %q: %s", text, response.Body.String())
					}
				}
				view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the rejected plan's issue",
					r.Call(t, http.MethodGet, "/workflow", r.Daemon, nil), http.StatusOK))
				if view.Plan != nil || len(view.Attempts) != 0 {
					t.Fatal("the repository refusal selected a plan or opened work")
				}
			})
			t.Run("launch", func(t *testing.T) {
				r := newJoinedInputRig(t)
				r.ServeRepositoryRead(first)
				r.ServeRepositoryRead(second)
				r.SetPlan(t, tasks(tc.valid)...)
				for _, producer := range producers {
					attempt := r.Take(t, producer.task, r.Team)
					worker := r.Worker(t, "session-repository-"+producer.task)
					binding := report.Binding{Session: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
						ReadinessRevision: r.LaunchRevision(t, attempt), Repository: producer.repo, Revision: producer.head}
					apitest.WantStatus(t, "confirm producer", r.Call(t, http.MethodPut,
						"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, binding), http.StatusOK)
					r.ReportFor(t, attempt, binding.BindingID, worker, report.Facts{Summary: "Finished " + producer.task, Commit: producer.head, Body: "{}"})
				}
				attempt := r.Take(t, "check", r.Team)
				worker := r.Worker(t, "session-repository-check")
				binding := report.Binding{Session: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
					ReadinessRevision: r.LaunchRevision(t, attempt), Repository: tc.invalid}
				apitest.SeedExec(t, r.Database, "restore the checker definition accepted by the earlier validator", `
					update workflow_task_attempts set task = case when $3 = '' then task - 'repository'
					else jsonb_set(task, '{repository}', to_jsonb($3::text)) end where issue_key = $1 and id = $2`,
					r.Issue.Key, attempt, tc.invalid)
				path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
				response := r.Call(t, http.MethodPut, path, r.Daemon, binding)
				apitest.RequireRefused(t, response, http.StatusBadRequest, "RUN_REPORT_INPUT")
				for _, text := range []string{"task check", first, second, tc.cause} {
					if !strings.Contains(strings.ToLower(response.Body.String()), text) {
						t.Errorf("the launch rejection did not name %q: %s", text, response.Body.String())
					}
				}
				if got := apitest.TaskAttemptIn(t, r.Workflow(t), attempt); got.LatestLaunch() != nil || got.Report != nil {
					t.Fatal("the repository refusal recorded a launch or receipt")
				}
				apitest.SeedExec(t, r.Database, "restore the repository selected by the author", `
					update workflow_task_attempts set task = jsonb_set(task, '{repository}', to_jsonb($3::text))
					where issue_key = $1 and id = $2`, r.Issue.Key, attempt, tc.valid)
				binding.Repository, binding.BindingID = tc.valid, uuid.NewString()
				wantHead := strings.Repeat("c", 40)
				if tc.otherJoin {
					wantHead = strings.Repeat("f", 40)
				}
				binding.Revision = wantHead
				response = r.Call(t, http.MethodPut, path, r.Daemon, binding)
				selected := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "start on the chosen joining repository", response, http.StatusOK))
				if selected.Placement == nil || selected.Placement.Repository != tc.valid || selected.Placement.Revision != wantHead {
					t.Fatalf("confirmed placement = %+v, want %s at %s", selected.Placement, tc.valid, wantHead)
				}
			})
		})
	}
}
