//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
)

type launchNoticeRig struct {
	testserver.TaskWorkflowRig
	worker                 testserver.TourCaller
	attempt, team, binding string
}

func newLaunchNoticeRig(t *testing.T) launchNoticeRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "other", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-0123456789abcdef")
	attempt := rig.Take(t, "work", team)
	return launchNoticeRig{TaskWorkflowRig: rig, worker: worker, attempt: attempt, team: team, binding: rig.Confirm(t, attempt, team, worker)}
}

func (rig launchNoticeRig) notice(t *testing.T, key, text string) *http.Request {
	t.Helper()
	request := rig.RequestFor(t, http.MethodPost, "/runs/"+rig.attempt+"/launches/1/notices", rig.Daemon,
		map[string]string{"task": "default/work", "notice_key": "design-news:" + rig.binding + ":" + key, "text": text})
	request.Header.Set("X-Dispatch-Task-Session", rig.worker.Token)
	request.Header.Set("X-Dispatch-Task-Team", rig.team)
	request.Header.Set("X-Dispatch-Task-Binding", rig.binding)
	return request
}

func (rig launchNoticeRig) reportRequest(t *testing.T) *http.Request {
	t.Helper()
	return rig.ReportRequest(t, rig.attempt, rig.worker, report.Submission{Launch: 1, BindingID: rig.binding,
		Facts: report.Facts{Summary: "Made the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}}, uuid.NewString())
}

func (rig launchNoticeRig) checkRows(t *testing.T, want int) {
	t.Helper()
	var messages, attempts, intents int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from messages where issue_key = $1),
		(select count(*) from message_deliveries d join messages m on m.id = d.message_id where m.issue_key = $1),
		(select count(*) from delivery_intents d join messages m on m.id = d.post_id where m.issue_key = $1 and d.post_kind = 'message')`,
		rig.Issue.Key).Scan(&messages, &attempts, &intents); err != nil {
		t.Fatal(err)
	}
	if messages != want || attempts != want || intents != want {
		t.Fatalf("messages, attempts, intents = %d, %d, %d, want %d each", messages, attempts, intents, want)
	}
}

func wantNoticeRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	apitest.WantStatus(t, "refuse the notice", response, status)
	if got := apitest.ResponseCode(t, response); got != code {
		t.Fatalf("refusal = %s, want %s", got, code)
	}
}

func TestLaunchNoticeReportFirst(t *testing.T) {
	rig := newLaunchNoticeRig(t)
	apitest.WantStatus(t, "complete the exact launch", rig.Serve(rig.reportRequest(t)), http.StatusOK)
	wantNoticeRefusal(t, rig.Serve(rig.notice(t, "design-news:first", "Approved design changed.")), http.StatusConflict, "RUN_REPORT_CONFLICT")
	rig.checkRows(t, 0)
}

func TestLaunchNoticeBlocksReportUntilDurablyAccepted(t *testing.T) {
	rig := newLaunchNoticeRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	entered, release := make(chan uint32, 1), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	*api.ServerBeforeDeliveryCommitForTest(rig.Served) = func(ctx context.Context, tx pgx.Tx, write core.DeliveryWrite) error {
		if write.PostKind != "message" || write.PostID == "" || len(write.IntentIDs) != 1 {
			return fmt.Errorf("unexpected notice commit: %+v", write)
		}
		entered <- tx.Conn().PgConn().PID()
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	const key, body = "design-news:before-report", "Approved design changed."
	notice := rig.notice(t, key, body).WithContext(ctx)
	reportRequest := rig.reportRequest(t).WithContext(ctx)
	noticeResult, reportResult := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { noticeResult <- rig.Serve(notice) }()
	var backend uint32
	select {
	case backend = <-entered:
	case response := <-noticeResult:
		t.Fatalf("notice returned before its commit seam: %d %s", response.Code, response.Body)
	case <-ctx.Done():
		t.Fatal("notice did not reach its commit seam")
	}
	rig.checkRows(t, 0)
	go func() { reportResult <- rig.Serve(reportRequest) }()
	for {
		var blocked bool
		if err := rig.Database.Pool.QueryRow(ctx, `select exists (
			select from pg_locks where locktype = 'advisory' and not granted
			and $1::integer = any(pg_blocking_pids(pid)))`, int32(backend)).Scan(&blocked); err != nil {
			t.Fatalf("read report waiting on the notice backend %d: %v", backend, err)
		}
		if blocked {
			t.Logf("PostgreSQL observed the report advisory-lock waiter blocked by notice backend %d", backend)
			break
		}
		select {
		case response := <-reportResult:
			t.Fatalf("report returned while the notice transaction was held: %d %s", response.Code, response.Body)
		case <-ctx.Done():
			t.Fatal("report did not wait on the notice transaction's owner lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	close(release)
	accepted := apitest.WantStatus(t, "accept the notice under custody", <-noticeResult, http.StatusOK)
	apitest.WantStatus(t, "complete after the notice commits", <-reportResult, http.StatusOK)
	receipt := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, accepted)
	if receipt.MessageID == "" || receipt.Issue != rig.Issue.Key || receipt.Run != rig.attempt || receipt.Task != "default/work" ||
		receipt.Launch != 1 || receipt.Session != rig.worker.Token || receipt.TeamRun != rig.team || receipt.BindingID != rig.binding {
		t.Fatalf("accepted notice named the wrong launch: %+v", receipt)
	}
	var noticeSeq, reportSeq int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		(select seq from events where issue_key = $1 and type = 'message.created'),
		(select seq from events where issue_key = $1 and type = 'workflow.report.accepted')`, rig.Issue.Key).Scan(&noticeSeq, &reportSeq); err != nil {
		t.Fatal(err)
	}
	if noticeSeq >= reportSeq {
		t.Fatalf("notice seq %d did not precede report seq %d", noticeSeq, reportSeq)
	}
	replay := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t,
		apitest.WantStatus(t, "recover the original receipt after completion", rig.Serve(rig.notice(t, key, body)), http.StatusOK))
	if replay != receipt {
		t.Fatalf("replay receipt = %+v, first = %+v", replay, receipt)
	}
	unproven := rig.notice(t, key, body)
	unproven.Header.Set("X-Dispatch-Task-Binding", uuid.NewString())
	wantNoticeRefusal(t, rig.Serve(unproven), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	wantNoticeRefusal(t, rig.Serve(rig.notice(t, key, "Different body.")), http.StatusConflict, "TASK_LAUNCH_NOTICE_KEY_CONFLICT")
	wantNoticeRefusal(t, rig.Serve(rig.notice(t, "design-news:too-late", body)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	rig.checkRows(t, 1)
}

func TestLaunchNoticeRelayKeepsTheStoppedSession(t *testing.T) {
	for _, tc := range []struct {
		name, replySession, finalState string
	}{
		{name: "stopped original session", replySession: "session-0123456789abcdef", finalState: "queued"},
		{name: "successor reply", replySession: "session-successor", finalState: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newLaunchNoticeRig(t)
			const text = "The approved design changed."
			const versions = "spec@5"
			const serviceToken = "header.eyJleHAiOjQxMDI0NDQ4MDB9.signature"
			key := "design-news:" + rig.binding + ":" + versions
			var sends atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					sends.Add(1)
					if r.Header.Get("Authorization") != "Bearer "+serviceToken ||
						r.Header.Get(listenerwire.ReadsHeader) != listenerwire.ReadsKeyTaken {
						t.Error("the request must carry the Dispatch service identity and negotiate the saved-key response")
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					var input listenerwire.SendRequest
					if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if input.TargetSession != rig.worker.Token || input.Handoff == nil || *input.Handoff ||
						input.ConnectedOnly || input.Role != "" || input.Project != "" || input.Source != "agent" ||
						input.SourceSession != "legion-daemon:"+core.LegionProjectOfForTest(rig.Issue.Key) ||
						input.IdempotencyKey != key || input.Message != text || input.Payload != nil || len(input.ExpectsReply) != 0 {
						t.Errorf("listener got %+v, want the original plain text and key with handoff disabled and stopped sessions allowed", input)
						w.WriteHeader(http.StatusConflict)
						return
					}
					core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "stored-notice", "recipient": tc.replySession, "state": "stopped"})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer listener.Close()
			token := apitest.AccountTokenFile(t, serviceToken)
			api.ServerDepsForTest(rig.Served).Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(token))
			receipt := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, apitest.WantStatus(t, "commit the notice", rig.Serve(rig.notice(t, versions, text)), http.StatusOK))
			if receipt.MessageID == "" || receipt.DeliveryState != "pending" || sends.Load() != 0 {
				t.Fatalf("receipt = %+v after %d sends, want durable acceptance before the relay runs", receipt, sends.Load())
			}
			apitest.WantStatus(t, "complete after durable acceptance and before listener delivery", rig.Serve(rig.reportRequest(t)), http.StatusOK)
			wantNoticeRefusal(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/messages/"+receipt.MessageID+"/deliveries",
				map[string]string{"delivery": "aside"}, "alice"), http.StatusBadRequest, "MESSAGE_INPUT")
			testserver.RelaySeededIntents(t, rig.Served, rig.Database, receipt.MessageID)
			settled := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, apitest.WantStatus(t, "read the settled listener answer through the exact replay", rig.Serve(rig.notice(t, versions, text)), http.StatusOK))
			if settled.MessageID != receipt.MessageID || settled.Session != rig.worker.Token || settled.DeliveryState != tc.finalState || sends.Load() != 1 {
				t.Fatalf("receipt = %+v after %d sends, want the original receipt with %s for the original session", settled, sends.Load(), tc.finalState)
			}
			delivery, err := core.LoadMessageDeliveryAttemptForTest(t.Context(), rig.Database.Pool, receipt.MessageID, 1)
			if err != nil || delivery.AcceptedAt != nil {
				t.Fatalf("listener response was treated as an inbox acknowledgment: %+v, %v", delivery, err)
			}
			rig.checkRows(t, 1)
		})
	}
}

