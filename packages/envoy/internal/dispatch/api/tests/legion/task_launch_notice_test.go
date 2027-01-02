//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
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
	replayed := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t,
		apitest.WantStatus(t, "replay a refused notice inside its retry window", rig.Serve(request(http.MethodPost, task, body)), http.StatusOK))
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, admitted.MessageID)
	if replayed != ended || replayed.RetryWindowEnded || len(testserver.IntentsOf(t, rig.Database, admitted.MessageID)) != 1 {
		t.Fatalf("retired notice replay = %+v, want the original refusal %+v with no retry", replayed, ended)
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
	markLaunchNoticeFailed(t, rig, first.MessageID, 71, false)
	read := call(http.MethodPut, key, text, http.StatusOK)
	if read.MessageID != first.MessageID || read.DeliveryState != report.TaskNoticeFailed || read.RetryWindowEnded {
		t.Fatalf("read-only original receipt = %+v; want the same failed notice within its retry window", read)
	}
	retry := call(http.MethodPost, key, text, http.StatusOK)
	if retry != first {
		t.Fatalf("retry = %+v, first admission = %+v; want the same pending notice", retry, first)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update delivery_intents set created_at = now() - interval '73 hours'
		where post_kind = 'comment' and post_id = $1 and attempt = 1`, first.MessageID); err != nil {
		t.Fatal(err)
	}
	var listenerCalls atomic.Int32
	setLaunchNoticeListener(t, rig, func(w http.ResponseWriter, _ *http.Request) {
		listenerCalls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
	expired := call(http.MethodPost, key, text, http.StatusOK)
	intents := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if expired.MessageID != first.MessageID || expired.DeliveryState != report.TaskNoticeFailed || !expired.RetryWindowEnded ||
		expired.PreviousDeliveryUncertain || len(intents) != 2 || intents[1].FirstTriedAt != nil || listenerCalls.Load() != 0 {
		t.Fatalf("expired receipt = %+v with intents %+v and %d listener calls; want the original notice and no send on its expired retry", expired, intents, listenerCalls.Load())
	}
	if expired.DeliveryError == "" || intents[1].State != model.IntentFailed || intents[1].LastError == nil {
		t.Errorf("expired receipt = %+v, intent = %+v; want a failed intent with a delivery error", expired, intents[1])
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

const expiredNoticeReason = "the earlier send may already have reached the worker and the listener's duplicate window has ended"

func markLaunchNoticeFailed(t *testing.T, rig testserver.TaskWorkflowRig, id string, hoursAgo int, tried bool) {
	t.Helper()
	tag, err := rig.Database.Pool.Exec(t.Context(), `with failed as (
		update delivery_intents set state = 'failed', created_at = now() - make_interval(hours => $2),
			first_tried_at = case when $3 then now() - make_interval(hours => $2) end
		where post_kind = 'comment' and post_id = $1 and attempt = 1 returning post_id, target, attempt
	)
	update comment_deliveries d set state = 'failed', envelope_id = null, error = 'delivery ended without listener credit' from failed
	where d.comment_id = failed.post_id and d.target = failed.target and d.attempt = failed.attempt`, id, hoursAgo, tried)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the original failed delivery %d hours ago: %v (%v)", hoursAgo, err, tag)
	}
}

func TestExpiredLaunchNoticeReceiptExplainsTheEarlierSend(t *testing.T) {
	rig := newLaunchNoticeRig(t)
	const version = "spec@5"
	first := rig.receipt(t, http.MethodPost, version)
	markLaunchNoticeFailed(t, rig.TaskWorkflowRig, first.MessageID, 73, true)
	var lookups atomic.Int32
	var agedOut atomic.Bool
	setLaunchNoticeListener(t, rig.TaskWorkflowRig, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/v1/messages/send" {
			t.Errorf("expired notice tried to publish via %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		lookups.Add(1)
		if agedOut.Load() {
			core.WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Code: listenerwire.CodeTaskNoticeReceiptMissing, Error: "no matching stored notice"})
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	for _, method := range []string{http.MethodPut, http.MethodPost} {
		got := rig.receipt(t, method, version)
		if got.MessageID != first.MessageID || got.DeliveryState != report.TaskNoticePending || got.RetryWindowEnded ||
			got.PreviousDeliveryUncertain || got.EnvelopeID != "" || !strings.Contains(got.DeliveryError, expiredNoticeReason) {
			t.Errorf("%s expired receipt = %+v; want uncertain delivery explaining %q", method, got, expiredNoticeReason)
		}
	}
	if lookups.Load() < 2 {
		t.Fatalf("the expired exact requests made %d read-only lookups, want one per request", lookups.Load())
	}
	catchUp := "after:" + first.MessageID + ":spec@6"
	apitest.RequireRefused(t, rig.Serve(rig.notice(t, http.MethodPost, 1, rig.Daemon, "default/work", catchUp)),
		http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
	rig.requireNoticeRows(t, 1)

	if _, err := rig.Database.Pool.Exec(t.Context(), `with reopened as (
		update delivery_intents set state = 'pending' where post_id = $1 returning post_id, target, attempt
	)
	update comment_deliveries d set state = 'pending', error = null from reopened i
	where d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt`, first.MessageID); err != nil {
		t.Fatal(err)
	}
	before := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if len(before) != 1 {
		t.Fatalf("before read-only recovery, got %d delivery intents, want one", len(before))
	}
	outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), before[0], nil, model.Fence{})
	unresolved := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if err == nil || outcome.Settled || len(unresolved) != 1 || unresolved[0].State != model.IntentPending {
		t.Fatalf("relay with an old listener = %+v (%v), intents %+v; want the original intent unresolved", outcome, err, unresolved)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update delivery_intents
		set created_at = now() - interval '26 hours', first_tried_at = now() - interval '25 hours'
		where id = $1`, before[0].ID); err != nil {
		t.Fatal(err)
	}
	firstDay := testserver.IntentsOf(t, rig.Database, first.MessageID)
	beforeReads := lookups.Load()
	outcome, err = api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), firstDay[0], nil, model.Fence{})
	unresolved = testserver.IntentsOf(t, rig.Database, first.MessageID)
	if err == nil || outcome.Settled || len(unresolved) != 1 || unresolved[0].State != model.IntentPending || lookups.Load() != beforeReads+1 {
		t.Fatalf("first-day cutoff with an old listener = %+v (%v), intents %+v, reads %d; want one receipt lookup and pending",
			outcome, err, unresolved, lookups.Load()-beforeReads)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update delivery_intents
		set created_at = now() - interval '73 hours', first_tried_at = now() - interval '73 hours'
		where id = $1`, before[0].ID); err != nil {
		t.Fatal(err)
	}
	agedOut.Store(true)
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
	intents := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if len(intents) != 1 || intents[0].State != model.IntentFailed || intents[0].LastError == nil ||
		!strings.Contains(*intents[0].LastError, "listener no longer retains its receipt") {
		t.Fatalf("aged-out notice left intents %+v, want the original intent with the expiry reason", intents)
	}
	expired := rig.receipt(t, http.MethodPut, version)
	if expired.MessageID != first.MessageID || expired.DeliveryState != report.TaskNoticeFailed || !expired.RetryWindowEnded ||
		!expired.PreviousDeliveryUncertain || expired.EnvelopeID != "" || !strings.Contains(expired.DeliveryError, expiredNoticeReason) {
		t.Fatalf("expired receipt = %+v; want the original failure with an explicit uncertainty flag", expired)
	}
	accepted := rig.receipt(t, http.MethodPost, catchUp)
	if accepted.MessageID == first.MessageID || accepted.DeliveryState != report.TaskNoticePending {
		t.Fatalf("catch-up after a typed receipt miss = %+v; want a new pending receipt", accepted)
	}
	apitest.WantStatus(t, "complete the original launch", rig.Serve(rig.ReportRequest(t, rig.attempt, rig.worker,
		report.Submission{Launch: 1, BindingID: rig.binding, Facts: report.Facts{Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}},
		uuid.NewString())), http.StatusOK)
	markLaunchNoticeFailed(t, rig.TaskWorkflowRig, first.MessageID, 71, true)
	beforeRetiredLookup := lookups.Load()
	absent := rig.receipt(t, http.MethodPut, version)
	if absent.MessageID != first.MessageID || absent.DeliveryState != report.TaskNoticeFailed ||
		absent.RetryWindowEnded || absent.PreviousDeliveryUncertain || lookups.Load() == beforeRetiredLookup {
		t.Fatalf("a typed miss for the retired launch inside the window returned %+v, want a proved failure", absent)
	}
	agedOut.Store(false)
	unknown := rig.receipt(t, http.MethodPut, version)
	if unknown.MessageID != first.MessageID || unknown.DeliveryState != report.TaskNoticePending ||
		unknown.RetryWindowEnded || unknown.PreviousDeliveryUncertain {
		t.Fatalf("an unreadable receipt for the retired launch returned %+v, want the original receipt unresolved", unknown)
	}
	rig.requireNoticeRows(t, 2)
}

type launchNoticeRig struct {
	testserver.TaskWorkflowRig
	worker                 testserver.TourCaller
	attempt, team, binding string
}

func newLaunchNoticeRig(t *testing.T, tasks ...map[string]any) launchNoticeRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, append([]map[string]any{{"id": "work", "role": "implementer"}}, tasks...)...)
	team := uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	attempt := rig.Take(t, "work", team)
	return launchNoticeRig{TaskWorkflowRig: rig, worker: worker, attempt: attempt, team: team, binding: rig.Confirm(t, attempt, team, worker)}
}

const launchNoticeText = "The approved requirements changed."

func (rig launchNoticeRig) notice(t *testing.T, method string, launch int, caller testserver.TourCaller, task, version string) *http.Request {
	t.Helper()
	path := fmt.Sprintf("/runs/%s/launches/%d/notices", rig.attempt, launch)
	request := rig.RequestFor(t, method, path, caller, report.TaskLaunchNotice{
		Task: task, NoticeKey: "design-news:" + rig.binding + ":" + version, Text: launchNoticeText,
	})
	request.Header.Set("X-Dispatch-Task-Session", rig.worker.Token)
	request.Header.Set("X-Dispatch-Task-Team", rig.team)
	request.Header.Set("X-Dispatch-Task-Binding", rig.binding)
	return request
}

func (rig launchNoticeRig) receipt(t *testing.T, method, version string) report.TaskLaunchNoticeReceipt {
	t.Helper()
	return apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, apitest.WantStatus(t, method+" launch notice",
		rig.Serve(rig.notice(t, method, 1, rig.Daemon, "default/work", version)), http.StatusOK))
}

func (rig launchNoticeRig) requireNoticeRows(t *testing.T, want int) {
	t.Helper()
	var comments, deliveries, intents int
	if err := rig.Database.Pool.QueryRow(t.Context(), `with notices as (
		select id from comments where issue_key = $1 and author @> '{"kind":"system","id":"dispatch-task-launch-notice"}'
	)
	select (select count(*) from notices),
	       (select count(*) from comment_deliveries where comment_id in (select id from notices)),
	       (select count(*) from delivery_intents where post_kind = 'comment' and post_id in (select id from notices))`,
		rig.Issue.Key).Scan(&comments, &deliveries, &intents); err != nil {
		t.Fatal(err)
	}
	if comments != want || deliveries != want || intents != want {
		t.Fatalf("notice comments, deliveries, intents = %d, %d, %d, want %d each", comments, deliveries, intents, want)
	}
}

func TestLaunchNoticeRequiresExactAuthority(t *testing.T) {
	rig := newLaunchNoticeRig(t, map[string]any{"id": "other", "role": "implementer"})
	other := rig.Worker(t, "session-fedcba9876543210")
	otherBinding := rig.Confirm(t, rig.Take(t, "other", rig.team), rig.team, other)
	const version = "spec@5"
	for _, tc := range []struct {
		name, header, value string
	}{
		{"different team", "X-Dispatch-Task-Team", uuid.NewString()},
		{"different binding", "X-Dispatch-Task-Binding", otherBinding},
		{"different worker", "X-Dispatch-Task-Session", other.Token},
		{"missing worker", "X-Dispatch-Task-Session", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := rig.notice(t, http.MethodPost, 1, rig.Daemon, "default/work", version)
			request.Header.Set(tc.header, tc.value)
			apitest.RequireRefused(t, rig.Serve(request), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		})
	}
	apitest.RequireRefused(t, rig.Serve(rig.notice(t, http.MethodPost, 1, rig.worker, "default/work", version)),
		http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	apitest.RequireRefused(t, rig.Serve(rig.notice(t, http.MethodPost, 1, rig.Daemon, "default/other", version)),
		http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	rig.requireNoticeRows(t, 0)
	first := rig.receipt(t, http.MethodPost, version)
	if first.MessageID == "" || first.Session != rig.worker.Token || first.Task != "default/work" ||
		first.TeamRun != rig.team || first.BindingID != rig.binding || first.DeliveryState != report.TaskNoticePending {
		t.Fatalf("the exact daemon proof admitted the wrong notice: %+v", first)
	}
	rig.requireNoticeRows(t, 1)
}

func TestLaunchNoticeBlocksReportUntilDurablyAccepted(t *testing.T) {
	rig := newLaunchNoticeRig(t)
	entered := make(chan uint32, 1)
	release := make(chan struct{})
	releaseNotice := sync.OnceFunc(func() { close(release) })
	defer releaseNotice()
	*api.ServerBeforeDeliveryCommitForTest(rig.Served) = func(ctx context.Context, tx pgx.Tx, write core.DeliveryWrite) error {
		if write.PostKind != "comment" || write.PostID == "" || len(write.IntentIDs) != 1 {
			return fmt.Errorf("unexpected notice commit: %+v", write)
		}
		var pid uint32
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			return fmt.Errorf("read the notice backend: %w", err)
		}
		entered <- pid
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	const version = "spec@5"
	notice := rig.notice(t, http.MethodPost, 1, rig.Daemon, "default/work", version)
	reportRequest := rig.ReportRequest(t, rig.attempt, rig.worker, report.Submission{
		Launch: 1, BindingID: rig.binding, Facts: report.Facts{Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}"},
	}, uuid.NewString())
	noticeResult, reportResult := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { noticeResult <- rig.Serve(notice) }()
	backend := testwait.UntilBeforeAnswer(t, "the notice to reach its commit hook", "the notice", noticeResult, func() (uint32, bool) {
		select {
		case pid := <-entered:
			return pid, true
		default:
			return 0, false
		}
	})
	rig.requireNoticeRows(t, 0)
	go func() { reportResult <- rig.Serve(reportRequest) }()
	testwait.UntilBeforeAnswer(t, "the report to wait on the notice's advisory lock", "the report", reportResult, func() (bool, bool) {
		var blocked bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (
			select from pg_locks where locktype = 'advisory' and not granted and $1::integer = any(pg_blocking_pids(pid))
		)`, int32(backend)).Scan(&blocked); err != nil {
			t.Fatalf("read the advisory-lock waiter for notice backend %d: %v", backend, err)
		}
		return blocked, blocked
	})
	releaseNotice()
	first := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, apitest.WantStatus(t, "commit the notice",
		testwait.Receive(t, "the notice response", noticeResult), http.StatusOK))
	apitest.WantStatus(t, "accept the report after the notice commits", testwait.Receive(t, "the report response", reportResult), http.StatusOK)
	if first.MessageID == "" || first.Issue != rig.Issue.Key || first.Run != rig.attempt || first.Launch != 1 ||
		first.Task != "default/work" || first.Session != rig.worker.Token || first.TeamRun != rig.team || first.BindingID != rig.binding ||
		first.NoticeKey != "design-news:"+rig.binding+":"+version || first.DeliveryState != report.TaskNoticePending {
		t.Fatalf("the durable receipt named the wrong launch or delivery: %+v", first)
	}
	var noticeSeq, reportSeq int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		(select seq from events where issue_key = $1 and type = 'comment.created' and payload->>'id' = $2),
		(select seq from events where issue_key = $1 and type = 'workflow.report.accepted' and payload->>'run' = $3)`,
		rig.Issue.Key, first.MessageID, rig.attempt).Scan(&noticeSeq, &reportSeq); err != nil {
		t.Fatal(err)
	}
	intents := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if noticeSeq >= reportSeq || len(intents) != 1 || intents[0].EventSeq != noticeSeq {
		t.Fatalf("notice seq %d, report seq %d, intents %+v; want one notice intent ordered before the report", noticeSeq, reportSeq, intents)
	}
	if replay := rig.receipt(t, http.MethodPost, version); replay != first {
		t.Fatalf("post-report replay = %+v, want the original receipt %+v", replay, first)
	}
	wrongBinding := rig.notice(t, http.MethodPut, 1, rig.Daemon, "default/work", version)
	wrongBinding.Header.Set("X-Dispatch-Task-Binding", uuid.NewString())
	apitest.RequireRefused(t, rig.Serve(wrongBinding), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	apitest.RequireRefused(t, rig.Serve(rig.notice(t, http.MethodPost, 1, rig.Daemon, "default/work", "spec@6")),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	rig.requireNoticeRows(t, 1)
}

const launchNoticeListenerToken = "header.eyJleHAiOjQxMDI0NDQ4MDB9.signature"

func setLaunchNoticeListener(t *testing.T, rig testserver.TaskWorkflowRig, serve http.HandlerFunc) {
	t.Helper()
	listener := httptest.NewServer(serve)
	t.Cleanup(listener.Close)
	token := apitest.AccountTokenFile(t, launchNoticeListenerToken)
	api.ServerDepsForTest(rig.Served).Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(token))
}

func TestLaunchNoticeRelayKeepsTheStoppedSession(t *testing.T) {
	for _, tc := range []struct {
		name, recipient, state, envelope string
	}{
		{"stopped original session", "session-0123456789abcdef", report.TaskNoticeQueued, "stored-notice"},
		{"successor reply", "session-successor", report.TaskNoticeFailed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newLaunchNoticeRig(t)
			const version = "spec@5"
			first := rig.receipt(t, http.MethodPost, version)
			intents := testserver.IntentsOf(t, rig.Database, first.MessageID)
			if first.MessageID == "" || first.DeliveryState != report.TaskNoticePending ||
				len(intents) != 1 || intents[0].FirstTriedAt != nil || intents[0].State != model.IntentPending {
				t.Fatalf("before relay, receipt = %+v and intents = %+v; want one durable notice that has not been tried", first, intents)
			}
			clock := clocktest.New(time.Now())
			api.ServerDepsForTest(rig.Served).Clock = clock
			var sends atomic.Int32
			setLaunchNoticeListener(t, rig.TaskWorkflowRig, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+rig.worker.Token {
					if r.URL.Query().Get("include") != "unresponsive,stopped" {
						t.Errorf("registry lookup did not include the stopped session: %s", r.URL)
					}
					core.WriteJSON(w, http.StatusOK, listenerwire.SessionInfo{SessionID: rig.worker.Token, State: "stopped"})
					return
				}
				if tc.recipient != rig.worker.Token && r.Method == http.MethodPut && r.URL.Path == "/v1/messages/send" {
					core.WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Code: listenerwire.CodeTaskNoticeReceiptMissing, Error: "no matching stored notice"})
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
					t.Errorf("unexpected listener request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				sends.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+launchNoticeListenerToken ||
					r.Header.Get(listenerwire.ReadsHeader) != listenerwire.ReadsKeyTaken {
					t.Error("the listener send lacked the service identity or saved-key negotiation")
				}
				var input listenerwire.SendRequest
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if input.TargetSession != rig.worker.Token || input.Handoff == nil || *input.Handoff ||
					input.ConnectedOnly || input.Role != "" || input.Source != "dispatch" || input.SourceSession != "" ||
					input.IdempotencyKey != first.NoticeKey || input.Message != launchNoticeText || len(input.ExpectsReply) != 0 {
					t.Errorf("listener send = %+v; want the original notice and session with handoff disabled and stopped delivery allowed", input)
				}
				var frame model.DeliveryFrame
				if input.Payload == nil || json.Unmarshal([]byte(*input.Payload), &frame) != nil ||
					frame.Event.Type != "comment.created" || frame.Delivery.CommentID != first.MessageID ||
					frame.Delivery.Target != "session:"+rig.worker.Token || frame.Delivery.Attempt != 1 {
					t.Errorf("listener delivery frame = %+v; want the original notice's comment and bound session", frame)
				}
				if tc.recipient != rig.worker.Token {
					clock.Advance(25 * time.Hour)
				}
				core.WriteJSON(w, http.StatusOK, listenerwire.SendResponse{
					Envelope: listenerwire.Envelope{EventID: "stored-notice"}, Recipient: tc.recipient, State: "stopped",
				})
			})
			testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
			settled := rig.receipt(t, http.MethodPut, version)
			if settled.MessageID != first.MessageID || settled.Session != rig.worker.Token ||
				settled.DeliveryState != tc.state || settled.EnvelopeID != tc.envelope || sends.Load() != 1 {
				t.Fatalf("receipt = %+v after %d sends; want state %q and envelope %q for the bound session", settled, sends.Load(), tc.state, tc.envelope)
			}
			if tc.state == report.TaskNoticeFailed && settled.DeliveryError == "" {
				t.Fatal("the wrong-recipient listener reply failed without a delivery error")
			}
			var acknowledged bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select accepted_at is not null from comment_deliveries
				where comment_id = $1 and target = $2 and attempt = 1`, first.MessageID, "session:"+rig.worker.Token).Scan(&acknowledged); err != nil {
				t.Fatal(err)
			}
			if acknowledged {
				t.Fatal("the listener response was recorded as the worker's own acknowledgment")
			}
			apitest.RequireRefused(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/messages/"+first.MessageID+"/deliveries",
				map[string]string{"delivery": "aside"}, "alice"), http.StatusBadRequest, "MESSAGE_INPUT")
			rig.requireNoticeRows(t, 1)
			if sends.Load() != 1 {
				t.Fatalf("manual retry reached the listener: %d sends, want 1", sends.Load())
			}
		})
	}
}

