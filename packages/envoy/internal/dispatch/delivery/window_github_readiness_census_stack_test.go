package delivery

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
)

// TestAStackErrorOfOnePullRequestLeavesTheReadinessCensusRunning answers the readiness census
// with a GraphQL error at the stack of #7, its first node. The error makes only #7's stack
// unread: the census reads on and stores #8's observation, and it ends incomplete for #7's
// stack instead of refused as a whole.
func TestAStackErrorOfOnePullRequestLeavesTheReadinessCensusRunning(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	eight := readinessTestPull("MERGEABLE", "base")
	maps.Copy(eight, windowTestPull(8, "main"))
	eight["potentialMergeCommit"] = map[string]any{
		"oid": "test-merge-8", "parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-8"}}},
		"statusCheckRollup": nil,
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base"), eight}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	readiness := func(number int) map[string]any {
		t.Helper()
		var raw []byte
		if err := r.pool.QueryRow(t.Context(), `select github_readiness from pull_request_window_facts
			where repo = 'acme/widgets' and number = $1`, number).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
		}
		return got
	}
	if got := readiness(8); got != nil {
		t.Fatalf("control: the pass stored a readiness observation of #8 before the census: %v", got)
	}
	fake.mu.Lock()
	fake.stackRefused = true
	fake.mu.Unlock()
	err := r.sweepGitHubReadiness(t.Context())
	if !errors.Is(err, errReadinessIncomplete) || !strings.Contains(err.Error(), "#7") ||
		!strings.Contains(err.Error(), "Resource not accessible by integration") {
		t.Fatalf("the census with an error at #7's stack answered %v; want it incomplete for #7's stack", err)
	}
	if got := readiness(8); got == nil || got["head"] != "head-8" || got["conflict"] != "MERGEABLE" || got["rules"] == nil {
		t.Fatalf("the census did not store the observation of #8 past the error at #7's stack: %v", got)
	}
}
