//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRecordsOfABusyIssueAndTheSettingsOfABusyProjectWaitWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, process *turnProcess) turnScene
	}{
		{"an issue's records", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: slices.Concat(
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("constraint %d", i), method: http.MethodPost, target: "/api/v1/issues/" + busy + "/constraints",
							body: map[string]any{"standard": fmt.Sprintf("Standard %d", i), "reference": "section 1"},
						}
					}),
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("lens %d", i), method: http.MethodPost, target: "/api/v2/issues/" + busy + "/lenses",
							body: map[string]any{"on": "dispatch://" + busy, "kind": "trade-off"},
						}
					}),
				),
			}
		}},
		{"a project's settings", func(t *testing.T, process *turnProcess) turnScene {
			repository := func(repo string) turnRequest {
				return turnRequest{
					name: "the default repository " + repo, method: http.MethodPut, target: "/api/v1/projects/TEST/default-repository",
					body: map[string]any{"repo": repo},
				}
			}
			return turnScene{
				holds: repository("acme/held"),
				wait: slices.Concat(
					turnRequests(turnWriters/2, func(i int) turnRequest { return repository(fmt.Sprintf("acme/widgets-%d", i)) }),
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("default assignee %d", i), method: http.MethodPut, target: "/api/v1/projects/TEST/default-assignee",
							body: map[string]any{"assignee": "alice"},
						}
					}),
				),
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requireTurnScene(t, test.scene)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAV2WriteOfARecordThatWaitsPastTheLimitNamesItsRefusalInItsDocument(t *testing.T) {
	t.Parallel()
	options := testserver.ArchitectureAppOptions(t, &apitest.FakeGitHubApp{
		Installations: map[string]string{"acme/app": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"acme/app": {Commit: apitest.ShaOne, Files: apitest.ArchFiles()}},
	})
	options.Register = apptest.RegisterModules
	process := newTurnProcessOf(t, storetest.Open(t), "turn-one", turnPoolSize, options)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
	limits := process.store.Pool.TurnLimits()
	limits.Wait = 100 * time.Millisecond
	process.store.Pool.SetTurnLimitsForTest(limits)
	freeIssue := recordHold(t, process.store, store.IssueOwner(issue))
	recordHold(t, process.store, store.ProjectOwner("TEST"))
	records := "/api/v2/issues/" + issue
	node := records + "/nodes/" + uuid.NewString()
	source := "/api/v2/projects/TEST/architecture-sources/acme/app"
	planTarget := records + "/plans/" + uuid.NewString()
	plan := func() turnRequest {
		return turnRequest{name: "a plan", key: "a-plan", request: apitest.NewAgentRequest(t, http.MethodPut, planTarget,
			apitest.DefaultPlanBody(apitest.DaemonSessionOf("TEST"), 1), "agent-token")}
	}
	for _, refused := range process.sendAll(t, []turnRequest{
		{name: "a constraint", method: http.MethodPost, target: records + "/constraints", body: map[string]any{"standard": "WCAG 2.2", "reference": "1.4.3"}},
		{name: "a risk", method: http.MethodPost, target: records + "/risks", body: map[string]any{
			"lens": "dispatch://" + issue, "heading": "It is slow", "early_warning": "The queue grows", "prevention": "Measure it",
		}},
		{name: "a finding", method: http.MethodPost, target: node + "/findings", body: map[string]any{"text": "It is slow."}},
		{name: "a pointer", method: http.MethodPost, target: node + "/pointers", body: map[string]any{
			"kind": "triggered_by", "action": "append", "to": "dispatch://" + issue,
		}},
		{name: "a proposed state", method: http.MethodPut, target: node + "/state", body: map[string]any{"state": "proposed"}},
		{name: "a settled state", method: http.MethodPut, target: node + "/state", body: map[string]any{"state": "settled"}},
		{name: "an architecture source", method: http.MethodPut, target: source, body: map[string]any{"branch": "main"}},
		{name: "the removal of an architecture source", method: http.MethodDelete, target: source},
		plan(),
	}) {
		testwait.Receive(t, refused.name+" to be refused", refused.done)
		if code := apitest.RefusalCode(refused.response.Body.Bytes()); refused.response.Code != http.StatusTooManyRequests || code != "EDIT_QUEUE_FULL" {
			t.Errorf("%s answered %s, want 429 EDIT_QUEUE_FULL", refused.name, refused.answer())
		}
		if refused.response.Header().Get("Retry-After") == "" {
			t.Errorf("%s names no time to try again", refused.name)
		}
	}
	freeIssue()
	requireTurnsSucceed(t, process.send(t, plan()))
}
