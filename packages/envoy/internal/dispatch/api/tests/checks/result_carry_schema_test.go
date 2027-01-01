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
func TestACarriedResultTwoInstallsOvertakeCopiesItsEvidenceOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewCarryRig(t, apitest.TwoChecks)
	rig.CarrySourceResult(t, apitest.FormerA, "pass")
	rig.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	stored := func() (rows, carried, events int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(context.Background(), `select
			(select count(*) from check_results where issue_key = $1),
			(select count(*) from check_results where issue_key = $1 and carried_from is not null),
			(select count(*) from events where issue_key = $1 and type = 'result.recorded')`, apitest.CarryIssue).Scan(&rows, &carried, &events); err != nil {
			t.Fatal(err)
		}
		return rows, carried, events
	}
	rows, _, events := stored()
	checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB))
	if response.Code != http.StatusCreated {
		t.Fatalf("carry=%d %s, want 201", response.Code, response.Body.String())
	}
	if got := checks.Load(); got < 3 {
		t.Fatalf("the carry reached %d commit checks, want a third attempt after its second install", got)
	}
	if gotRows, carried, gotEvents := stored(); gotRows != rows+1 || carried != 1 || gotEvents != events+1 {
		t.Fatalf("carry left rows=%d carried=%d events=%d, want one more row and event than %d and %d, and one carried", gotRows, carried, gotEvents, rows, events)
	}
	requireCarryAt(t, rig.Handler, apitest.FormerB, apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID)
}
