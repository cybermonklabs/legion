package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnAcceptedRunReportRejudgesItsHandoffBeforeCommitting(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	rig := newLegionStatusRig(t)
	issue := rig.issue(t, nil, "", "")
	worker := newReportReadWorker(t, rig.brokerTokenRig, legionProjectOf(issue), "alice")
	daemon := rig.credential(t, legionDaemonToken)
	run, binding := uuid.NewString(), uuid.NewString()
	issuePath := "/api/v2/issues/" + issue
	runPath := issuePath + "/runs/" + run
	wantStatus(t, "project the report's step", daemon.send(t, http.MethodPut, issuePath+"/steps/"+run, implementerStart(daemonSessionOf(brokerTestProject))), http.StatusOK)
	wantStatus(t, "bind the report's worker", daemon.send(t, http.MethodPut, runPath+"/launches/1"+durableReportBind, map[string]any{"session": worker.Token, "start": 1, "binding_id": binding}), http.StatusOK)
	body, err := json.Marshal(map[string]any{"summary": ":::ask{#q-report}\nMay this handoff wait on a person?\n:::\n"})
	if err != nil {
		t.Fatal(err)
	}
	before := lastEventID(t, rig.database)
	installAtDirectCommit(t, waiting)
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
		Summary: "A schema-dependent report", Commit: headCommit, Body: string(body),
	}}
	response := rig.serve(signedRunReport(t, worker.Broker, worker.Token, runPath+"/reports", submission, uuid.NewString()))
	if response.Code != http.StatusBadRequest || decodeBody[struct {
		Code string `json:"code"`
	}](t, response).Code != "DECISION_BLOCK_IN_BODY" {
		t.Fatalf("report=%d %s, want 400 DECISION_BLOCK_IN_BODY", response.Code, response.Body.String())
	}
	if !pmdoc.TypeWaitsOnPerson("ask") {
		t.Fatal("the report never reached its schema-dependent transaction commit")
	}
	var handoffs, receipts int
	if err := rig.database.Pool.QueryRow(context.Background(), `select
		(select count(*) from handoffs where issue_key = $1),
		(select count(*) from workflow_run_reports where issue_key = $1)`, issue).Scan(&handoffs, &receipts); err != nil {
		t.Fatal(err)
	}
	if handoffs != 0 || receipts != 0 || lastEventID(t, rig.database) != before {
		t.Fatalf("refused report stored handoffs=%d receipts=%d or an event", handoffs, receipts)
	}
}
