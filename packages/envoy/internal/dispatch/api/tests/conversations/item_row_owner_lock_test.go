//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func sessionReplyWrite(
	t *testing.T,
	answered func(t *testing.T, answer *httptest.ResponseRecorder, fixture testserver.ItemRowFixture, messageID string),
	meanwhile func(t *testing.T, holder pgx.Tx, fixture testserver.ItemRowFixture, messageID string),
) apitest.LockedItemWrite {
	t.Helper()
	listener := apitest.ItemRowSessionListener(t, "btw")
	fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{EnvoyURL: listener.URL}, "Session reply", "A spec.\n")
	message := apitest.CreateIssueMessage(t, fixture.Handler, fixture.IssueKey, map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	testserver.RelaySeededIntents(t, fixture.Served, fixture.Database, message.ID)
	if state := testserver.AwaitAttemptSettled(t, fixture.Database, message.ID, "", 1); state != "sent" {
		t.Fatalf("the message this row is answered settled %s, want one attempt sent to the listener's session", state)
	}
	write := fixture.RouteWrite(t, "the reply message it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
				"actor":   map[string]any{"kind": "session", "id": "s1"},
				"attempt": 1,
				"body":    "The reply the held lock delays.",
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) { answered(t, answer, fixture, message.ID) })
	if meanwhile != nil {
		write.Meanwhile = func(t *testing.T, holder pgx.Tx) { meanwhile(t, holder, fixture, message.ID) }
	}
	return write
}
