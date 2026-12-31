//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestACarriedResultCommitsNoCopiedEvidenceAfterTwoSchemaMoves(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewCarryRig(t, apitest.TwoChecks)
	rig.CarrySourceResult(t, apitest.FormerA, "pass")
	rig.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	before := apitest.LastEventID(t, rig.Database)
	var rowsBefore int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from check_results where issue_key = $1`, apitest.CarryIssue).Scan(&rowsBefore); err != nil {
		t.Fatal(err)
	}
	apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("carry=%d %s, want 503", response.Code, response.Body.String())
	}
	var rowsAfter, carried int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*), count(*) filter (where carried_from is not null) from check_results where issue_key = $1`, apitest.CarryIssue).Scan(&rowsAfter, &carried); err != nil {
		t.Fatal(err)
	}
	if rowsAfter != rowsBefore || carried != 0 || apitest.LastEventID(t, rig.Database) != before {
		t.Fatalf("carry stored rows=%d before=%d carried=%d or an event", rowsAfter, rowsBefore, carried)
	}
}
