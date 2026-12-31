//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnAttemptNumberAboveTheColumnsRangeIsNotFoundNotAFault(t *testing.T) {
	t.Parallel()
	handler, _, root, _, _ := testserver.DirectConversationFrom(t, "alice")

	for _, attempt := range []int{2147483648, 3000000000, 2147483647} {
		response := apitest.AcceptDelivery(t, handler, root.ID, attempt, "s1")
		if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "MESSAGE_NOT_FOUND" {
			t.Errorf("accept of attempt %d: status=%d body=%s, want 404 MESSAGE_NOT_FOUND", attempt, response.Code, response.Body.String())
		}
	}
}

func TestAnAttemptNumberAboveTheColumnsRangeIsNotFoundNotAFaultUnderV2(t *testing.T) {
	t.Parallel()
	handler, _, root, _, _ := testserver.DirectConversationFrom(t, "alice")

	for _, attempt := range []int{2147483648, 3000000000, 2147483647} {
		path := fmt.Sprintf("/api/v2/messages/%s/deliveries/%d/state", root.ID, attempt)
		response := apitest.BearerRequest(t, handler, http.MethodPut, path, map[string]any{
			"state": "accepted", "actor": map[string]any{"kind": "session", "id": "s1"},
		})
		if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "DELIVERY_NOT_FOUND" {
			t.Errorf("PUT %s: status=%d body=%s, want 404 DELIVERY_NOT_FOUND", path, response.Code, response.Body.String())
		}
	}
}
