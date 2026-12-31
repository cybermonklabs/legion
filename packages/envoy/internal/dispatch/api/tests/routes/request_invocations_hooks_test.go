//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestInvocationSendCorrelationAndReceiptUseLogicalKeys(t *testing.T) {
	t.Parallel()
	t.Run("send correlation", func(t *testing.T) {
		listener, _ := apitest.NewBroadcastListener(t, apitest.AgentSessions)
		handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
		const path = "/api/v2/agents/s1/messages"
		const logical = "invocation-send"
		body := map[string]any{"body": "Correlate the invocation's direct send.", "delivery": "aside"}
		first := apitest.InvocationRequest(t, handler, http.MethodPost, path, body, "alice", "send-correlation", strings.Repeat("a", 64), `"`+logical+`"`)
		if first.Code != http.StatusCreated || first.Header().Get("Idempotency-Key") != `"`+logical+`"` {
			t.Fatalf("invocation send: %d %s echo=%q", first.Code, first.Body, first.Header().Get("Idempotency-Key"))
		}
		message := apitest.DecodeBody[model.Message](t, first)
		var public, physical string
		if err := database.Pool.QueryRow(t.Context(), `
			select c.send_request_key, s.physical_key
			from message_send_request_keys c
			join request_invocation_steps s on s.login = 'alice' and s.step_key = $2
			join request_invocations i on i.login = s.login and i.generation = s.generation
			where c.message_id = $1 and i.invocation_id = 'send-correlation'
		`, message.ID, logical).Scan(&public, &physical); err != nil {
			t.Fatalf("read the direct send's correlation and storage keys: %v", err)
		}
		if public != logical || !strings.HasPrefix(physical, "/") || !strings.HasSuffix(physical, "/"+logical) {
			t.Fatalf("stored public key=%q physical key=%q, want logical correlation separate from generation-scoped storage", public, physical)
		}
		for _, login := range []string{"alice", "bob"} {
			v1 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, login)
			v2 := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
			if v1.Code != http.StatusOK || v2.Code != http.StatusOK {
				t.Fatalf("%s's conversation reads: v1=%d %s v2=%d %s", login, v1.Code, v1.Body, v2.Code, v2.Body)
			}
			old := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, v1)
			current := apitest.DecodeBody[core.PageForTest[conversations.AgentMessageV2ForTest]](t, v2)
			if len(old) != 1 || len(current.Items) != 1 || old[0].Message.ID != message.ID || current.Items[0].ID != message.ID {
				t.Fatalf("%s's reads do not show the invocation send: v1=%s v2=%s", login, v1.Body, v2.Body)
			}
			for _, key := range []*string{old[0].Message.SendRequestKey, current.Items[0].SendRequestKey} {
				if login == "alice" && (key == nil || *key != logical) {
					t.Fatalf("author's conversation key=%v, want logical %q", key, logical)
				}
				if login != "alice" && key != nil {
					t.Fatalf("another person's conversation exposed key %q", *key)
				}
			}
			if strings.Contains(v1.Body.String(), physical) || strings.Contains(v2.Body.String(), physical) {
				t.Fatalf("a conversation exposed the physical invocation key: v1=%s v2=%s", v1.Body, v2.Body)
			}
		}
		again := apitest.InvocationRequest(t, handler, http.MethodPost, path, body, "alice", "send-correlation", strings.Repeat("a", 64), logical)
		if again.Code != http.StatusCreated || !apitest.Replayed(again) || apitest.DecodeBody[model.Message](t, again).ID != message.ID ||
			again.Header().Get("Idempotency-Key") != logical {
			t.Fatalf("invocation send replay: %d %s echo=%q", again.Code, again.Body, again.Header().Get("Idempotency-Key"))
		}
		if apitest.CountRows(t, database, `select count(*) from messages where target = 'session:s1'`) != 1 {
			t.Fatal("replaying the invocation send wrote another message")
		}
	})
	t.Run("first-handling receipt", func(t *testing.T) {
		const key = "receipt-step"
		const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		var messageID, envelope string
		var readAt time.Time
		reads := 0
		seam := testserver.AcceptReceiptSeam{
			AgentPublisher: api.NewAgentPublishRecorder(),
			Read: func(_ context.Context, session, message string, attempt int, gotKey, gotToken string) (time.Time, string, error) {
				reads++
				if session != "s1" || message != messageID || attempt != 1 || gotKey != key || gotToken != token {
					t.Errorf("receipt lookup got session=%q message=%q attempt=%d key=%q token=%q, want the exact logical first-handling identity", session, message, attempt, gotKey, gotToken)
				}
				return readAt, envelope, nil
			},
		}
		handler, database, root, _, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{AgentPublisher: seam})
		messageID = root.ID
		if err := database.Pool.QueryRow(t.Context(), `
			update message_deliveries set created_at = now() - interval '61 seconds'
			where message_id = $1 and attempt = 1 returning now(), envelope_id
		`, messageID).Scan(&readAt, &envelope); err != nil {
			t.Fatalf("age the pinned Send for its first-handling proof: %v", err)
		}
		send := func() *httptest.ResponseRecorder {
			request := apitest.JsonRequest(t, http.MethodPut, "/api/v2/messages/"+messageID+"/deliveries/1/state",
				map[string]any{"state": "accepted", "actor": map[string]string{"kind": "session", "id": "s1"}, "first_handling": token}, nil)
			request.Header.Set("Authorization", "Bearer agent-token")
			request.Header.Set("Idempotency-Key", `"`+key+`"`)
			request.Header.Set("Dispatch-Invocation-Id", "accept-receipt")
			request.Header.Set("Dispatch-Invocation-Digest", strings.Repeat("b", 64))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		if first := send(); first.Code != http.StatusOK || reads != 1 {
			t.Fatalf("invocation receipt acceptance: %d %s with %d proof reads, want 200 and one logical-key lookup", first.Code, first.Body, reads)
		}
		if again := send(); again.Code != http.StatusOK || !apitest.Replayed(again) || reads != 1 {
			t.Fatalf("invocation receipt replay: %d %s with %d proof reads, want 200 replay without another lookup", again.Code, again.Body, reads)
		}
	})
}
