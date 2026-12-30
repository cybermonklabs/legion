//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestControllerP0RecheckedInTheWritePhase holds the PATCH's second controller check, the one at
// the start of its write phase (writeIssue). The binding changes after the read phase granted the
// write and before the write phase: the change commits from the write's advice queries, which run
// between the two. Each case has a twin that lands: the same PATCH with the binding left alone.
func TestControllerP0RecheckedInTheWritePhase(t *testing.T) {
	t.Parallel()
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
	const project = apitest.BrokerTestProject
	const second = "second-controller-session"
	rig.SaySession("controller", project, apitest.BrokerTestSession)
	rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 1)
	revision := int64(1)
	parent := rig.Issue(t, apitest.OtherControllerProject, "P0 parent in another project", map[string]any{"priority": 0})

	for _, c := range []struct {
		name   string
		fields map[string]any
		body   map[string]any
		change func(t *testing.T) *string
	}{
		{
			name: "cleared", fields: map[string]any{"priority": 2}, body: map[string]any{"priority": 0},
			change: func(t *testing.T) *string {
				apitest.SeedExec(t, rig.Database, "clear the controller during the write", `update project_controllers set session = null where project_key = $1`, project)
				return nil
			},
		},
		{
			name: "replaced", body: map[string]any{"parent": parent.Key},
			change: func(t *testing.T) *string {
				revision++
				apitest.SeedExec(t, rig.Database, "replace the controller during the write", `update project_controllers set session = $2, published_session = $2, publication_revision = $3 where project_key = $1`, project, second, revision)
				return new(second)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := func(key string) string { return "/api/v1/issues/" + key }
			twin := rig.Issue(t, project, "twin of "+c.name, c.fields)
			landed := rig.Send(t, "controller", http.MethodPatch, path(twin.Key), c.body)
			apitest.RequireTaken(t, "the same write with the binding left alone", landed, http.StatusOK)
			testserver.RequireControllerP0Event(t, rig, apitest.DecodeBody[model.Issue](t, landed), "issue.updated", apitest.BrokerTestSession, core.ControllerRoleNameForTest)

			issue := rig.Issue(t, project, "target of "+c.name, c.fields)
			before := apitest.ReadP0Issue(t, rig.Database, issue.Key)
			var changed bool
			var bound *string
			(*api.ServerAdviceQueryHookForTest(rig.Served)) = func(context.Context, pgx.Tx, string) error {
				if !changed {
					changed = true
					bound = c.change(t)
				}
				return nil
			}
			refused := rig.Send(t, "controller", http.MethodPatch, path(issue.Key), c.body)
			(*api.ServerAdviceQueryHookForTest(rig.Served)) = nil
			if !changed {
				t.Fatal("the PATCH ran no advice query, so the binding never changed between its read and write phases")
			}
			if got := rig.ReadController(t, project).Session; !core.StringPointersEqualForTest(got, bound) {
				t.Fatalf("the change did not commit during the write: GET names %q", core.DerefForTest(got))
			}
			apitest.RequireP0Refusal(t, refused)
			apitest.RequireP0IssueKept(t, rig.Database, issue.Key, before)

			revision++
			rig.PublishRevision(t, project, new(apitest.BrokerTestSession), revision)
		})
	}
}
