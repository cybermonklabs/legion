//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func reportSaved(t *testing.T, handler http.Handler, messageID string, attempt int, session string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.BearerRequest(t, handler, http.MethodPut, fmt.Sprintf("/api/v2/messages/%s/deliveries/%d/state", messageID, attempt), map[string]any{
		"state": "saved", "actor": map[string]any{"kind": "session", "id": session},
	})
}

func TestAMessageThatWaitedLongIsReportedSavedOnce(t *testing.T) {
	t.Parallel()
	for name, connectedOnly := range map[string]bool{"sent to any session": false, "sent to a connected session only": true} {
		t.Run(name, func(t *testing.T) {
			handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
			if _, err := database.Pool.Exec(t.Context(), `
				update comment_deliveries set created_at = now() - interval '10 minutes', connected_only = $2
				where comment_id = $1 and attempt = 1
			`, root.ID, model.ConnectedOnlyColumn(connectedOnly)); err != nil {
				t.Fatalf("age the attempt: %v", err)
			}
			if late := apitest.AcceptDelivery(t, handler, root.ID, 1, "s1"); apitest.ResponseCode(t, late) != "ACCEPT_STALE" {
				t.Fatalf("accept after ten minutes: status=%d body=%s, want ACCEPT_STALE", late.Code, late.Body.String())
			}

			first := reportSaved(t, handler, root.ID, 1, "s1")
			saved := apitest.DecodeBody[apitest.AcceptedAttempt](t, first)
			if first.Code != http.StatusOK || saved.AcceptedAt == nil || saved.AcceptedAs == nil || *saved.AcceptedAs != "user_turn" || saved.State != "sent" {
				t.Fatalf("saved: status=%d body=%s, want the sent attempt taken as the session's turn", first.Code, first.Body.String())
			}
			again := reportSaved(t, handler, root.ID, 1, "s1")
			if repeated := apitest.DecodeBody[apitest.AcceptedAttempt](t, again); again.Code != http.StatusOK || repeated.AcceptedAt == nil || !repeated.AcceptedAt.Equal(*saved.AcceptedAt) {
				t.Errorf("saved again: status=%d body=%s, want 200 with the first answer", again.Code, again.Body.String())
			}
			if events := apitest.AcceptedEvents(t, database, root.ID); len(events) != 1 {
				t.Errorf("comment.accepted events = %v, want one", events)
			}
			listed := apitest.DecodeBody[[]struct {
				Message struct {
					ID         string                    `json:"id"`
					Deliveries []apitest.AcceptedAttempt `json:"deliveries"`
				} `json:"message"`
			}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice"))
			if len(listed) != 1 || listed[0].Message.ID != root.ID || len(listed[0].Message.Deliveries) != 1 || listed[0].Message.Deliveries[0].AcceptedAs == nil {
				t.Errorf("the conversation's list reads %+v, want the message taken as the session's turn", listed)
			}
		})
	}
}

func TestASessionReportsADirectPostSavedAtTheCommentsRoute(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
	if _, err := database.Pool.Exec(t.Context(), `
		update comment_deliveries set created_at = now() - interval '10 minutes' where comment_id = $1 and attempt = 1
	`, root.ID); err != nil {
		t.Fatalf("age the attempt: %v", err)
	}
	report := func(state string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/comments/"+root.ID+"/deliveries/1/state", map[string]any{
			"state": state, "actor": map[string]any{"kind": "session", "id": "s1"},
		})
	}
	if late := report("accepted"); late.Code != http.StatusConflict || apitest.ResponseCode(t, late) != "ACCEPT_STALE" {
		t.Fatalf("accepted after ten minutes: status=%d body=%s, want ACCEPT_STALE", late.Code, late.Body.String())
	}
	first := report("saved")
	saved := apitest.DecodeBody[apitest.AcceptedAttempt](t, first)
	if first.Code != http.StatusOK || saved.AcceptedAt == nil || saved.AcceptedAs == nil || *saved.AcceptedAs != "user_turn" || saved.State != "sent" {
		t.Fatalf("saved: status=%d body=%s, want the sent attempt taken as the session's turn", first.Code, first.Body.String())
	}
	if again := report("saved"); again.Code != http.StatusConflict || apitest.ResponseCode(t, again) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Errorf("saved again: status=%d body=%s, want ACCEPT_ALREADY_ACCEPTED", again.Code, again.Body.String())
	}
	if events := apitest.AcceptedEvents(t, database, root.ID); len(events) != 1 {
		t.Errorf("comment.accepted events = %v, want one", events)
	}
}

func TestASessionReportsTheRetryOfAMessageSaved(t *testing.T) {
	t.Parallel()
	handler, _, root, _, _ := testserver.DirectConversationFrom(t, "alice")
	if retry := apitest.RetryDelivery(t, handler, root.ID, "steer", "alice"); retry.Code != http.StatusCreated {
		t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if older := reportSaved(t, handler, root.ID, 1, "s1"); older.Code != http.StatusConflict || apitest.ResponseCode(t, older) != "ACCEPT_SUPERSEDED" {
		t.Errorf("saved for the first attempt: status=%d body=%s, want ACCEPT_SUPERSEDED", older.Code, older.Body.String())
	}
	if newer := reportSaved(t, handler, root.ID, 2, "s1"); newer.Code != http.StatusOK {
		t.Errorf("saved for the retry: status=%d body=%s", newer.Code, newer.Body.String())
	}
}
