package delivery

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type issueSeed struct {
	key      string
	priority *int
	status   string
	parent   string
}

func seedIssues(t *testing.T, ctx context.Context, pool *store.Pool, project string, issues []issueSeed) {
	t.Helper()
	if _, err := pool.Exec(ctx, `delete from issues where project_key = $1`, project); err != nil {
		t.Fatalf("clear %s issues: %v", project, err)
	}
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	for number, issue := range issues {
		status := issue.status
		if status == "" {
			status = "todo"
		}
		var parent *string
		if issue.parent != "" {
			parent = &issue.parent
		}
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, priority, parent_key, created_by, rank)
			values ($1, $2, $3, $1, $4, $5, $6, '{"kind":"system","id":"delivery-test"}', 'U')
		`, issue.key, project, number+1, status, issue.priority, parent); err != nil {
			t.Fatalf("seed issue %s: %v", issue.key, err)
		}
	}
}

func setParent(t *testing.T, ctx context.Context, pool *store.Pool, key, parent string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update issues set parent_key = $2 where key = $1`, key, parent); err != nil {
		t.Fatalf("set %s's parent to %s: %v", key, parent, err)
	}
}

func keysOf(set map[string]struct{}) []string { return slices.Sorted(maps.Keys(set)) }

// IssueAncestors walks every key's parent chain to its root: a three-deep chain returns each
// ancestor, keys that share a chain return it once, and a root or an unknown key adds nothing.
func TestIssueAncestorsReturnsEveryAncestor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedIssues(t, ctx, pool, "LIVEA", []issueSeed{
		{key: "LIVEA-1"},
		{key: "LIVEA-2", parent: "LIVEA-1"},
		{key: "LIVEA-3", parent: "LIVEA-2"},
		{key: "LIVEA-4", parent: "LIVEA-3"},
		{key: "LIVEA-5"},
		{key: "LIVEA-6", parent: "LIVEA-5"},
	})

	for _, tc := range []struct {
		keys []string
		want []string
	}{
		{keys: []string{"LIVEA-4"}, want: []string{"LIVEA-1", "LIVEA-2", "LIVEA-3"}},
		{keys: []string{"LIVEA-4", "LIVEA-3"}, want: []string{"LIVEA-1", "LIVEA-2", "LIVEA-3"}},
		{keys: []string{"LIVEA-4", "LIVEA-6"}, want: []string{"LIVEA-1", "LIVEA-2", "LIVEA-3", "LIVEA-5"}},
		{keys: []string{"LIVEA-2"}, want: []string{"LIVEA-1"}},
		{keys: []string{"LIVEA-1", "LIVEA-5"}, want: nil},
		{keys: []string{"LIVEA-404"}, want: nil},
		{keys: nil, want: nil},
	} {
		ancestors, err := IssueAncestors(ctx, pool, tc.keys, 32)
		if err != nil {
			t.Fatalf("IssueAncestors(%v): %v", tc.keys, err)
		}
		if ancestors == nil {
			t.Fatalf("IssueAncestors(%v) returned a nil set", tc.keys)
		}
		if got := keysOf(ancestors); !slices.Equal(got, tc.want) {
			t.Fatalf("IssueAncestors(%v) = %v, want %v", tc.keys, got, tc.want)
		}
	}
}

func TestIssueAncestorsStopsAtTheDepthCap(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedIssues(t, ctx, pool, "LIVEC", []issueSeed{
		{key: "LIVEC-0"},
		{key: "LIVEC-1", parent: "LIVEC-0"},
		{key: "LIVEC-2", parent: "LIVEC-1"},
		{key: "LIVEC-3", parent: "LIVEC-2"},
		{key: "LIVEC-4", parent: "LIVEC-3"},
		{key: "LIVEC-5", parent: "LIVEC-4"},
		{key: "LIVEC-6", parent: "LIVEC-5"},
	})
	capped, err := IssueAncestors(ctx, pool, []string{"LIVEC-6"}, 3)
	if err != nil {
		t.Fatalf("IssueAncestors past the cap: %v", err)
	}
	if got, want := keysOf(capped), []string{"LIVEC-3", "LIVEC-4", "LIVEC-5"}; !slices.Equal(got, want) {
		t.Fatalf("IssueAncestors(LIVEC-6, maxDepth 3) = %v, want %v", got, want)
	}

	seedIssues(t, ctx, pool, "LIVED", []issueSeed{
		{key: "LIVED-1"},
		{key: "LIVED-2", parent: "LIVED-1"},
		{key: "LIVED-3", parent: "LIVED-2"},
	})
	setParent(t, ctx, pool, "LIVED-1", "LIVED-3")
	bounded := testwait.Context(t)
	for _, maxDepth := range []int{1, 2, 32} {
		ancestors, err := IssueAncestors(bounded, pool, []string{"LIVED-2"}, maxDepth)
		if err != nil {
			t.Fatalf("IssueAncestors over a cycle, maxDepth %d: %v", maxDepth, err)
		}
		want := map[int][]string{1: {"LIVED-1"}, 2: {"LIVED-1", "LIVED-3"}, 32: {"LIVED-1", "LIVED-2", "LIVED-3"}}[maxDepth]
		if got := keysOf(ancestors); !slices.Equal(got, want) {
			t.Fatalf("IssueAncestors(LIVED-2) over a cycle, maxDepth %d = %v, want %v", maxDepth, got, want)
		}
	}
}

func TestIssueAncestorsStopsAtTheProjectEdge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedIssues(t, ctx, pool, "ALPHA", []issueSeed{
		{key: "ALPHA-1"},
		{key: "ALPHA-2"},
		{key: "ALPHA-5", parent: "ALPHA-1"},
	})
	seedIssues(t, ctx, pool, "BETA", []issueSeed{
		{key: "BETA-1", parent: "ALPHA-1"},
		{key: "BETA-2", parent: "BETA-1"},
		{key: "BETA-4"},
		{key: "BETA-3", parent: "ALPHA-2"},
	})
	setParent(t, ctx, pool, "ALPHA-2", "BETA-4")

	for _, tc := range []struct {
		keys []string
		want []string
	}{
		{keys: []string{"BETA-1"}, want: nil},
		{keys: []string{"BETA-3"}, want: nil},
		{keys: []string{"ALPHA-2"}, want: nil},
		{keys: []string{"BETA-2"}, want: []string{"BETA-1"}},
		{keys: []string{"ALPHA-5"}, want: []string{"ALPHA-1"}},
		{keys: []string{"BETA-2", "ALPHA-5"}, want: []string{"ALPHA-1", "BETA-1"}},
	} {
		ancestors, err := IssueAncestors(ctx, pool, tc.keys, 32)
		if err != nil {
			t.Fatalf("IssueAncestors(%v): %v", tc.keys, err)
		}
		if got := keysOf(ancestors); !slices.Equal(got, tc.want) {
			t.Errorf("IssueAncestors(%v) = %v, want %v", tc.keys, got, tc.want)
		}
	}
}
