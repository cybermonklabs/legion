//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func countedRequest[T any](t *testing.T, handler http.Handler, subject, path string, payload any) T {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode %s: %v", subject, err)
	}
	ctx := context.WithValue(context.Background(), apitest.CountedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", subject, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[T](t, response)
}
