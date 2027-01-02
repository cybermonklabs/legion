//go:build testhooks

package sight_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// The verdict of a reviewer's result of an absent job depends on the plan of the issue that recorded
// it. The request names no plan, so one that cannot be read is no fault of the request.
func TestAReadOfResultsFailsOnTheServersSideWhereAStoredPlanCannotBeRead(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	handler, database := results.Rig.Handler, results.Rig.Database
	results.HiddenNoLonger(t)
	plan := testserver.CreateIssueDocument(t, handler, results.child, "plan.md",
		":::plan_task{#default steps=\"implementer reviewer acceptance:owner\"}\nReview the check.\n:::\n").ID
	apitest.PutPlanRecordOK(t, handler, results.child, uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf(apitest.SightHidden), "generation": 1, "source": "owner", "artifact_id": plan, "version": 1,
		"tasks": []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}},
	})
	apitest.SeedExec(t, database, "make HIDDEN private again", `update projects set visibility = 'private' where key = $1`, apitest.SightHidden)
	apitest.SeedExec(t, database, "the reviewer's result of an absent job", `update check_results set ci_absent = true, role = 'reviewer' where id = $1::uuid`,
		results.record(t, results.child, "both", hiddenResultRun).ID)
	reads := []string{"/api/v1/issues/" + results.parent + "/results", "/api/v2/issues/" + results.parent + "/checks",
		"/api/v2/issues/" + results.parent + "?include=checks", "/api/v2/issues/" + results.parent + "?include=check_heads"}
	readers := []string{apitest.SightControl, apitest.SightOutsider}
	for _, read := range reads {
		for _, reader := range readers {
			results.checks(t, read, reader)
		}
	}
	for _, fault := range []struct{ name, statement string }{
		{"a plan whose block points at nothing it may", `update artifact_versions set markdown = E':::plan_task{#default serves="bad"}\nReview the check.\n:::\n' where artifact_id = $1::uuid`},
		{"a version of the plan that is missing", `update workflow_nodes set attributes = jsonb_set(attributes, '{version}', '9') where kind = 'plan' and attributes->>'artifact_id' = $1`},
	} {
		apitest.SeedExec(t, database, fault.name, fault.statement, plan)
		for _, read := range reads {
			for _, reader := range readers {
				t.Run(fault.name+", GET "+read+" as "+reader, func(t *testing.T) {
					answer := apitest.DispatchRequest(t, handler, http.MethodGet, read, nil, reader)
					results.hides(t, "the answer", answer, plan)
					apitest.RequireRefused(t, answer, http.StatusInternalServerError, "INTERNAL")
				})
			}
		}
	}
}
