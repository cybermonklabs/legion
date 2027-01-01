package mergewindow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A push of the default branch while Dispatch's git worker answers for the main a pass loaded
// overtakes the pass: the worker's answers hold for a main that is gone, so the pass records no
// decision, hands the bot no evaluation and publishes no verdict, and the next pass judges the new
// main. Here the new main conflicts with #1, which merges clean with the old one.
func TestAPassOvertakenByAPushOfMainDecidesNothing(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	base := h.Origin.SHA("main")
	head := h.Commit(base, "p edits p", map[string]string{"p.txt": "p\n"})
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Open(1, "ACME-1", head, "b1", "main")
	h.Approve(1, head)
	h.Settle(1, head)
	h.Reconcile()
	next := h.Commit(base, "a sibling's squash merge edits p", map[string]string{"p.txt": "main\n"})

	var mu sync.Mutex
	var judged []string
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, _ mergewindow.Evaluation) {
		mu.Lock()
		defer mu.Unlock()
		judged = append(judged, s.BaseSHA)
	}
	worker := h.GitStandIn(conflicts.NewHandler(t.TempDir(), h.Origin.URL(), 4))
	var pushed sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// main moves while the worker answers the pass's first question.
		pushed.Do(func() { h.PushMain(base, next) })
		worker.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())

	h.Pass()
	mu.Lock()
	overtaken := slices.Clone(judged)
	mu.Unlock()
	if len(overtaken) != 0 {
		t.Fatalf("the overtaken pass handed on evaluations of main %v; want none", overtaken)
	}
	if posted := slices.ContainsFunc(h.Posted(), func(p mergewindowtest.PostedCheckRun) bool { return p.Head == head }); posted {
		t.Fatalf("the overtaken pass published a verdict on #1: %+v", h.Posted())
	}
	var decided int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_decisions where repo = $1 and number = 1`,
		mergewindowtest.Repo).Scan(&decided); err != nil || decided != 0 {
		t.Fatalf("the overtaken pass recorded %d decisions of #1 (%v); want none", decided, err)
	}

	h.Reconcile()
	h.Pass()
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(judged, []string{next}) {
		t.Fatalf("the passes judged main %v; want only the new main %.12s", judged, next)
	}
	run, ok := h.GitHub.LatestCheckRun(head)
	if !ok || !strings.Contains(run.Summary, "git answers that #1 conflicts with main") {
		t.Fatalf("#1, which conflicts with the new main, got %+v (present %t); want the git conflict with main", run, ok)
	}
}
