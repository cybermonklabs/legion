package conflicts_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

func TestOnlyAComparisonWithoutAnAnswerIsUnanswered(t *testing.T) {
	t.Parallel()
	for _, call := range []struct {
		name       string
		unanswered bool
		serve      func(w http.ResponseWriter, r *http.Request, leave func())
	}{
		{"the caller stopped waiting", true, func(_ http.ResponseWriter, r *http.Request, leave func()) {
			leave()
			<-r.Context().Done()
		}},
		{"the connection closed", true, func(http.ResponseWriter, *http.Request, func()) { panic(http.ErrAbortHandler) }},
		{"the worker refused", false, func(w http.ResponseWriter, _ *http.Request, _ func()) {
			http.Error(w, "busy", http.StatusServiceUnavailable)
		}},
		{"the worker answered something else", false, func(w http.ResponseWriter, _ *http.Request, _ func()) {
			w.WriteHeader(http.StatusOK)
		}},
	} {
		t.Run(call.name, func(t *testing.T) {
			t.Parallel()
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
				}
				call.serve(w, r, leave)
			}))
			defer worker.Close()
			_, err := conflicts.NewClient(worker.URL, worker.Client()).ReviewComparison(ctx, conflicts.ReviewRequest{})
			if err == nil || errors.Is(err, conflicts.ErrUnanswered) != call.unanswered {
				t.Fatalf("the comparison ended with %v, want unanswered = %t", err, call.unanswered)
			}
		})
	}
}
