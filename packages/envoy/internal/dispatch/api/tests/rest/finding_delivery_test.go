//go:build testhooks

package rest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type heldFinding struct {
	testserver.TaskSettlementFixture
	intent model.DeliveryIntent
	finish func()
}

func newHeldFinding(t *testing.T) heldFinding {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-finding-implementer")
	f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-finding-tester")
	testBinding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	view := f.Workflow(t)
	if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work {
		t.Fatalf("the failed build started the fixes %+v, want one of %s", view.CIFailures, work)
	}
	fix, fixer := view.CIFailures[0].Fix, f.Worker(t, apitest.TourRecipient)
	fixBinding := f.ConfirmAt(t, fix, fixer, apitest.TaskWorkflowHead)
	finding := f.ReportFor(t, test, testBinding, tester, report.Facts{
		Summary: "A case still fails", Verdict: "fail", FailedTasks: []string{"work"}, Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
	intents, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool, `state = 'pending' and event_id in (
		select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3)`, f.Issue.Key, report.Event, finding.ID)
	if err != nil || len(intents) != 1 || !strings.HasPrefix(intents[0].DedupeID, core.TaskFixFindingIntentPrefixForTest) {
		t.Fatalf("the finding %s wrote the intents %+v (%v), want one of its own key", finding.ID, intents, err)
	}
	return heldFinding{TaskSettlementFixture: f, intent: intents[0], finish: func() {
		t.Helper()
		f.ReportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "Finished the fix", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}"})
	}}
}

