package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestReadinessRunAppLookupsHaveABoundAndKeepEveryCause: the CI writer records failing runs of 25
// required checks with no App id, and GitHub's rollup shows none of them, so the read of #7 asks
// GitHub for the App of each run, and GitHub names none. One sweep asks for at most 20 of them
// (windowReadinessRunAppReads), and the unread cause of #7's head checks counts all 25 runs whose
// App stays unread, the 5 it did not ask for among them. Fails when the read asks for every run,
// or when the cause names only the last lookup that failed.
func TestReadinessRunAppLookupsHaveABoundAndKeepEveryCause(t *testing.T) {
	t.Parallel()
	const checks, lookups = 25, 20
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	var asked atomic.Int64
	fake.app.handle("GET /repos/acme/widgets/check-runs/{id}", func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		answerReadinessCheckRun(t, w, 0)
	})
	names := make([]string, checks)
	contexts := make([]any, checks)
	runs := make([]cistore.CheckRunRef, checks)
	for i := range checks {
		names[i] = fmt.Sprintf("check-%02d", i+1)
		contexts[i] = map[string]any{"context": names[i]}
		runs[i] = cistore.CheckRunRef{Name: names[i], ID: uint64(1000 + i), Conclusion: "failure"}
	}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "required_status_checks", "ruleset_id": 71,
		"parameters": map[string]any{"required_status_checks": contexts}}}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(cistore.Summary{Kind: "checks", Repo: "acme/widgets", Number: "7", SHA: "head-7", CheckRuns: runs,
		Generation: 1, Failed: cistore.StatusGroup{Count: checks, Checks: names}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, string(payload)); err != nil {
		t.Fatalf("record the %d runs with no App: %v", checks, err)
	}
	before := asked.Load()
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("the read beside %d runs with no App ended with %v, want it incomplete", checks, err)
	}
	if got := asked.Load() - before; got == 0 || got > lookups {
		t.Errorf("one sweep asked GitHub for the App of %d runs, want 1 to %d", got, lookups)
	}
	var cause string
	for _, line := range logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread")) {
		if line["repo"] != "acme/widgets" || line["number"] != float64(7) {
			continue
		}
		unread, _ := line["unread"].(map[string]any)
		head, _ := unread["github_readiness_head_checks"].(map[string]any)
		cause, _ = head["cause"].(string)
	}
	if want := fmt.Sprintf("%d readiness head check runs", checks); !strings.Contains(cause, want) {
		t.Errorf("the unread cause of #7's head checks is %q, want it to count the %s", cause, want)
	}
}
