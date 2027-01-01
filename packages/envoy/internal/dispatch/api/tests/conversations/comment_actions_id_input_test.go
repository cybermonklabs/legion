//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestEveryCommentActionRouteRefusesAPathIDThatIsNoID(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, action := range []string{"resolve", "accept", "reject", "reopen"} {
		for _, id := range []string{"not-a-uuid", "0000000"} {
			target := "/api/v1/comments/" + id + "/" + action
			t.Run(action+" "+id+" from the shared token", func(t *testing.T) {
				response := apitest.SessionRequest(t, handler, http.MethodPost, target, map[string]any{"actor": apitest.SessionActor()})
				code, _ := testserver.RefusalOf(t, response)
				if response.Code != http.StatusBadRequest || code != "COMMENT_ID_INPUT" {
					t.Fatalf("POST %s: status=%d body=%s, want 400 COMMENT_ID_INPUT", target, response.Code, response.Body.String())
				}
			})
			t.Run(action+" "+id+" from a person", func(t *testing.T) {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]any{}, "alice")
				code, _ := testserver.RefusalOf(t, response)
				if response.Code != http.StatusBadRequest || code != "COMMENT_ID_INPUT" {
					t.Fatalf("POST %s as alice: status=%d body=%s, want 400 COMMENT_ID_INPUT", target, response.Code, response.Body.String())
				}
			})
		}
	}
}