// relayCheckedPast relays the finding with its check held until bound after the finding's creation has passed.
func (f heldFinding) relayCheckedPast(t *testing.T, bound time.Duration) {
	t.Helper()
	const left = 3 * time.Second
	if _, err := f.Database.Pool.Exec(t.Context(), `
		with aged as (
			update delivery_intents set created_at = now() - make_interval(secs => $2) where id = $1 returning post_id
		)
		update message_deliveries d set created_at = now() - make_interval(secs => $2) from aged where d.message_id = aged.post_id
	`, f.intent.ID, (bound - left).Seconds()); err != nil {
		t.Fatalf("age the finding to its bound less %s: %v", left, err)
	}
	aged, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool, `id = $1`, f.intent.ID)
	if err != nil || len(aged) != 1 {
		t.Fatalf("read the aged intent: %+v, %v", aged, err)
	}
	hold, err := f.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the hold of the check: %v", err)
	}
	defer func() { _ = hold.Rollback(t.Context()) }()
	if _, err := hold.Exec(t.Context(), `lock table workflow_task_attempts in access exclusive mode`); err != nil {
		t.Fatalf("hold the read of the workflow: %v", err)
	}
	result := make(chan error, 1)
	go func() {
		outcome, err := api.ServerBackgroundForTest(f.Served).RelayIntent(t.Context(), aged[0], nil, model.Fence{})
		if err == nil && !outcome.Settled {
			err = fmt.Errorf("the relay answered %+v, want the finding settled", outcome)
		}
		result <- err
	}()
	testwait.UntilBeforeAnswer(t, "the finding's check to wait for the workflow", "the relay", result, func() (bool, bool) {
		var waits bool
		if err := f.Database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_locks where relation = 'workflow_task_attempts'::regclass and not granted
			               and database = (select oid from pg_database where datname = current_database()))
		`).Scan(&waits); err != nil {
			t.Fatalf("read who waits for the workflow: %v", err)
		}
		return waits, waits
	})
	if _, err := f.Database.Pool.Exec(t.Context(), `
		select pg_sleep(greatest(extract(epoch from created_at + make_interval(secs => $2) - clock_timestamp())::float8, 0) + 0.1)
		from delivery_intents where id = $1
	`, f.intent.ID, bound.Seconds()); err != nil {
		t.Fatalf("wait for the finding's bound: %v", err)
	}
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatalf("let the check go on: %v", err)
	}
	if err := testwait.Receive(t, "the relay of the finding to end", result); err != nil {
		t.Fatal(err)
	}
}

func TestAFindingGoesOutOnlyWhileItsFixIsHeldAndItsBoundHasNotPassed(t *testing.T) {
	t.Parallel()
	const held, ended, checkedPastTheBound = "held", "ended", "held, and checked past the bound"
	for _, row := range []struct {
		fix              string
		gone             bool
		sends, published int
		state, failure   string
	}{
		{fix: held, sends: 1, state: model.DeliveryStateSent},
		{fix: ended, state: model.DeliveryStateFailed, failure: api.ErrStaleFixFindingForTest.Error()},
		{fix: checkedPastTheBound, state: model.DeliveryStateFailed, failure: fmt.Sprintf(api.IntentPastBoundFormatForTest, 72)},
		{fix: held, gone: true, published: 1, state: model.DeliveryStateQueued},
		{fix: ended, gone: true, state: model.DeliveryStateFailed, failure: api.ErrStaleFixFindingForTest.Error()},
		{fix: checkedPastTheBound, gone: true, state: model.DeliveryStateFailed, failure: contracts.NoLiveSession},
	} {
		t.Run(fmt.Sprintf("the fix is %s, its session gone %t", row.fix, row.gone), func(t *testing.T) {
			t.Parallel()
			f := newHeldFinding(t)
			var mu sync.Mutex
			var sent []string
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					var send listenerwire.SendRequest
					if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
						t.Errorf("decode a send: %v", err)
					}
					mu.Lock()
					sent = append(sent, send.IdempotencyKey)
					mu.Unlock()
					core.WriteJSON(w, http.StatusOK, map[string]string{
						"event_id": "envelope-finding", "recipient": apitest.TourRecipient,
						"recipient_state": dispatchenvoy.StateLive, "state": dispatchenvoy.SendStateConnected,
					})
				case r.URL.Path == "/v1/registry/"+apitest.TourRecipient && !row.gone:
					core.WriteJSON(w, http.StatusOK, apitest.ReadAsBeforeLiveRow(apitest.TourRecipient,
						apitest.ReadAsBeforeSession{Title: "fixer", Capabilities: []string{"steer", "aside", "btw"}}))
				default:
					core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "no live session " + apitest.TourRecipient, "state": dispatchenvoy.StateGone})
				}
			}))
			t.Cleanup(listener.Close)
			publisher := api.NewAgentPublishRecorder()
			api.ServerDepsForTest(f.Served).Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))
			api.ServerDepsForTest(f.Served).AgentPublisher = publisher
			bound := model.IntentSendWindow
			if row.gone {
				testserver.ExpireFindingTakeover(t, f.TaskSettlementFixture, f.intent.ID)
				bound = model.IntentMaxRetryAge
			}
			switch row.fix {
			case ended:
				f.finish()
				fallthrough
			case held:
				testserver.RelaySeededIntents(t, f.Served, f.Database, f.intent.PostID)
			case checkedPastTheBound:
				f.relayCheckedPast(t, bound)
			}

			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, slices.Repeat([]string{f.intent.DedupeID}, row.sends)) {
				t.Errorf("the listener took the sends %q, want %d of %q", sent, row.sends, f.intent.DedupeID)
			}
			if published := publisher.Published(); len(published) != row.published {
				t.Errorf("the queue took %+v, want %d", published, row.published)
			}
			delivery, err := core.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, f.intent.PostID, 1)
			if err != nil || delivery.State != row.state || !strings.HasPrefix(core.DerefForTest(delivery.Error), row.failure) ||
				(row.failure == "") != (delivery.Error == nil) {
				t.Errorf("the finding's attempt reads %s with the reason %q (%v), want %s with %q",
					delivery.State, core.DerefForTest(delivery.Error), err, row.state, row.failure)
			}
		})
	}
}
