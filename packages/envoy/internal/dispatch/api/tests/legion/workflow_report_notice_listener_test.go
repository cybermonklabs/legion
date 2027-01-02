//go:build testhooks

package legion_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestHeldReportRefusalReachesTheNewExecutingArchitectOnceAfterLostAcknowledgement(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	const repository = "acme/source"
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), repository)
	executing, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	grant := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "the other team takes the source task",
		source.Call(t, http.MethodPost, "/tasks/work/take", executing.Daemon,
			apitest.OutsideTaskTakeBody(executing.Issue.Key, team, source.Revision(t, "work"), repository, "implementer")), http.StatusOK))
	worker := executing.Worker(t, "ses_held_refusal_worker")
	replacementKey := laterKeyForTaskConversation(t, executing, worker.Token)
	binding := uuid.NewString()
	apitest.WantStatus(t, "the executing daemon confirms the original task's launch",
		source.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, executing.Daemon,
			report.Binding{TeamRun: team, Session: worker.Token, BindingID: binding, WorkerKey: &worker.Broker.Jkt,
				ReadinessRevision: source.LaunchRevision(t, grant.Attempt)}), http.StatusOK)
	apitest.WantStatus(t, "the source daemon clears its architect",
		source.Call(t, http.MethodPut, "/role-holder-session-set", source.Daemon,
			map[string]any{"holders": []any{}}), http.StatusOK)
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	if got := apitest.CountRows(t, source.Database, `select count(*) from issue_role_session_holders where issue_key = $1 and role = 'architect'`, source.Issue.Key); got != 0 {
		t.Fatalf("the parked source still holds %d architects", got)
	}

	listener := listenerservertest.Start(t)
	former := executing.Worker(t, "ses_held_refusal_former_architect")
	architect := executing.Worker(t, "ses_held_refusal_executing_architect")
	controller := executing.Worker(t, "ses_held_refusal_controller")
	setArchitect := func(holder testserver.TourCaller) {
		t.Helper()
		apitest.WantStatus(t, "publish the executing team's architect", executing.Call(t, http.MethodPut,
			"/role-holder-session-set", executing.Daemon, map[string]any{"holders": []map[string]string{
				{"role": "architect", "session": holder.Token},
			}}), http.StatusOK)
	}
	setArchitect(former)
	currentInbox := listener.Register(t, architect.Token, "The executing architect", "aside", "btw", "steer")
	otherInboxes := []*listenerservertest.Session{
		listener.Register(t, former.Token, "The former executing architect", "aside", "btw", "steer"),
		listener.Register(t, controller.Token, "The project controller", "aside", "btw", "steer"),
		listener.Register(t, worker.Token, "The reporting worker", "aside", "btw", "steer"),
	}

	upstream, err := url.Parse(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var dropped atomic.Bool
	acknowledgements := make(chan listenerwire.SendResponse, 1)
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.URL.Path != "/v1/messages/send" || response.StatusCode/100 != 2 || !dropped.CompareAndSwap(false, true) {
			return nil
		}
		var answer listenerwire.SendResponse
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			t.Errorf("decode the successful listener acknowledgement: %v", err)
		} else {
			acknowledgements <- answer
		}
		return errors.New("lose the acknowledgement of the first stored notice")
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		connection, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("cut the returned listener acknowledgement: %v", err)
			return
		}
		connection.Close()
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)

	deps := *api.ServerDepsForTest(source.Served)
	boot := func(listenerURL string) (*http.ServeMux, *api.ServerForTest, func()) {
		ctx, stop := context.WithCancel(t.Context())
		mux := http.NewServeMux()
		running := deps
		running.Events = events.NewBroker()
		running.Envoy = dispatchenvoy.New(listenerURL, dispatchenvoy.WithAccountTokenFile(listener.AccountTokenFile(t)))
		served := apptest.RegisterModules(mux, ctx, running)
		close := sync.OnceFunc(func() {
			stop()
			testserver.WaitBackgroundOf(t, served)
		})
		t.Cleanup(close)
		return mux, served, close
	}
	key := uuid.NewString()
	input := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
		Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: "acme/unrelated", Number: 1},
	}}
	request := func(caller testserver.TourCaller) *http.Request {
		return source.ReportRequest(t, grant.Attempt, caller, input, key)
	}
	refuseReplacementKey := func(handler http.Handler) {
		t.Helper()
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request(replacementKey))
		apitest.RequireRefused(t, answer, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	}
	firstMux, firstServer, stop := boot(front.URL)
	refuseReplacementKey(firstMux)
	if got := apitest.CountRows(t, source.Database, `select count(*) from request_keys where idempotency_key = $1`, key); got != 0 {
		t.Fatalf("the replacement process key took %d request keys before the original key reported", got)
	}
	first := loseReportAnswer(t, firstMux, request(worker), func() {})
	reason := apitest.RequireRefused(t, first, http.StatusBadRequest, "RUN_REPORT_INPUT").Error
	if !strings.Contains(reason, "different repository") {
		t.Fatalf("the held report was refused for a different reason: %q", reason)
	}
	setArchitect(architect)
	if err := api.ServerSettleOwedDeliveriesForTest(firstServer, t.Context()); err != nil {
		t.Fatal(err)
	}
	var messageID, body, target, issue string
	if err := source.Database.Pool.QueryRow(t.Context(), `
		select c.id::text, c.body, d.target, c.issue_key from comments c join comment_deliveries d on d.comment_id = c.id and d.attempt = 1
		where strpos(c.body, $1) > 0 and strpos(c.body, $2) > 0`, grant.Attempt, reason).Scan(&messageID, &body, &target, &issue); err != nil {
		t.Fatalf("read the executing team's final-refusal notice: %v", err)
	}
	if target != "session:"+architect.Token || issue != executing.Issue.Key || !strings.Contains(body, source.Issue.Key) {
		t.Fatalf("refusal routed to %s on %s: %q", target, issue, body)
	}
	firstOwed := testserver.IntentsOf(t, source.Database, messageID)
	if len(firstOwed) != 1 || firstOwed[0].State != model.IntentPending || firstOwed[0].AttemptCount != 0 {
		t.Fatalf("the first server owed %+v, want one untried delivery", firstOwed)
	}
	if count := listener.StoredForSession(t, architect.Token, messageID); count != 0 {
		t.Fatalf("listener stored %d notices before the first send", count)
	}
	setArchitect(former)
	if err := api.ServerSettleOwedDeliveriesForTest(firstServer, t.Context()); err != nil {
		t.Fatal(err)
	}
	if addressed := testserver.IntentsOf(t, source.Database, messageID); len(addressed) != 1 || addressed[0].ID != firstOwed[0].ID ||
		addressed[0].State != model.IntentPending {
		t.Fatalf("a change of architect after the notice was addressed left %+v, want the one delivery to %s", addressed, architect.Token)
	}
	outcome, err := api.ServerBackgroundForTest(firstServer).RelayIntent(t.Context(), firstOwed[0], nil, model.Fence{})
	if err != nil || outcome.Settled || !outcome.Retry || !dropped.Load() {
		t.Fatalf("the first relay after the lost acknowledgement = %+v (%v), dropped=%v", outcome, err, dropped.Load())
	}
	var firstAcknowledgement listenerwire.SendResponse
	select {
	case firstAcknowledgement = <-acknowledgements:
	default:
		t.Fatal("the fault did not intercept the first listener acknowledgement")
	}
	if firstAcknowledgement.EventID == "" || firstAcknowledgement.Recipient != architect.Token || firstAcknowledgement.Duplicate {
		t.Fatalf("first listener acknowledgement = %+v, want a new envelope for %s", firstAcknowledgement, architect.Token)
	}
	if count := listener.StoredForSession(t, architect.Token, messageID); count != 1 {
		t.Fatalf("listener stored %d notices before Dispatch saw its acknowledgement, want one", count)
	}
	stop()

	secondMux, secondServer, _ := boot(listener.URL)
	replay := httptest.NewRecorder()
	refuseReplacementKey(secondMux)
	secondMux.ServeHTTP(replay, request(worker))
	if replay.Code != first.Code || !apitest.Replayed(replay) || !bytes.Equal(replay.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("the replacement Dispatch returned %d %s, want the original refusal %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	if err := api.ServerSettleOwedDeliveriesForTest(secondServer, t.Context()); err != nil {
		t.Fatal(err)
	}
	stillOwed := testserver.IntentsOf(t, source.Database, messageID)
	if len(stillOwed) != 1 || stillOwed[0].ID != firstOwed[0].ID || stillOwed[0].State != model.IntentPending {
		t.Fatalf("the replacement server owed %+v, want the original intent %s pending", stillOwed, firstOwed[0].ID)
	}
	outcome, err = api.ServerBackgroundForTest(secondServer).RelayIntent(t.Context(), stillOwed[0], nil, model.Fence{})
	if err != nil || !outcome.Settled {
		t.Fatalf("relay the original intent on the replacement server: %+v (%v)", outcome, err)
	}
	sent := testserver.ReadMessageDelivery(t, source.Database, messageID, 1)
	frames := currentInbox.Heard(t, []string{messageID})[messageID]
	if sent.State != model.DeliveryStateSent || sent.SessionID != architect.Token || !sent.Duplicate ||
		sent.EnvelopeID != nil && *sent.EnvelopeID != firstAcknowledgement.EventID ||
		len(frames) != 1 || frames[0].Envelope.EventID != firstAcknowledgement.EventID || frames[0].Envelope.Source != "dispatch" {
		t.Fatalf("the executing architect must take one frame from the first send: acknowledgement=%+v delivery=%+v frames=%+v",
			firstAcknowledgement, sent, frames)
	}
	var received struct {
		Event struct {
			Payload model.Message `json:"payload"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(frames[0].Envelope.Payload), &received); err != nil ||
		received.Event.Payload.ID != messageID || received.Event.Payload.Body != body {
		t.Fatalf("the executing architect did not receive the exact message with the refusal reason: %+v (%v)", received, err)
	}
	for _, inbox := range otherInboxes {
		if got := inbox.Heard(t, nil, messageID)[messageID]; len(got) != 0 {
			t.Errorf("the listener sent the refusal to %s: %+v", inbox.ID, got)
		}
	}
	if count := listener.StoredForSession(t, architect.Token, messageID); count != 1 {
		t.Fatalf("listener retained %d copies after the successful retry, want one", count)
	}
	if got := apitest.CountRows(t, source.Database, `select count(*) from comments where strpos(body, $1) > 0 and strpos(body, $2) > 0`, grant.Attempt, reason); got != 1 {
		t.Errorf("Dispatch wrote %d copies of the final-refusal notice", got)
	}
	if got := apitest.CountRows(t, source.Database, `select count(*) from workflow_run_report_refusals
		where issue_key = $1 and run_id = $2::uuid and request_key = $3`, source.Issue.Key, grant.Attempt, key); got != 1 {
		t.Errorf("the original task holds %d refusals under the worker's original key", got)
	}
	t.Logf("held refusal %s retained under %s, one message %s and envelope %s reached %s across a lost listener acknowledgement",
		key, source.Issue.Key, messageID, firstAcknowledgement.EventID, architect.Token)
}
