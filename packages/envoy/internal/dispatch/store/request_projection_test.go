package store

import (
	"context"
	"slices"
	"testing"
)

func TestRequestWritesResolveHiddenAncestorsAndDescendants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	execFixture(t, ctx, system, "seed hidden inheritance", `update issues set parent_key = null, priority = 1, repo = 'example/hidden' where key = 'PRIV-1'; insert into issues (key, project_key, number, title, parent_key, created_by, rank) values ('PRIV-2', 'PRIV', 2, 'Hidden descendant', 'PUB-1', '{"kind":"user","id":"alice"}', '00000003')`)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewer := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	if _, err := request.Exec(viewer, `update issues set parent_key = 'PRIV-1' where key = 'PUB-1'`); err != nil {
		t.Fatal(err)
	}
	var keys []string
	if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(issue_key order by issue_key), '{}') from issue_resolved where priority = 1 and priority_source = 'PRIV-1'`).Scan(&keys); err != nil || !slices.Equal(keys, []string{"PRIV-2", "PUB-1"}) {
		t.Fatalf("inherited projection keys=%v: %v", keys, err)
	}
	if _, err := request.Exec(viewer, `update issues set priority = 2, repo = 'example/visible' where key = 'PUB-1'`); err != nil {
		t.Fatal(err)
	}
	var priority int
	var source string
	if err := system.Pool.QueryRow(ctx, `select priority, priority_source from issue_resolved where issue_key = 'PRIV-2'`).Scan(&priority, &source); err != nil || priority != 2 || source != "PUB-1" {
		t.Fatalf("hidden descendant priority=%d source=%s: %v", priority, source, err)
	}
	policyIssueKeys(t, viewer, request, []string{"PUB-1"})
}

func TestRequestPriorityWritesKeepHiddenMemberships(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	execFixture(t, ctx, system, "seed inherited priority", `update issues set parent_key = null where key = 'PRIV-1'; update issues set parent_key = 'PRIV-1' where key = 'PUB-1'; insert into issues (key, project_key, number, title, parent_key, created_by, rank) values ('PRIV-2', 'PRIV', 2, 'Hidden descendant', 'PUB-1', '{"kind":"user","id":"alice"}', '00000003'); insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('issue', 'PRIV-1', 'advances', 'priority', 'inherited', now(), '{"kind":"user","id":"alice"}', 0, true)`)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewer := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	for _, asserted := range []bool{true, false} {
		if _, err := request.Exec(viewer, `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('issue', 'PUB-1', 'advances', 'priority', 'written', now(), '{"kind":"user","id":"alice"}', 0, $1)`, asserted); err != nil {
			t.Fatal(err)
		}
		var keys []string
		if err := system.Pool.QueryRow(ctx, `select coalesce(array_agg(issue_key order by issue_key), '{}') from priority_members where priority_id = 'written'`).Scan(&keys); err != nil {
			t.Fatal(err)
		}
		var want []string
		if asserted {
			want = []string{"PRIV-2", "PUB-1"}
		}
		if !slices.Equal(keys, want) {
			t.Fatalf("priority assertion=%t keys=%v want=%v", asserted, keys, want)
		}
	}
}

func requireProjectionKeys(t *testing.T, ctx context.Context, q Queryer, statement string, want []string) {
	t.Helper()
	var got []string
	if err := q.QueryRow(ctx, statement).Scan(&got); err != nil {
		t.Fatalf("read projection keys: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("projection keys = %v, want %v", got, want)
	}
}