func TestLaunchNoticeCatchUpRequiresTheCurrentBinding(t *testing.T) {
	rig := newLaunchNoticeRig(t)
	const version = "spec@5"
	first := rig.receipt(t, http.MethodPost, version)
	var calls atomic.Int32
	setLaunchNoticeListener(t, rig.TaskWorkflowRig, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	path := "/runs/" + rig.attempt + "/launches/"
	apitest.WantStatus(t, "retire the first launch", rig.Call(t, http.MethodDelete, path+"1?cancel=true", rig.Daemon, nil), http.StatusOK)
	replacement := rig
	replacement.binding = uuid.NewString()
	replacement.worker = rig.Worker(t, "session-fedcba9876543210")
	apitest.WantStatus(t, "confirm the replacement launch", rig.Call(t, http.MethodPut, path+"2"+apitest.DurableReportBind, rig.Daemon,
		report.Binding{TeamRun: rig.team, Session: replacement.worker.Token, BindingID: replacement.binding,
			ReadinessRevision: rig.LaunchRevision(t, rig.attempt)}), http.StatusOK)
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
	refused := rig.receipt(t, http.MethodPut, version)
	if refused.MessageID != first.MessageID || refused.BindingID != rig.binding || refused.Session != rig.worker.Token ||
		refused.DeliveryState != report.TaskNoticeFailed || refused.RetryWindowEnded || refused.EnvelopeID != "" {
		t.Fatalf("receipt for the replaced launch = %+v; want the original refusal inside the retry window", refused)
	}
	if replay := rig.receipt(t, http.MethodPost, version); replay != refused {
		t.Fatalf("retry on the replaced binding = %+v; want the existing refusal %+v", replay, refused)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update delivery_intents set created_at = now() - interval '73 hours'
		where post_kind = 'comment' and post_id = $1 and attempt = 1`, first.MessageID); err != nil {
		t.Fatal(err)
	}
	expired := rig.receipt(t, http.MethodPost, version)
	wantExpired := refused
	wantExpired.RetryWindowEnded = true
	if expired != wantExpired {
		t.Fatalf("expired notice on the replaced binding = %+v, want the original refusal with the window ended %+v", expired, wantExpired)
	}
	apitest.RequireRefused(t, rig.Serve(rig.notice(t, http.MethodPost, 1, rig.Daemon, "default/work", "after:"+first.MessageID+":spec@6")),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	intents := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if len(intents) != 1 || intents[0].State != model.IntentRefused || intents[0].FirstTriedAt != nil || calls.Load() != 0 {
		t.Fatalf("old launch left intents %+v and made %d listener calls; want one refusal before any try", intents, calls.Load())
	}
	rig.requireNoticeRows(t, 1)
	next := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, apitest.WantStatus(t, "admit the replacement's own notice",
		replacement.Serve(replacement.notice(t, http.MethodPost, 2, rig.Daemon, "default/work", "spec@6")), http.StatusOK))
	if next.MessageID == "" || next.MessageID == first.MessageID || next.Launch != 2 ||
		next.BindingID != replacement.binding || next.Session != replacement.worker.Token || next.DeliveryState != report.TaskNoticePending {
		t.Fatalf("replacement notice = %+v; want a distinct receipt for the new launch and binding", next)
	}
	rig.requireNoticeRows(t, 2)
}

func TestExpiredLaunchNoticeRecoversTheOriginalStoredEnvelope(t *testing.T) {
	rig := newLaunchNoticeRig(t)
	const version = "spec@5"
	first := rig.receipt(t, http.MethodPost, version)
	listener := listenerservertest.Start(t)
	listener.Register(t, rig.worker.Token, "The bound worker", "aside")
	upstream, err := url.Parse(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var sends, lookups atomic.Int32
	var receiptAgedOut atomic.Bool
	storedAnswer := make(chan listenerwire.SendResponse, 1)
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.URL.Path != "/v1/messages/send" {
			return nil
		}
		if response.Request.Method == http.MethodPut {
			lookups.Add(1)
			return nil
		}
		if response.Request.Method != http.MethodPost || sends.Add(1) != 1 || response.StatusCode != http.StatusOK {
			return nil
		}
		var answer listenerwire.SendResponse
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			t.Error(err)
		}
		storedAnswer <- answer
		return errors.New("lose the reply after the listener stored the approval notice")
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		connection, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = connection.Close()
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if receiptAgedOut.Load() && r.Method == http.MethodPut && r.URL.Path == "/v1/messages/send" {
			lookups.Add(1)
			core.WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Code: listenerwire.CodeTaskNoticeReceiptMissing, Error: "no matching stored notice"})
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	api.ServerDepsForTest(rig.Served).Envoy = dispatchenvoy.New(front.URL,
		dispatchenvoy.WithAccountTokenFile(listener.AccountTokenFile(t)))

	intents := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if len(intents) != 1 {
		t.Fatalf("admitted notice has %d delivery intents, want one", len(intents))
	}
	intent := intents[0]
	relay := api.ServerBackgroundForTest(rig.Served).RelayIntent
	outcome, err := relay(t.Context(), intent, nil, model.Fence{})
	if err != nil || outcome.Settled || !outcome.Retry {
		t.Fatalf("relay after losing the listener reply = %+v (%v); want the original intent pending", outcome, err)
	}
	original := testwait.Receive(t, "the original listener envelope before losing its reply", storedAnswer)
	if original.EventID == "" || original.Recipient != rig.worker.Token || original.Duplicate ||
		listener.StoredForSession(t, rig.worker.Token, launchNoticeText) != 1 {
		t.Fatalf("the original listener send did not store exactly one approval notice: %+v", original)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update delivery_intents set first_tried_at = now() - interval '73 hours'
		where id = $1`, intent.ID); err != nil {
		t.Fatal(err)
	}
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
	want := first
	want.DeliveryState, want.EnvelopeID = report.TaskNoticeSent, original.EventID
	if recovered := rig.receipt(t, http.MethodPut, version); recovered != want || lookups.Load() == 0 {
		t.Fatalf("receipt recovered by relay = %+v with %d lookups, want %+v", recovered, lookups.Load(), want)
	}
	receiptAgedOut.Store(true)
	before := lookups.Load()
	if recovered := rig.receipt(t, http.MethodPut, version); recovered != want || lookups.Load() != before {
		t.Fatalf("the durable receipt changed after the listener lost its copy: %+v with %d new lookups", recovered, lookups.Load()-before)
	}
	receiptAgedOut.Store(false)
	markLaunchNoticeFailed(t, rig.TaskWorkflowRig, first.MessageID, 73, true)
	if recovered := rig.receipt(t, http.MethodPut, version); recovered != want {
		t.Fatalf("receipt recovered by the route from an earlier failed row = %+v, want %+v", recovered, want)
	}
	catchUp := "after:" + first.MessageID + ":spec@6"
	apitest.RequireRefused(t, rig.Serve(rig.notice(t, http.MethodPost, 1, rig.Daemon, "default/work", catchUp)),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	rig.requireNoticeRows(t, 1)
	receiptAgedOut.Store(true)
	queued := rig.receipt(t, http.MethodPost, catchUp)
	receiptAgedOut.Store(false)
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, queued.MessageID)
	refused := testserver.IntentsOf(t, rig.Database, queued.MessageID)
	if len(refused) != 1 || refused[0].State != model.IntentRefused || refused[0].FirstTriedAt != nil {
		t.Fatalf("catch-up whose predecessor was found at relay left %+v, want refusal before any send", refused)
	}
	apitest.WantStatus(t, "complete the original launch", rig.Serve(rig.ReportRequest(t, rig.attempt, rig.worker,
		report.Submission{Launch: 1, BindingID: rig.binding, Facts: report.Facts{Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}},
		uuid.NewString())), http.StatusOK)
	markLaunchNoticeFailed(t, rig.TaskWorkflowRig, first.MessageID, 71, true)
	if recovered := rig.receipt(t, http.MethodPut, version); recovered != want {
		t.Fatalf("receipt recovered after retirement = %+v, want %+v", recovered, want)
	}
	if sends.Load() != 1 || listener.StoredForSession(t, rig.worker.Token, launchNoticeText) != 1 {
		t.Fatalf("an expired replay sent %d notices; want the one originally stored notice", sends.Load())
	}
	rig.requireNoticeRows(t, 2)
}
