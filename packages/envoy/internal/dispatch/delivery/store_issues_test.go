package delivery

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// issueSeed is one issue a test writes directly: the reads below look only at priority, status
// and parent_key.
type issueSeed struct {
	key      string
	priority *int
	status   string
	parent   string
}

// seedIssues replaces project's issues with issues, in order, each parent written before its child.
// A test may seed one project twice. One delete statement clears its issues, so a parent chain or
// a cycle the earlier seed wrote is removed whole.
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

// seedChainPastTheCap writes project as one parent chain: its root, project-1, at its own P0, and
// each issue n one link below project-(n-1), the links set with setParent once every issue is
// written. None but the root has a priority of its own, and every issue between the root and the
// last two is done, so a read that keeps open issues answers the last two alone: atCap,
// refs.IssueDepthCap links below the root, which takes the root's P0, and pastCap, one link
// further, which takes none.
func seedChainPastTheCap(t *testing.T, ctx context.Context, pool *store.Pool, project string) (atCap, pastCap string) {
	t.Helper()
	p0 := 0
	key := func(n int) string { return project + "-" + strconv.Itoa(n) }
	last := refs.IssueDepthCap + 2
	seeds := []issueSeed{{key: key(1), priority: &p0}}
	for n := 2; n <= last; n++ {
		status := "done"
		if n >= last-1 {
			status = "todo"
		}
		seeds = append(seeds, issueSeed{key: key(n), status: status})
	}
	seedIssues(t, ctx, pool, project, seeds)
	for n := 2; n <= last; n++ {
		setParent(t, ctx, pool, key(n), key(n-1))
	}
	return key(last - 1), key(last)
}

func keysOf(set map[string]struct{}) []string { return slices.Sorted(maps.Keys(set)) }

