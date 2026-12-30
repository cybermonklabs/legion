//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestACarriedResultCommitsNoCopiedEvidenceAfterTwoSchemaMoves(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newCarryRig(t, apitest.TwoChecks)
	rig.carrySourceResult(t, apitest.FormerA, "pass")
	rig.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(apitest.FormerA, apitest.FormerB, 10))
	before := apitest.LastEventID(t, rig.database)
	var rowsBefore int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from check_results where issue_key = $1`, carryIssue).Scan(&rowsBefore); err != nil {
		t.Fatal(err)
	}
	apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	response := apitest.BearerRequest(t, rig.handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("carry=%d %s, want 503", response.Code, response.Body.String())
	}
	var rowsAfter, carried int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*), count(*) filter (where carried_from is not null) from check_results where issue_key = $1`, carryIssue).Scan(&rowsAfter, &carried); err != nil {
		t.Fatal(err)
	}
	if rowsAfter != rowsBefore || carried != 0 || apitest.LastEventID(t, rig.database) != before {
		t.Fatalf("carry stored rows=%d before=%d carried=%d or an event", rowsAfter, rowsBefore, carried)
	}
}
