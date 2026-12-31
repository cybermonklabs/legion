//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnAcceptedRunReportRejudgesItsHandoffBeforeCommitting(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	rig := testserver.NewLegionStatusRig(t)
	issue := rig.Issue(t, nil, "", "")
	worker := testserver.NewReportReadWorker(t, rig.BrokerTokenRig, core.LegionProjectOfForTest(issue), "alice")
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	run, binding := uuid.NewString(), uuid.NewString()
	issuePath := "/api/v2/issues/" + issue
	runPath := issuePath + "/runs/" + run
	apitest.WantStatus(t, "project the report's step", daemon.Send(t, http.MethodPut, issuePath+"/steps/"+run, apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject))), http.StatusOK)
	apitest.WantStatus(t, "bind the report's worker", daemon.Send(t, http.MethodPut, runPath+"/launches/1"+apitest.DurableReportBind, map[string]any{"session": worker.Token, "start": 1, "binding_id": binding}), http.StatusOK)
	body, err := json.Marshal(map[string]any{"summary": ":::ask{#q-report}\nMay this handoff wait on a person?\n:::\n"})
	if err != nil {
		t.Fatal(err)
	}
	before := apitest.LastEventID(t, rig.Database)
	apitest.InstallAtDirectCommit(t, waiting)
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
		Summary: "A schema-dependent report", Commit: apitest.HeadCommit, Body: string(body),
	}}
	response := rig.Serve(testserver.SignedRunReport(t, worker.Broker, worker.Token, runPath+"/reports", submission, uuid.NewString()))
	if response.Code != http.StatusBadRequest || apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, response).Code != "DECISION_BLOCK_IN_BODY" {
		t.Fatalf("report=%d %s, want 400 DECISION_BLOCK_IN_BODY", response.Code, response.Body.String())
	}
	if !pmdoc.TypeWaitsOnPerson("ask") {
		t.Fatal("the report never reached its schema-dependent transaction commit")
	}
	var handoffs, receipts int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select
		(select count(*) from handoffs where issue_key = $1),
		(select count(*) from workflow_run_reports where issue_key = $1)`, issue).Scan(&handoffs, &receipts); err != nil {
		t.Fatal(err)
	}
	if handoffs != 0 || receipts != 0 || apitest.LastEventID(t, rig.Database) != before {
		t.Fatalf("refused report stored handoffs=%d receipts=%d or an event", handoffs, receipts)
	}
}