func TestLaunchNoticeRequiresExactAuthority(t *testing.T) {
	rig := newLaunchNoticeRig(t)
	other := rig.Worker(t, "session-fedcba9876543210")
	otherBinding := rig.Confirm(t, rig.Take(t, "other", rig.team), rig.team, other)
	for _, tc := range []struct {
		header, value string
	}{
		{"X-Dispatch-Task-Team", uuid.NewString()},
		{"X-Dispatch-Task-Binding", otherBinding},
		{"X-Dispatch-Task-Session", other.Token},
		{"X-Dispatch-Task-Session", ""},
	} {
		request := rig.notice(t, "design-news:auth", "Approved design changed.")
		request.Header.Set(tc.header, tc.value)
		apitest.WantStatus(t, "refuse proof with incorrect "+tc.header, rig.Serve(request), http.StatusForbidden)
	}
	request := rig.RequestFor(t, http.MethodPost, "/runs/"+rig.attempt+"/launches/1/notices", rig.worker,
		map[string]string{"task": "default/work", "notice_key": "design-news:" + rig.binding + ":spec@5", "text": "Approved design changed."})
	apitest.WantStatus(t, "refuse the worker's own credential", rig.Serve(request), http.StatusForbidden)
	request = rig.RequestFor(t, http.MethodPost, "/runs/"+rig.attempt+"/launches/1/notices", rig.Daemon,
		map[string]string{"task": "default/other", "notice_key": "design-news:" + rig.binding + ":spec@5", "text": "Approved design changed."})
	request.Header.Set("X-Dispatch-Task-Session", rig.worker.Token)
	request.Header.Set("X-Dispatch-Task-Team", rig.team)
	request.Header.Set("X-Dispatch-Task-Binding", rig.binding)
	apitest.WantStatus(t, "refuse the other task", rig.Serve(request), http.StatusNotFound)
	rig.checkRows(t, 0)
	apitest.WantStatus(t, "authorize the exact daemon proof", rig.Serve(rig.notice(t, "design-news:auth", "Approved design changed.")), http.StatusOK)
	rig.checkRows(t, 1)
	t.Run("same key after its duplicate window", checkTaskLaunchNoticeExpiredReplay)
}

