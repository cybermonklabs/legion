//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func fenceTaskRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	rig, memory := newFenceRowsRig(t, testserver.TestServerOptions{})
	const architect, repository = "session-architect", "acme/source"
	daemon := apitest.DaemonSessionOf(fenceTestProject)
	file := func(title string) string {
		return apitest.CreatedIssue(t, "file "+title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fenceTestProject, "title": title, "force": true,
		})).Key
	}
	issue, borrower, queued := rig.issues[fenceTestProject], file("The team that takes another issue's task"), file("The queued issue")
	source := rig.issues[fenceOtherProject]
	team, planID := uuid.NewString(), uuid.NewString()
	implementer := map[string]any{"id": "implementer", "role": "implementer", "type": "implementation", "needs": []string{}}
	tester := map[string]any{"id": "tester", "role": "tester", "type": "testing", "needs": []string{"implementer"}, "attests": []string{"implementer"}}
	var document string

	activate := func(t *testing.T, key string) {
		t.Helper()
		rig.handOver(t, key, "in_progress")
		apitest.WantStatus(t, "publish the architect of "+key, rig.Serve(rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+key+"/role-holder-session-set", 2,
			map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect}}, "actor": daemon})), http.StatusOK)
	}
	workflow := func(t *testing.T, key string) legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the workflow of "+key,
			rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil), http.StatusOK))
	}
	slot := func(t *testing.T, key string) workflowstore.TaskSlot {
		t.Helper()
		return apitest.TaskSlotIn(t, *workflow(t, key).TaskWorkflow, "implementer")
	}
	taskWrite := func(t *testing.T, key, taskKey, operation string, body map[string]any) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, "/api/v2/issues/"+key+"/tasks/"+url.PathEscape(taskKey)+operation, 2, body)
	}
	internalRelease := func(t *testing.T, taskKey string, body map[string]any) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, core.InternalPrefix+"/issues/"+issue+"/tasks/"+url.PathEscape(taskKey)+"/release", 2, body)
	}
	putPlan := func(t *testing.T, fields map[string]any) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+planID, 2, apitest.WithFields(map[string]any{
			"generation": 1, "plan_group": "owner", "production_check_role": "tester",
			"plan_attempt": workflow(t, issue).PlanCustody.Attempt, "architect_session": architect, "actor": daemon,
		}, fields))
	}

	admissions := func(version string) []fenceRouteWrite {
		key := "legion:admission:" + uuid.NewString()
		write := func(key string) func(*testing.T) *http.Request {
			return func(t *testing.T) *http.Request {
				return rig.admissionWrite(t, version, queued, 2, apitest.IssueLastSeq(t, rig.Database, queued), key)
			}
		}
		return []fenceRouteWrite{
			{route: "PATCH /api/" + version + "/issues/{key}", also: "a checked admission under an Idempotency-Key", key: key,
				before: func(t *testing.T) { rig.handOver(t, queued, "todo") }, request: write(key),
				admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
					answer := apitest.DecodeBody[core.IssuePatchAnswer](t, response)
					if !answer.AdmissionChecked || answer.Status != "in_progress" {
						t.Fatalf("the matching-epoch request did not admit the issue: %s", response.Body.String())
					}
				}},
			{route: "PATCH /api/" + version + "/issues/{key}", also: "an admission check without a key", reads: true, request: write(""),
				admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
					if !apitest.DecodeBody[core.IssuePatchAnswer](t, response).AdmissionChecked {
						t.Fatalf("the admission check was not made: %s", response.Body.String())
					}
				}},
		}
	}
	return rig, memory, slices.Concat([]fenceRouteWrite{
		{route: "POST /api/v2/issues/{key}/tasks/{task}/take", also: "the issue's plan task",
			before: func(t *testing.T) { activate(t, issue) }, request: func(t *testing.T) *http.Request {
				return taskWrite(t, issue, workflowstore.PlanningTaskKey, "/take", apitest.TakeTaskBody(team, uuid.NewString(), workflow(t, issue).PlanCustody.ReadinessRevision))
			}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
				grant := apitest.DecodeBody[report.TaskGrant](t, response)
				if grant.Attempt == "" || workflow(t, issue).PlanCustody.Attempt != grant.Attempt {
					t.Fatalf("the admitted plan take left no matching custody: %s", response.Body.String())
				}
			}},
		{route: "PUT /api/internal/issues/{key}/plan", request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPut, core.InternalPrefix+"/issues/"+issue+"/plan", 2, map[string]any{
				"id": planID, "generation": 1, "source": "default", "plan_group": "owner", "tasks": []any{implementer, tester},
				"plan_attempt": workflow(t, issue).PlanCustody.Attempt, "architect_session": architect,
			})
		}},
		{route: "PUT /api/v2/issues/{key}/plans/{id}", request: func(t *testing.T) *http.Request {
			return putPlan(t, map[string]any{"source": "default", "tasks": []any{implementer, tester}})
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if selected := workflow(t, issue).TaskWorkflow; selected == nil || len(selected.Tasks) == 0 {
				t.Fatalf("the admitted plan selected no task slots: %s", response.Body.String())
			}
		}},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/take", request: func(t *testing.T) *http.Request {
			ready := slot(t, issue)
			return taskWrite(t, issue, ready.Key, "/take", apitest.TakeTaskBody(team, uuid.NewString(), ready.ReadinessRevision))
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			grant := apitest.DecodeBody[report.TaskGrant](t, response)
			if grant.Attempt == "" || slot(t, issue).Attempt != grant.Attempt {
				t.Fatalf("the admitted take left no matching attempt: %s", response.Body.String())
			}
		}},
		{route: "POST /api/internal/issues/{key}/tasks/{task}/hand-back", request: func(t *testing.T) *http.Request {
			held := slot(t, issue)
			return rig.daemonWrite(t, http.MethodPost, core.InternalPrefix+"/issues/"+issue+"/tasks/"+url.PathEscape(held.Key)+"/hand-back", 2,
				report.TaskHandBackInput{TeamRun: team, Attempt: held.Attempt, Launch: 1, BindingID: uuid.NewString(), ReleaseID: uuid.NewString()})
		}},
		{route: "POST /api/internal/issues/{key}/tasks/{task}/release", also: "the close", request: func(t *testing.T) *http.Request {
			held := slot(t, issue)
			return internalRelease(t, held.Key, map[string]any{"state": report.TaskClosed, "team_run": team, "attempt": held.Attempt})
		}},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/release/close", request: func(t *testing.T) *http.Request {
			held := slot(t, issue)
			return taskWrite(t, issue, held.Key, "/release/close", map[string]any{"team_run": team, "attempt": held.Attempt})
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			release := apitest.DecodeBody[report.TaskRelease](t, response)
			if held := slot(t, issue); held.ClosedAt == nil || release.ReleaseID == "" || held.ReleaseID != release.ReleaseID {
				t.Fatalf("the admitted close left no matching release: %s", response.Body.String())
			}
		}},
		{route: "POST /api/internal/issues/{key}/tasks/{task}/release", also: "the open", request: func(t *testing.T) *http.Request {
			closed := slot(t, issue)
			return internalRelease(t, closed.Key, map[string]any{"state": report.TaskOpened, "team_run": team, "release_id": closed.ReleaseID, "ended": []any{}})
		}},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/release/open", request: func(t *testing.T) *http.Request {
			closed := slot(t, issue)
			return taskWrite(t, issue, closed.Key, "/release/open", map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []any{}})
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if held := slot(t, issue); held.ClosedAt != nil || held.Attempt != "" || held.ReleaseID == "" {
				t.Fatalf("the admitted open retained custody: %s", response.Body.String())
			}
		}},
		{route: "PUT /api/v2/issues/{key}/plans/{id}", also: "the owner's plan that cancels a task", before: func(t *testing.T) {
			writer := apitest.LiveNamedToken(rig.caller.Jkt)
			writer.Session, writer.Projects = architect, []string{fenceTestProject}
			rig.Broker.Says(architect, writer)
			path := "/api/v1/issues/" + issue + "/artifacts"
			uploaded := rig.Serve(rig.caller.Presenting(t, http.MethodPost, path, architect, map[string]any{
				"name": "plan.md", "content": ":::plan_task{#implementer}\nBuild the work.\n:::\n\n:::plan_task{#replacement}\nCheck the work.\n:::\n",
				"precondition": apitest.UploadBaseNamed(t, rig.Handler, path, "plan.md"),
			}))
			document = apitest.DecodeBody[apitest.UploadedArtifact](t, apitest.WantStatus(t, "the architect writes the plan", uploaded, http.StatusCreated)).Artifact.ID
		}, request: func(t *testing.T) *http.Request {
			return putPlan(t, map[string]any{"source": "owner", "artifact_id": document, "version": 1,
				"tasks":         []any{implementer, apitest.GraphTester("replacement", "implementer")},
				"cancellations": []map[string]string{{"task": "tester", "reason": "The replacement checker covers the work."}}})
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if !apitest.TaskSlotIn(t, *workflow(t, issue).TaskWorkflow, "tester").Cancelled {
				t.Fatalf("the admitted owner's plan did not cancel the tester: %s", response.Body.String())
			}
		}},
		{route: "POST /api/v2/issues/{key}/tasks/{task}/take", also: "another project's task, with the team's own plan task", before: func(t *testing.T) {
			testserver.SetDefaultRepository(t, rig.Handler, fenceOtherProject, repository)
			apitest.WantStatus(t, "FENCEB's daemon selects its task plan", rig.Serve(rig.caller.Presenting(t, http.MethodPut,
				"/api/v2/issues/"+source+"/plans/"+uuid.NewString(), fenceDaemonTokenOf(fenceOtherProject), map[string]any{
					"generation": 1, "source": "default", "tasks": []any{implementer}, "actor": apitest.DaemonSessionOf(fenceOtherProject),
				})), http.StatusOK)
			activate(t, borrower)
		}, request: func(t *testing.T) *http.Request {
			ready := slot(t, source)
			return taskWrite(t, source, ready.Key, "/take", apitest.OutsideTaskTakeBody(borrower, uuid.NewString(), ready.ReadinessRevision, repository, "implementer"))
		}, admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			grant := apitest.DecodeBody[report.TaskGrant](t, response)
			if grant.Attempt == "" || slot(t, source).Attempt != grant.Attempt || workflow(t, borrower).PlanCustody.Attempt == "" {
				t.Fatalf("the outside take did not store both custodians: %s", response.Body.String())
			}
		}},
	}, admissions("v1"), admissions("v2"))
}

func (rig *fenceRig) handOver(t *testing.T, issue, status string) {
	t.Helper()
	apitest.WantStatus(t, "hand "+issue+" to Legion in "+status, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"labels_add": []string{"legion"}, "status": status}), http.StatusOK)
}

func (rig *fenceRig) admissionWrite(t *testing.T, version, issue string, epoch int64, sequence int, key string) *http.Request {
	t.Helper()
	body := map[string]any{"expected_sequence": sequence, "check_admission": true, "actor": apitest.DaemonSessionOf(fenceTestProject)}
	if key != "" {
		body["status"] = "in_progress"
	}
	request := rig.daemonWrite(t, http.MethodPatch, "/api/"+version+"/issues/"+issue, epoch, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}