// OpenP0Keys is every open P0 across every project: an issue in any status but done whose own
// priority is 0, or which, with none of its own, takes P0 from the nearest issue above it that has
// one (dispatch://INFRA-5793/spec#b-j-inherit), at any status of that issue, in any project,
// within refs.IssueDepthCap links, claimed or routed alike; and no P1, no issue that resolves to
// no priority, and no done issue.
func TestOpenP0KeysListsOpenP0sOnly(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	p0, p1 := 0, 1
	seedIssues(t, ctx, pool, "LIVEP", []issueSeed{
		{key: "LIVEP-1", priority: &p0, status: "todo"},
		{key: "LIVEP-2", priority: &p0, status: "done"},
		{key: "LIVEP-3", priority: &p1, status: "todo"},
		{key: "LIVEP-4", priority: &p0, status: "in_progress"},
		{key: "LIVEP-5", status: "todo"},
		{key: "LIVEP-6", priority: &p0, status: "backlog"},
		{key: "LIVEP-7", priority: &p1, status: "done"},
	})
	seedIssues(t, ctx, pool, "LIVEQ", []issueSeed{{key: "LIVEQ-1", priority: &p0, status: "triage"}})
	seedIssues(t, ctx, pool, "LIVEI", []issueSeed{
		{key: "LIVEI-1", priority: &p0},
		{key: "LIVEI-2", parent: "LIVEI-1"},
		{key: "LIVEI-3", parent: "LIVEI-2"},
		{key: "LIVEI-4", parent: "LIVEI-3", status: "in_progress"},
		{key: "LIVEI-5", priority: &p1, parent: "LIVEI-1"},
		{key: "LIVEI-6", parent: "LIVEI-5"},
		{key: "LIVEI-7", priority: &p0, status: "done"},
		{key: "LIVEI-8", parent: "LIVEI-7"},
		{key: "LIVEI-9", parent: "LIVEI-7", status: "done"},
	})
	seedIssues(t, ctx, pool, "LIVEJ", []issueSeed{{key: "LIVEJ-1", parent: "LIVEI-1"}})
	claim, route := `{"kind":"session","id":"ses_claimer"}`, "role:dora"
	seedUnownedIssueProject(t, ctx, pool, "LIVER", []unownedSeed{
		{key: "LIVER-1", number: 1, title: "a P0", status: "todo", priority: &p0},
		{key: "LIVER-2", number: 2, title: "claimed under it", status: "in_progress", parent: "LIVER-1", claimedBy: &claim},
		{key: "LIVER-3", number: 3, title: "routed under it", status: "todo", parent: "LIVER-1", route: &route},
	})
	atCap, pastCap := seedChainPastTheCap(t, ctx, pool, "LIVEK")

	open, err := OpenP0Keys(ctx, pool)
	if err != nil {
		t.Fatalf("OpenP0Keys: %v", err)
	}
	var ours []string
	for _, key := range keysOf(open) {
		if strings.HasPrefix(key, "LIVEP-") || strings.HasPrefix(key, "LIVEQ-") {
			ours = append(ours, key)
		}
	}
	if want := []string{"LIVEP-1", "LIVEP-4", "LIVEP-6", "LIVEQ-1"}; !slices.Equal(ours, want) {
		t.Fatalf("OpenP0Keys over the seeded projects = %v, want %v", ours, want)
	}
	for _, row := range []struct {
		key string
		p0  bool
		why string
	}{
		{"LIVEJ-1", true, "an open child with no priority under a P0 parent in another project"},
		{"LIVEI-2", true, "an open child with no priority under an open P0"},
		{"LIVEI-4", true, "an open issue three levels under a P0, none between with a priority"},
		{"LIVEI-5", false, "a child with its own P1 under a P0 parent"},
		{"LIVEI-6", false, "under a parent with its own P1 under a P0, so it takes P1, the nearest"},
		{"LIVEI-8", true, "an open child with no priority under a done P0 parent"},
		{"LIVEI-9", false, "a done child that takes P0"},
		{"LIVER-2", true, "a claimed child that takes P0"},
		{"LIVER-3", true, "a routed child that takes P0"},
		{atCap, true, "an open issue refs.IssueDepthCap links under its chain's one P0"},
		{pastCap, false, "an open issue one link past refs.IssueDepthCap under its chain's one P0"},
	} {
		if _, held := open[row.key]; held != row.p0 {
			t.Errorf("OpenP0Keys holds %s: %t, want %t (%s)", row.key, held, row.p0, row.why)
		}
	}
	seedIssues(t, ctx, pool, "LIVEP", []issueSeed{{key: "LIVEP-1", priority: &p0, status: "done"}})
	seedIssues(t, ctx, pool, "LIVEQ", nil)
	open, err = OpenP0Keys(ctx, pool)
	if err != nil {
		t.Fatalf("OpenP0Keys again: %v", err)
	}
	for key := range open {
		if strings.HasPrefix(key, "LIVEP-") || strings.HasPrefix(key, "LIVEQ-") {
			t.Fatalf("OpenP0Keys lists %s, which is done or gone", key)
		}
	}
	if open == nil {
		t.Fatal("OpenP0Keys returned a nil set")
	}
}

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

// The walk stops at maxDepth links up: a chain longer than the cap returns the ancestors within
// it, and a cycle, which the API refuses to write but a raced reparent could commit, ends at the
// cap too. In a cycle a key is its own ancestor, so it is in the answer.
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
	// The walk runs on testwait.Context(t), so one that did not stop at its cap would go round the
	// cycle until testwait's margin before the test binary's deadline and fail here by name, while
	// one that is merely slow on a loaded machine still answers.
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

// IssueAncestors answers the issues whose component choice a key can inherit, and a key inherits
// only from ancestors of its own project: the walk ends at the first ancestor of another project
// as at a root. BETA-1 under ALPHA-1 has none, BETA-3 under ALPHA-2 under BETA-4 has none, and
// ALPHA-2 under BETA-4 has none, while BETA-2 under BETA-1 has BETA-1 and ALPHA-5 under ALPHA-1
// has ALPHA-1. Keys of two projects read together each keep to their own.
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
