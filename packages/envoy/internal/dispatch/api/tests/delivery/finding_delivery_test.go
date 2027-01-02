//go:build testhooks

package delivery_test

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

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
		{fix: ended, state: model.DeliveryStateFailed, failure: conversations.ErrStaleFixFindingForTest.Error()},
		{fix: checkedPastTheBound, state: model.DeliveryStateFailed, failure: fmt.Sprintf(conversations.IntentPastBoundFormatForTest, int(model.IntentMaxRetryAge/time.Hour))},
		{fix: held, gone: true, published: 1, state: model.DeliveryStateQueued},
		{fix: ended, gone: true, state: model.DeliveryStateFailed, failure: conversations.ErrStaleFixFindingForTest.Error()},
		{fix: checkedPastTheBound, gone: true, state: model.DeliveryStateFailed, failure: contracts.NoLiveSession},
	} {
		t.Run(fmt.Sprintf("the fix is %s, its session gone %t", row.fix, row.gone), func(t *testing.T) {
			t.Parallel()
			f := testserver.NewHeldFinding(t)
			var mu sync.Mutex
			var sent []string
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/send/routine-v1"):
					if r.URL.Path == "/v1/messages/send/routine-v1" {
						w.Header().Set("Envoy-Routine-Delivery", "1")
					}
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
					core.WriteJSON(w, http.StatusOK, apitest.ReadAsBeforeLiveRow(apitest.TourRecipient, "fixer", []string{"steer", "aside", "btw"}))
				default:
					core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "no live session " + apitest.TourRecipient, "state": dispatchenvoy.StateGone})
				}
			}))
			t.Cleanup(listener.Close)
			publisher := testserver.AdmittedAgentPublisher{AgentPublishRecorder: conversations.NewAgentPublishRecorder(), Admission: testserver.ControllerDeliveryAdmission(t, f.Database)}
			(*api.ServerDepsForTest(f.Served)).Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))
			(*api.ServerDepsForTest(f.Served)).AgentPublisher = publisher
			(*api.ServerDepsForTest(f.Served)).ControllerDeliveryGate = true
			if row.gone {
				testserver.ExpireFindingTakeover(t, f.TaskSettlementFixture, f.Intent.ID)
			}
			switch row.fix {
			case ended:
				f.Finish()
				fallthrough
			case held:
				testserver.RelaySeededIntents(t, f.Served, f.Database, f.Intent.PostID)
			case checkedPastTheBound:
				f.RelayCheckedPast(t, model.IntentMaxRetryAge)
			}

			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, slices.Repeat([]string{f.Intent.DedupeID}, row.sends)) {
				t.Errorf("the listener took the sends %q, want %d of %q", sent, row.sends, f.Intent.DedupeID)
			}
			if published := publisher.Published(); len(published) != row.published {
				t.Errorf("the queue took %+v, want %d", published, row.published)
			}
			delivery, err := conversationkit.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, f.Intent.PostID, 1)
			if err != nil || delivery.State != row.state || !strings.HasPrefix(core.DerefForTest(delivery.Error), row.failure) ||
				(row.failure == "") != (delivery.Error == nil) {
				t.Errorf("the finding's attempt reads %s with the reason %q (%v), want %s with %q",
					delivery.State, core.DerefForTest(delivery.Error), err, row.state, row.failure)
			}
		})
	}
}
