package delivery

import (
	"encoding/json"
	"testing"
)

func readinessTestPull(mergeable, parent string) map[string]any {
	p := windowTestPull(7, "main")
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	p["reviewDecision"], p["mergeable"] = "APPROVED", mergeable
	p["potentialMergeCommit"] = map[string]any{
		"oid": "test-merge", "parents": map[string]any{"nodes": []any{map[string]any{"oid": parent}, map[string]any{"oid": "head-7"}}},
		"statusCheckRollup": nil,
	}
	return p
}

// Read through the actual reconciliation transaction. On a baseline image the row exists but
// the independent GitHub observation does not; a baseline column must not satisfy the test.
func readGitHubReadinessTest(t *testing.T, r *WindowReconcile) map[string]any {
	t.Helper()
	var raw []byte
	if err := r.pool.QueryRow(t.Context(), `select to_jsonb(f)->'github_readiness' from pull_request_window_facts f
		where repo = 'acme/widgets' and number = 7`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &got) != nil || got == nil {
		t.Fatalf("reconcile did not record a GitHub readiness observation: %s", raw)
	}
	return got
}

func TestGitHubReadinessRepair(t *testing.T) {
	for _, tc := range []struct {
		name, mergeable, parent, conflict string
	}{
		{"scope", "MERGEABLE", "base", "MERGEABLE"},
		{"explicit_unknown", "UNKNOWN", "base", "UNKNOWN"},
		{"stale_base", "MERGEABLE", "previous-base", "UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			fake.pulls = []map[string]any{readinessTestPull(tc.mergeable, tc.parent)}
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := readGitHubReadinessTest(t, r)
			if got["head"] != "head-7" || got["base_ref"] != "main" || got["base"] != "base" ||
				got["review"] != "APPROVED" || got["conflict"] != tc.conflict {
				t.Fatalf("wrong observation at head-7 and main@base: %v", got)
			}
			if got["rules"] == nil {
				t.Fatalf("the already-read rules for main were not attached: %v", got)
			}
		})
	}
}
