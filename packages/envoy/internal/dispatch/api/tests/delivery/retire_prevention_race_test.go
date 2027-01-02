//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPreventedByAppendedWhileItsChecksDocumentIsRetiredIsNotLeftStanding(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"pointers", "node-operations"} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			aPreventedByAppendedWhileItsChecksDocumentIsRetiredIsNotLeftStandingAt(t, address)
		})
	}
}

func aPreventedByAppendedWhileItsChecksDocumentIsRetiredIsNotLeftStandingAt(t *testing.T, address string) {
	t.Helper()
	rig := testserver.NewPremortemRig(t)
	ctx := context.Background()
	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	written := rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "A job runs twice.", "early_warning": "Two drainers.", "prevention": "One drainer.",
	}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write the risk: status=%d body=%s", written.Code, written.Body.String())
	}
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, written)
	document := rig.OtherIssueDocumentID
	appendHandler, appendPID := testserver.OneConnectionHandler(t, rig.Deps)
	path, body := rig.Routes.Under(rig.Issue, apitest.NodePath(risk.Address, "pointers")), map[string]any{
		"kind": graphstore.TuplePreventedBy, "action": "append", "to": rig.OtherIssueCheck,
	}
	if address == "node-operations" {
		body["op"], body["node"] = "pointers", risk.Address
		path, body = "/api/v2/issues/"+rig.Issue+"/node-operations", map[string]any{"ops": []map[string]any{body}}
	}

	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := docs.RetireDocument(ctx, tx, events.NewBroker(), document, model.Actor{Kind: "user", ID: "alice"},
		"The test retires the document that holds the check."); err != nil {
		t.Fatalf("retire %s: %v", document, err)
	}

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, appendHandler, http.MethodPost, path, body, "alice")
	}()
	appended, early := storetest.WaitForQueuedBehind(t, tx, appendPID, answered)
	if early {
		t.Errorf("the append to %s answered %d %s while the retirement of its check's document was still open, want it held behind the retirement until its commit",
			rig.OtherIssueCheck, appended.Code, appended.Body.String())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	if appended == nil {
		appended = testwait.Receive(t, "the append to "+rig.OtherIssueCheck+" to answer after the retirement's commit", answered)
	}
	t.Logf("the append to %s while its document was being retired: status=%d body=%s",
		rig.OtherIssueCheck, appended.Code, appended.Body.String())

	if held := rig.Current(graphstore.KindRisk, risk.ID, graphstore.TuplePreventedBy); len(held) != 0 {
		t.Errorf("after the retirement of %s committed, the risk %s is prevented by %v, a check of a retired document "+
			"(the append answered %d)", document, risk.Address, held, appended.Code)
	}
}
