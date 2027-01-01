package mergewindow_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The pass asks Dispatch's git worker of the base first, and those questions may take half the
// worker's time at most: the peer questions that follow keep the rest, so the base's questions
// cannot spend the whole pass's time before a peer question is asked.
func TestTheBaseQuestionsLeaveThePeerQuestionsHalfTheWorkersTime(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	base := h.Origin.SHA("main")
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Issue("ACME-2", "ACME", 2, "M")
	for n, body := range []string{"one\n", "two\n"} {
		number := n + 1
		head := h.Commit(base, "a pull request edits s", map[string]string{"s.txt": body})
		h.Open(number, []string{"ACME-1", "ACME-2"}[n], head, []string{"b1", "b2"}[n], "main")
		h.Approve(number, head)
		h.Settle(number, head)
	}
	h.Reconcile()

	var mu sync.Mutex
	var deadlines []time.Time
	worker := h.GitStandIn(conflicts.NewHandler(t.TempDir(), h.Origin.URL(), 4))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/conflicts" {
			body, err := io.ReadAll(r.Body)
			var req conflicts.Request
			if err == nil && json.Unmarshal(body, &req) == nil {
				mu.Lock()
				deadlines = append(deadlines, req.Deadline)
				mu.Unlock()
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		worker.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())

	h.Pass()
	mu.Lock()
	defer mu.Unlock()
	distinct := slices.CompactFunc(slices.Clone(deadlines), time.Time.Equal)
	if len(distinct) != 2 || distinct[1].Sub(distinct[0]) != 150*time.Second {
		t.Fatalf("the worker was asked with deadlines %v; want the base's first, then the peers' 2m30s later", deadlines)
	}
}
