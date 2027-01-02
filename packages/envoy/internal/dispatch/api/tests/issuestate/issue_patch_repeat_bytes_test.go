//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// A repeat of a write that closes an issue reads the close again, and still answers byte for byte as the first did.
func TestARepeatOfAWriteThatClosesAnIssueAnswersTheBytesOfTheFirst(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	for name, write := range map[string]struct {
		method, path string
		body         map[string]any
	}{
		"a status":                   {http.MethodPatch, "", map[string]any{"status": "done"}},
		"a state":                    {http.MethodPatch, "", map[string]any{"state": "done"}},
		"a state at its own address": {http.MethodPut, "/state", map[string]any{"state": "done"}},
	} {
		t.Run(name, func(t *testing.T) {
			issue, key := w.issue(t, issuePatchCase{}), uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				request := w.request(t, write.method, "/api/v2/issues/"+issue+write.path, write.body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return apitest.WantStatus(t, "the close of "+issue, w.sent(t, request), http.StatusOK)
			}
			first, again := send(), send()
			if apitest.DecodeBody[map[string]any](t, first)["close"] == nil {
				t.Fatalf("the first answer %s gives no close", first.Body)
			}
			if !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
				t.Errorf("the repeat answers %q (replayed %v), want the first answer %q", again.Body, apitest.Replayed(again), first.Body)
			}
		})
	}
}
