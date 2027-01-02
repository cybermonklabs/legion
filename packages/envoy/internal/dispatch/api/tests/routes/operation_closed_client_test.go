//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestAnOperationsErrorAfterItsClientClosedIsAFaultOnlyUnderAKey: a write that fails because its
// client closed the request writes no error line, and the request's line reads 499. Under a key,
// whose answer is kept whoever waits for it, the same error is a fault like any other. A typed
// handler's returned error and a handler's own call of routing.WriteError are logged the same.
func TestAnOperationsErrorAfterItsClientClosedIsAFaultOnlyUnderAKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	logs := &logtest.Buffer{}
	deps := rig.Deps()
	deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	hooks := routing.Hooks{Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil }}
	closed := fmt.Errorf("read the store: %w", context.Canceled)
	var closeClient context.CancelFunc
	typed := routing.Bind(testserver.PaintOperation(nil), func(context.Context, *testserver.PaintInput) (*testserver.PaintOutput, error) {
		closeClient()
		return nil, closed
	}, hooks)
	written := routing.BindHandler(routing.Generated(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
		operation.Huma.Path = "/projects/{key}/varnishes"
	})), func(w http.ResponseWriter, r *http.Request) {
		closeClient()
		routing.WriteError(w, r, closed)
	}, hooks).AtServedAddress()
	server := served(t, deps, typed, written)
	for _, sent := range []struct {
		why, key string
		faults   int
		status   float64
	}{
		{"without a key", "", 0, accesslog.StatusClientClosed},
		{"with a key", "closed", 1, http.StatusInternalServerError},
	} {
		for _, noun := range []string{"paints", "varnishes"} {
			var ctx context.Context
			ctx, closeClient = context.WithCancel(t.Context())
			request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/"+noun, testserver.Paint{Colour: "red"}).WithContext(ctx)
			if sent.key != "" {
				request.Header.Set("Idempotency-Key", sent.key+"-"+noun)
			}
			before := logs.Len()
			server.ServeHTTP(httptest.NewRecorder(), request)
			closeClient()
			faults := 0
			var status any
			for _, line := range logtest.JSONLines(t, logs.String()[before:]) {
				switch line["msg"] {
				case "dispatch: API handler failed":
					faults++
				case accesslog.Message:
					status = line["status"]
				}
			}
			if faults != sent.faults || status != sent.status {
				t.Errorf("sent %s, the write of %s logged %d faults and the request's line reads %v, want %d and %v", sent.why, noun, faults, status, sent.faults, sent.status)
			}
		}
	}
}
