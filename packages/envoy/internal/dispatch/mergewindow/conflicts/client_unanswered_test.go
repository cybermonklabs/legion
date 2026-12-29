package conflicts_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func TestOnlyAComparisonWithoutAnAnswerIsUnanswered(t *testing.T) {
	t.Parallel()
	for _, call := range []struct {
		name       string
		unanswered bool
		serve      func(w http.ResponseWriter, leave func())
	}{
		{"the caller stopped waiting", true, func(_ http.ResponseWriter, leave func()) { leave() }},
		{"the connection closed", true, func(http.ResponseWriter, func()) { panic(http.ErrAbortHandler) }},
		{"the worker refused", false, func(w http.ResponseWriter, _ func()) { http.Error(w, "busy", http.StatusServiceUnavailable) }},
		{"the worker answered something else", false, func(w http.ResponseWriter, _ func()) { w.WriteHeader(http.StatusOK) }},
	} {
		t.Run(call.name, func(t *testing.T) {
			t.Parallel()
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call.serve(w, leave)
				if call.unanswered {
					<-r.Context().Done()
				}
			}))
			defer worker.Close()
			_, err := conflicts.NewClient(worker.URL, worker.Client()).ReviewComparison(ctx, conflicts.ReviewRequest{})
			if err == nil || errors.Is(err, conflicts.ErrUnanswered) != call.unanswered {
				t.Fatalf("the comparison ended with %v, want unanswered = %t", err, call.unanswered)
			}
		})
	}
}
