//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestRetiringABindingBeforeApprovalNoticeRelayPreventsDelivery(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	attempt := rig.Take(t, "work", team)
	binding := rig.Confirm(t, attempt, team, worker)
	route := "/runs/" + attempt + "/launches/1"
	key := "design-news:" + binding + ":spec@5"
	request := func(method, task, body string) *http.Request {
		r := rig.RequestFor(t, method, route+"/notices", rig.Daemon,
			report.TaskLaunchNotice{Task: task, NoticeKey: key, Text: body})
		r.Header.Set("X-Dispatch-Task-Session", worker.Token)
		r.Header.Set("X-Dispatch-Task-Team", team)
		r.Header.Set("X-Dispatch-Task-Binding", binding)
		return r
	}
	const body = "The approved requirements changed."
	const task = "default/work"
	apitest.WantStatus(t, "refuse the authored ID in place of the held task key",
		rig.Serve(request(http.MethodPost, "work", body)), http.StatusNotFound)
	apitest.WantStatus(t, "lookup before publication", rig.Serve(request(http.MethodPut, task, body)), http.StatusNotFound)
	admitted := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t,
		apitest.WantStatus(t, "admit while bound", rig.Serve(request(http.MethodPost, task, body)), http.StatusOK))
	if admitted.MessageID == "" || admitted.DeliveryState != "pending" {
		t.Fatalf("admission = %+v, want a recorded but pending notice", admitted)
	}
	apitest.WantStatus(t, "report before relay", rig.Serve(rig.ReportRequest(t, attempt, worker,
		report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}},
		uuid.NewString())), http.StatusOK)
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, admitted.MessageID)
	intents := testserver.IntentsOf(t, rig.Database, admitted.MessageID)
	if len(intents) != 1 || intents[0].State != "refused" || intents[0].FirstTriedAt != nil {
		t.Fatalf("intents = %+v; want one refusal before any attempt to send to the retired worker", intents)
	}
	ended := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t,
		apitest.WantStatus(t, "read the exact refused receipt", rig.Serve(request(http.MethodPut, task, body)), http.StatusOK))
	if ended.MessageID != admitted.MessageID || ended.DeliveryState != report.TaskNoticeFailed || ended.EnvelopeID != "" {
		t.Fatalf("retired launch receipt = %+v, want the original message with no listener receipt", ended)
	}
	apitest.WantStatus(t, "refuse changed bytes for the same key", rig.Serve(request(http.MethodPut, task, "Changed words.")), http.StatusConflict)
}

func TestApprovalNoticeCatchUpKeepsTheOriginalReceipt(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	attempt := rig.Take(t, "work", team)
	binding := rig.Confirm(t, attempt, team, worker)
	route := "/runs/" + attempt + "/launches/1"
	prefix := "design-news:" + binding + ":"
	key := prefix + "spec@5"
	call := func(method, noticeKey, text string, status int) report.TaskLaunchNoticeReceipt {
		t.Helper()
		req := rig.RequestFor(t, method, route+"/notices", rig.Daemon,
			report.TaskLaunchNotice{Task: "default/work", NoticeKey: noticeKey, Text: text})
		req.Header.Set("X-Dispatch-Task-Session", worker.Token)
		req.Header.Set("X-Dispatch-Task-Team", team)
		req.Header.Set("X-Dispatch-Task-Binding", binding)
		response := apitest.WantStatus(t, method+" approval notice", rig.Serve(req), status)
		if status != http.StatusOK {
			return report.TaskLaunchNoticeReceipt{}
		}
		return apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, response)
	}
	const text = "The approved requirements changed."
	first := call(http.MethodPost, key, text, http.StatusOK)
	if _, err := rig.Database.Pool.Exec(t.Context(), `with failed as (
		update delivery_intents set state = 'failed', first_tried_at = now() - interval '71 hours'
		where post_kind = 'comment' and post_id = $1 and attempt = 1 returning post_id, target, attempt
	)
	update comment_deliveries d set state = 'failed' from failed
	where d.comment_id = failed.post_id and d.target = failed.target and d.attempt = failed.attempt`, first.MessageID); err != nil {
		t.Fatal(err)
	}
	read := call(http.MethodPut, key, text, http.StatusOK)
	if read.MessageID != first.MessageID || read.DeliveryState != report.TaskNoticeFailed || read.RetryWindowEnded {
		t.Fatalf("read-only original receipt = %+v; want the same failed notice within its retry window", read)
	}
	retry := call(http.MethodPost, key, text, http.StatusOK)
	if retry != first {
		t.Fatalf("retry = %+v, first admission = %+v; want the same pending notice", retry, first)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update delivery_intents set first_tried_at = now() - interval '73 hours'
		where post_kind = 'comment' and post_id = $1 and attempt = 1`, first.MessageID); err != nil {
		t.Fatal(err)
	}
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
	expired := call(http.MethodPost, key, text, http.StatusOK)
	intents := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if expired.MessageID != first.MessageID || expired.DeliveryState != report.TaskNoticeFailed || !expired.RetryWindowEnded ||
		len(intents) != 2 || intents[1].FirstTriedAt != nil {
		t.Fatalf("expired receipt = %+v with intents %+v; want the original notice and no send on its expired retry", expired, intents)
	}
	catchUpKey := prefix + "after:" + first.MessageID + ":spec@6"
	catchUp := call(http.MethodPost, catchUpKey, "The latest approved requirements.", http.StatusOK)
	if catchUp.MessageID == first.MessageID || catchUp.BindingID != first.BindingID ||
		catchUp.Session != first.Session || catchUp.DeliveryState != report.TaskNoticePending {
		t.Fatalf("catch-up = %+v; want a distinct pending notice for the original binding %+v", catchUp, first)
	}
	apitest.WantStatus(t, "retire before the catch-up relay", rig.Serve(rig.ReportRequest(t, attempt, worker,
		report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}},
		uuid.NewString())), http.StatusOK)
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, catchUp.MessageID)
	refused := call(http.MethodPost, catchUpKey, "The latest approved requirements.", http.StatusOK)
	if refused.MessageID != catchUp.MessageID || refused.DeliveryState != report.TaskNoticeFailed ||
		len(testserver.IntentsOf(t, rig.Database, catchUp.MessageID)) != 1 {
		t.Fatalf("retired catch-up = %+v; want the original refusal without a fresh retry", refused)
	}
	call(http.MethodPost, prefix+"after:"+catchUp.MessageID+":spec@7", "A further approval.", http.StatusConflict)
}