func checkTaskLaunchNoticeExpiredReplay(t *testing.T) {
	rig := newLaunchNoticeRig(t)
	const key, text = "spec@5", "The approved design changed."
	notice := func() report.TaskLaunchNoticeReceipt {
		t.Helper()
		return apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t,
			apitest.WantStatus(t, "post the exact notice", rig.Serve(rig.notice(t, key, text)), http.StatusOK))
	}
	first := notice()
	var sends atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "a-second-delivery", "recipient": rig.worker.Token, "state": "stopped"})
	}))
	defer listener.Close()
	token := apitest.AccountTokenFile(t, "header.eyJleHAiOjQxMDI0NDQ4MDB9.signature")
	api.ServerDepsForTest(rig.Served).Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(token))
	ageFirstTry := func(hours int) {
		t.Helper()
		tag, err := rig.Database.Pool.Exec(t.Context(), `update delivery_intents
			set first_tried_at = now() - make_interval(hours => $2), created_at = now() - make_interval(hours => $2)
			where post_id = $1 and attempt = 1`, first.MessageID, hours)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the original try to %d hours ago: %v, %v", hours, tag, err)
		}
	}
	ageFirstTry(71)
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
	retry := notice()
	if retry != first {
		t.Fatalf("the retry within the duplicate window = %+v, want the original identity pending: %+v", retry, first)
	}
	ageFirstTry(73)
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
	replay := notice()
	intents := testserver.IntentsOf(t, rig.Database, first.MessageID)
	if replay.MessageID != first.MessageID || replay.DeliveryState != report.TaskNoticeFailed ||
		!strings.Contains(replay.DeliveryError, "duplicate window has ended") || sends.Load() != 0 ||
		len(intents) != 2 || intents[1].State != "failed" || intents[1].FirstTriedAt != nil {
		t.Fatalf("after the earlier send aged out, got receipt %+v, %d listener sends and intents %+v", replay, sends.Load(), intents)
	}
}

