//go:build testhooks

package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// After ResetForTest, a pass over the same base and head SHAs sends the conflict worker a fresh
// request rather than answering from the pre-reset memo. Negative control: no reset, and the memo
// answers with zero worker requests.
func TestEvaluatorResetForTestAsksTheWorkerAgain(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	carryCalls, conflictCalls := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "forward-merges") {
			var req conflicts.ForwardMergeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			carryCalls++
			out := conflicts.ForwardMergeResponse{}
			for _, pair := range req.Pairs {
				out.Answers = append(out.Answers, conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true})
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		conflictCalls++
		out := conflicts.Response{}
		for _, q := range req.Questions {
			out.Answers = append(out.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		return window(
			pull(1, issueRank(2, "ACME", "A"), atHead(fmt.Sprintf("%040x", 1)), approvedEarlier),
			pull(2, issueRank(1, "ACME", "A"), atHead(fmt.Sprintf("%040x", 2))),
		), nil
	}

	h.Pass()
	if carryCalls != 1 || conflictCalls != 1 {
		t.Fatalf("initial pass sent carries=%d conflicts=%d, want 1 and 1", carryCalls, conflictCalls)
	}

	// Simulate the database reset emptying merge_window_passes so the next pass evaluates the
	// same base and head SHAs rather than skipping on its stored fingerprint.
	if _, err := h.Store.Pool.Exec(t.Context(), `delete from merge_window_passes`); err != nil {
		t.Fatalf("empty merge_window_passes: %v", err)
	}
	if err := h.Evaluator.ResetForTest(t.Context()); err != nil {
		t.Fatalf("ResetForTest: %v", err)
	}

	beforeCarry, beforeConflict := carryCalls, conflictCalls
	h.Pass()
	if carryCalls != beforeCarry+1 || conflictCalls != beforeConflict+1 {
		t.Fatalf("pass after ResetForTest sent carries %d -> %d, conflicts %d -> %d; want +1 each",
			beforeCarry, carryCalls, beforeConflict, conflictCalls)
	}
}
