//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestEveryCorrectionRouteRefusesAPathIDThatIsNoID(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for name, route := range map[string]struct {
		method string
		target string
		body   any
		code   string
	}{
		"edit a comment": {
			http.MethodPatch, "/api/v1/comments/not-a-uuid",
			map[string]any{"actor": apitest.SessionActor(), "body": "a corrected body"}, "COMMENT_ID_INPUT",
		},
		"delete a comment": {
			http.MethodDelete, "/api/v1/comments/not-a-uuid",
			map[string]any{"actor": apitest.SessionActor()}, "COMMENT_ID_INPUT",
		},
		"read a comment": {http.MethodGet, "/api/v1/comments/not-a-uuid", nil, "COMMENT_ID_INPUT"},
		"read a comment's history": {
			http.MethodGet, "/api/v1/comments/not-a-uuid/history", nil, "COMMENT_ID_INPUT",
		},
		"edit a message": {
			http.MethodPatch, "/api/v1/messages/not-a-uuid",
			map[string]any{"actor": apitest.SessionActor(), "body": "a corrected body"}, "MESSAGE_ID_INPUT",
		},
		"delete a message": {
			http.MethodDelete, "/api/v1/messages/not-a-uuid",
			map[string]any{"actor": apitest.SessionActor()}, "MESSAGE_ID_INPUT",
		},
		"read a message's history": {
			http.MethodGet, "/api/v1/messages/not-a-uuid/history", nil, "MESSAGE_ID_INPUT",
		},
	} {
		t.Run(name, func(t *testing.T) {
			response := apitest.SessionRequest(t, handler, route.method, route.target, route.body)
			code, _ := testserver.RefusalOf(t, response)
			if response.Code != http.StatusBadRequest || code != route.code {
				t.Fatalf("%s with a path id that is no id: status=%d body=%s, want 400 %s",
					name, response.Code, response.Body.String(), route.code)
			}
		})
	}
}
