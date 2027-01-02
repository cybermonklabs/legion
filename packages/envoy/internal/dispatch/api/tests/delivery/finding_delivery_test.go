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

// TestAFindingGoesToTheFixersOwnConversation: a new finding of a CI fix goes to its fixer as an aside, which
// the fixer's own model reads at its next request without its turn ending. As a side question (btw), only a
// copy of the conversation would read it, and the fixer would never see the finding.
func TestAFindingGoesToTheFixersOwnConversation(t *testing.T) {
	t.Parallel()
	f := testserver.NewHeldFinding(t)
	var mention string
	if err := f.Database.Pool.QueryRow(t.Context(), `select delivery from comment_mentions where comment_id::text = $1 and target = $2`,
		f.Intent.PostID, f.Intent.Target).Scan(&mention); err != nil {
		t.Fatalf("read the mention of the finding %s: %v", f.Intent.PostID, err)
	}
	if f.Intent.Delivery != "aside" || mention != "aside" {
		t.Fatalf("the finding goes to its fixer with the intent's delivery %q and the mention's %q, want aside for both", f.Intent.Delivery, mention)
	}
}

// TestARetryOfAFindingThatArrivedIsSentUnderAKeyOfItsOwn: a finding reached its fixer, and a person
// sends it again in its mode and in another. Each Retry goes out, under its own key, so the listener
// drops neither as a repeat of the first send. Once the fix is finished, a Retry is refused.
func TestARetryOfAFindingThatArrivedIsSentUnderAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	f := testserver.NewHeldFinding(t)
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		apitest.TourRecipient: {Title: "fixer", Capabilities: []string{"steer", "aside", "btw"}, Answer: apitest.ReadAsBeforeOncePerKey},
	}, nil)
	listened := apitest.NewListenerLog(t, listener.Url)
	api.ServerDepsForTest(f.Served).Envoy = dispatchenvoy.New(listened.Url, dispatchenvoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listened.Url)))
	testserver.RelaySeededIntents(t, f.Served, f.Database, f.Intent.PostID)
	want := []string{f.Intent.DedupeID}
	retry := func(mode string, number int) model.CommentDelivery {
		t.Helper()
		opened := apitest.DecodeBody[model.CommentDelivery](t, apitest.WantStatus(t, "the Retry in "+mode,
			apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v2/comments/"+f.Intent.PostID+"/deliveries",
				map[string]string{"target": f.Intent.Target, "delivery": mode}, "alice"), http.StatusCreated))
		if opened.Attempt != number {
			t.Fatalf("the Retry in %s opened attempt %d, want %d", mode, opened.Attempt, number)
		}
		testserver.RelaySeededIntents(t, f.Served, f.Database, f.Intent.PostID)
		settled, err := conversationkit.LoadCommentDeliveryForTest(t.Context(), f.Database.Pool, f.Intent.PostID, f.Intent.Target, number)
		if err != nil {
			t.Fatalf("read the attempt of the Retry in %s: %v", mode, err)
		}
		return settled
	}
	for index, mode := range []string{f.Intent.Delivery, "aside"} {
		number := index + 2
		want = append(want, model.CommentMentionIdempotencyKey(f.Intent.PostID, f.Intent.Target, f.Intent.Delivery, number))
		if attempt := retry(mode, number); attempt.State != model.DeliveryStateSent || attempt.Duplicate {
			t.Errorf("the Retry in %s = %+v, want it sent and no repeat", mode, attempt)
		}
	}
	f.Finish()
	if attempt := retry(f.Intent.Delivery, 4); attempt.State != model.DeliveryStateFailed || core.DerefForTest(attempt.Error) != conversations.ErrStaleFixFindingForTest.Error() {
		t.Errorf("the Retry after the fix = %+v, want it refused as stale", attempt)
	}
	var keys []string
	for _, send := range listened.Since(0) {
		if send.Path == "/v1/messages/send" {
			keys = append(keys, send.IdempotencyKey)
		}
	}
	if !slices.Equal(keys, want) {
		t.Errorf("the listener took sends under %q, want %q", keys, want)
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
		{fix: ended, state: model.DeliveryStateFailed, failure: conversations.ErrStaleFixFindingForTest.Error()},
		{fix: checkedPastTheBound, state: model.DeliveryStateFailed, failure: fmt.Sprintf(conversations.IntentPastBoundFormatForTest, 72)},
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
					core.WriteJSON(w, http.StatusOK, apitest.ReadAsBeforeLiveRow(apitest.TourRecipient, "fixer", []string{"steer", "aside", "btw"}))
				default:
					core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "no live session " + apitest.TourRecipient, "state": dispatchenvoy.StateGone})
				}
			}))
			t.Cleanup(listener.Close)
			publisher := conversations.NewAgentPublishRecorder()
			(*api.ServerDepsForTest(f.Served)).Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))
			(*api.ServerDepsForTest(f.Served)).AgentPublisher = publisher
			bound := model.IntentSendWindow
			if row.gone {
				testserver.ExpireFindingTakeover(t, f.TaskSettlementFixture, f.Intent.ID)
				bound = model.IntentMaxRetryAge
			}
			switch row.fix {
			case ended:
				f.Finish()
				fallthrough
			case held:
				testserver.RelaySeededIntents(t, f.Served, f.Database, f.Intent.PostID)
			case checkedPastTheBound:
				f.RelayCheckedPast(t, bound)
			}

			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, slices.Repeat([]string{f.Intent.DedupeID}, row.sends)) {
				t.Errorf("the listener took the sends %q, want %d of %q", sent, row.sends, f.Intent.DedupeID)
			}
			if published := publisher.Published(); len(published) != row.published {
				t.Errorf("the queue took %+v, want %d", published, row.published)
			}
			attempt := attemptOfPost(t, f.Database, listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: f.Intent.PostID}, 1)
			if attempt.state != row.state || !strings.HasPrefix(attempt.failure, row.failure) || (row.failure == "") != (attempt.failure == "") {
				t.Errorf("the finding's attempt reads %s with the reason %q, want %s with %q", attempt.state, attempt.failure, row.state, row.failure)
			}
		})
	}
}