func TestLaunchNoticeCatchUpRequiresTheCurrentBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, launchNoticeRig)
	}{
		{name: "reported", change: func(t *testing.T, rig launchNoticeRig) {
			apitest.WantStatus(t, "complete the task before the catch-up", rig.Serve(rig.reportRequest(t)), http.StatusOK)
		}},
		{name: "replaced", change: func(t *testing.T, rig launchNoticeRig) {
			path := "/runs/" + rig.attempt + "/launches/"
			apitest.WantStatus(t, "retire the old launch", rig.Call(t, http.MethodDelete, path+"1?cancel=true", rig.Daemon, nil), http.StatusOK)
			successor := rig.Worker(t, "session-fedcba9876543210")
			apitest.WantStatus(t, "bind the replacement launch", rig.Call(t, http.MethodPut, path+"2"+apitest.DurableReportBind,
				rig.Daemon, report.Binding{TeamRun: rig.team, Session: successor.Token, BindingID: uuid.NewString(),
					ReadinessRevision: rig.LaunchRevision(t, rig.attempt)}), http.StatusOK)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newLaunchNoticeRig(t)
			const key, text = "spec@5", "The approved design changed."
			var sends atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "wrong-replay", "recipient": rig.worker.Token, "state": "stopped"})
			}))
			defer listener.Close()
			token := apitest.AccountTokenFile(t, "header.eyJleHAiOjQxMDI0NDQ4MDB9.signature")
			api.ServerDepsForTest(rig.Served).Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(token))
			first := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, apitest.WantStatus(t, "accept the original notice",
				rig.Serve(rig.notice(t, key, text)), http.StatusOK))
			if first.MessageID == "" || first.DeliveryState != report.TaskNoticePending || first.RetryWindowEnded {
				t.Fatalf("original notice receipt = %+v, want pending with its retry window open", first)
			}
			tag, err := rig.Database.Pool.Exec(t.Context(), `update delivery_intents
				set first_tried_at = now() - interval '73 hours', created_at = now() - interval '73 hours'
				where post_id = $1 and attempt = 1`, first.MessageID)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("age the original delivery intent: %v, %v", tag, err)
			}
			testserver.RelaySeededIntents(t, rig.Served, rig.Database, first.MessageID)
			tc.change(t, rig)
			replayed := apitest.DecodeBody[report.TaskLaunchNoticeReceipt](t, apitest.WantStatus(t, "read the original receipt",
				rig.Serve(rig.notice(t, key, text)), http.StatusOK))
			if replayed.MessageID != first.MessageID || replayed.DeliveryState != report.TaskNoticeFailed || !replayed.RetryWindowEnded {
				t.Fatalf("the original receipt became %+v, want the same failed message with its retry window closed", replayed)
			}
			recoveryKey := "after:" + first.MessageID + ":spec@6"
			wantNoticeRefusal(t, rig.Serve(rig.notice(t, recoveryKey, "Catch up to the next approved design.")), http.StatusConflict, "RUN_REPORT_CONFLICT")
			if sends.Load() != 0 {
				t.Fatalf("the listener got %d sends after the retry window closed", sends.Load())
			}
			rig.checkRows(t, 1)
		})
	}
}
