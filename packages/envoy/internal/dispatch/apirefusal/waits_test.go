package apirefusal_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

func answerWith(t *testing.T, err error, done func(ctx context.Context)) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	response, wrote := httptest.NewRecorder(), false
	accesslog.HandlerOn("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done(r.Context())
		wrote = apirefusal.WriteWaitRefusal(w, r, refusalform.V1, err)
	}), nil, slog.New(slog.DiscardHandler), nil).ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/r", nil))
	return response, wrote
}

func TestARefusedWaitSaysWhetherAnythingOfItsRequestRan(t *testing.T) {
	t.Parallel()
	nothing := func(context.Context) {}
	first, later := fmt.Errorf("read the store: %w", &connwait.RefusedError{}), fmt.Errorf("read the store: %w", &connwait.RefusedError{Later: true})
	for name, row := range map[string]struct {
		err    error
		done   func(context.Context)
		status int
		code   string
	}{
		"a first wait": {first, nothing, http.StatusTooManyRequests, "OVERLOADED"},
		"a later wait": {later, nothing, http.StatusServiceUnavailable, "DATABASE_BUSY"},
		"a first wait beside a read that connected": {first, func(ctx context.Context) { accesslog.TimingOf(ctx).NoteStart() }, http.StatusServiceUnavailable, "DATABASE_BUSY"},
		"a first wait after a shared read that connected": {first, func(ctx context.Context) {
			signIn := &connwait.Shared{}
			_, leave := signIn.Join(ctx)
			defer leave()
			signIn.Begin(connwait.DefaultBounds)
			signIn.End()
		}, http.StatusTooManyRequests, "OVERLOADED"},
		"a first wait after a call outside": {first, accesslog.NoteOutsideCall, http.StatusServiceUnavailable, "DATABASE_BUSY"},
		"a limit of the server's own":       {fmt.Errorf("undo: %w", apirefusal.ErrDatabaseSlow), nothing, http.StatusServiceUnavailable, "DATABASE_BUSY"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response, wrote := answerWith(t, row.err, row.done)
			var refusal struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(response.Body.Bytes(), &refusal)
			if !wrote || response.Code != row.status || refusal.Code != row.code || !apirefusal.IsWaitRefusal(refusal.Code) {
				t.Errorf("wrote=%t status=%d body=%s, want %d %s", wrote, response.Code, response.Body.String(), row.status, row.code)
			}
		})
	}
	if response, wrote := answerWith(t, errors.New("the row is gone"), nothing); wrote || response.Body.Len() != 0 {
		t.Errorf("another error was answered as a refused wait: %s", response.Body.String())
	}
}

func TestTheRefusedAreToldToComeBackOverThreeSeconds(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	for range 200 {
		response, _ := answerWith(t, &connwait.RefusedError{}, func(context.Context) {})
		seen[response.Header().Get("Retry-After")]++
	}
	if values := slices.Sorted(maps.Keys(seen)); !slices.Equal(values, []string{"1", "2", "3"}) {
		t.Errorf("200 refusals named the Retry-After values %v, want 1, 2 and 3", seen)
	}
}
