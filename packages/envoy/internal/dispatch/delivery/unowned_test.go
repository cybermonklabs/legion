package delivery

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func seedUnownedIssueProject(t *testing.T, ctx context.Context, pool *store.Pool, key string, issues []unownedSeed) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing`, key); err != nil {
		t.Fatalf("seed project %s: %v", key, err)
	}
	for _, issue := range issues {
		var parent *string
		if issue.parent != "" {
			parent = &issue.parent
		}
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, priority, route, claimed_by, claimed_at, parent_key, created_by, rank)
			values ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, case when $8::jsonb is null then null else now() end, $9, '{"kind":"system","id":"delivery-test"}', 'U')
		`, issue.key, key, issue.number, issue.title, issue.status, issue.priority, issue.route, issue.claimedBy, parent); err != nil {
			t.Fatalf("seed issue %s: %v", issue.key, err)
		}
	}
}

type unownedSeed struct {
	key       string
	number    int
	title     string
	status    string
	priority  *int
	route     *string
	claimedBy *string
	parent    string
}

func TestListUnownedP0(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	p0, p1 := 0, 1
	route := "role:dora"
	claim := `{"kind":"session","id":"01a1-test-session"}`
	seedUnownedIssueProject(t, ctx, pool, "ACME", []unownedSeed{
		{key: "ACME-103", number: 103, title: "Production deploy gate flakes", status: "triage", priority: &p0},
		{key: "ACME-104", number: 104, title: "claimed", status: "in_progress", priority: &p0, claimedBy: &claim},
		{key: "ACME-105", number: 105, title: "routed", status: "todo", priority: &p0, route: &route},
		{key: "ACME-106", number: 106, title: "closed", status: "done", priority: &p0},
		{key: "ACME-107", number: 107, title: "not a P0", status: "todo", priority: &p1},
		{key: "ACME-2", number: 2, title: "an earlier unowned P0", status: "backlog", priority: &p0},
	})
	seedUnownedIssueProject(t, ctx, pool, "ACMEB", []unownedSeed{
		{key: "ACMEB-1", number: 1, title: "another project's unowned P0", status: "todo", priority: &p0},
	})

	unowned, err := ListUnownedP0(ctx, pool, "", false)
	if err != nil {
		t.Fatalf("ListUnownedP0: %v", err)
	}
	want := []UnownedIssue{
		{Key: "ACME-2", Title: "an earlier unowned P0"},
		{Key: "ACME-103", Title: "Production deploy gate flakes"},
		{Key: "ACMEB-1", Title: "another project's unowned P0"},
	}
	if !slices.Equal(unowned, want) {
		t.Fatalf("ListUnownedP0 = %+v, want %+v (open, P0, neither claimed nor routed; project then number)", unowned, want)
	}

	acme, err := ListUnownedP0(ctx, pool, "ACME", false)
	if err != nil {
		t.Fatalf("ListUnownedP0 of ACME: %v", err)
	}
	if want := want[:2]; !slices.Equal(acme, want) {
		t.Fatalf("ListUnownedP0 of ACME = %+v, want %+v (its open P0 issues neither claimed nor routed, by number)", acme, want)
	}
	for project, want := range map[string]int{"ACME": 2, "ACMEB": 1} {
		if count, err := CountUnownedP0(ctx, pool, project, false); err != nil || count != want {
			t.Errorf("CountUnownedP0 of %s = %d, %v; want %d, the length of its list", project, count, err, want)
		}
	}

	seedUnownedIssueProject(t, ctx, pool, "ACME", []unownedSeed{
		{key: "ACME-110", number: 110, title: "under another project's P0", status: "todo", parent: "ACMEB-1"},
		{key: "ACME-120", number: 120, title: "one level under a P0", status: "todo", parent: "ACME-2"},
		{key: "ACME-121", number: 121, title: "two levels under a P0", status: "todo", parent: "ACME-120"},
		{key: "ACME-122", number: 122, title: "three levels under a P0", status: "in_progress", parent: "ACME-121"},
		{key: "ACME-130", number: 130, title: "its own P1 under a P0", status: "todo", priority: &p1, parent: "ACME-103"},
		{key: "ACME-131", number: 131, title: "under its parent's own P1", status: "todo", parent: "ACME-130"},
		{key: "ACME-140", number: 140, title: "under a closed P0", status: "todo", parent: "ACME-106"},
		{key: "ACME-150", number: 150, title: "inheriting, claimed", status: "in_progress", parent: "ACME-2", claimedBy: &claim},
		{key: "ACME-151", number: 151, title: "inheriting, routed", status: "todo", parent: "ACME-2", route: &route},
		{key: "ACME-160", number: 160, title: "inheriting, closed", status: "done", parent: "ACME-2"},
	})
	atCap, pastCap := seedChainPastTheCap(t, ctx, pool, "ACMEC")
	unowned, err = ListUnownedP0(ctx, pool, "", false)
	if err != nil {
		t.Fatalf("ListUnownedP0 with the inheriting issues: %v", err)
	}
	listed := map[string]bool{}
	for _, issue := range unowned {
		listed[issue.Key] = true
	}
	for _, row := range []struct {
		key     string
		unowned bool
		why     string
	}{
		{"ACME-110", true, "an open child with no priority under a P0 parent in another project"},
		{"ACME-120", true, "an open child with no priority under an unowned P0"},
		{"ACME-122", true, "an open issue three levels under a P0, none between with a priority"},
		{"ACME-130", false, "a child with its own P1 under a P0 parent"},
		{"ACME-131", false, "under a parent with its own P1 under a P0, so it takes P1, the nearest"},
		{"ACME-140", true, "an open child with no priority under a done P0 parent"},
		{"ACME-150", false, "a claimed child that takes P0"},
		{"ACME-151", false, "a routed child that takes P0"},
		{"ACME-160", false, "a done child that takes P0"},
		{atCap, true, "an open issue refs.IssueDepthCap links under its chain's one P0"},
		{pastCap, false, "an open issue one link past refs.IssueDepthCap under its chain's one P0"},
	} {
		if listed[row.key] != row.unowned {
			t.Errorf("ListUnownedP0 lists %s: %t, want %t (%s)", row.key, listed[row.key], row.unowned, row.why)
		}
	}
	var got []string
	for _, issue := range unowned {
		got = append(got, issue.Key)
	}
	wantKeys := []string{"ACME-2", "ACME-103", "ACME-110", "ACME-120", "ACME-121", "ACME-122", "ACME-140", "ACMEB-1", "ACMEC-1", atCap}
	if !slices.Equal(got, wantKeys) {
		t.Fatalf("ListUnownedP0 with the inheriting issues = %v, want %v (project then number)", got, wantKeys)
	}
	if climbed, err := ListUnownedP0(ctx, pool, "", true); err != nil || !slices.Equal(climbed, unowned) {
		t.Errorf("where nothing is hidden, a reader who may not see every issue gets %+v, %v; want the same list %+v", climbed, err, unowned)
	}
	acme, err = ListUnownedP0(ctx, pool, "ACME", false)
	if err != nil {
		t.Fatalf("ListUnownedP0 of ACME with the inheriting issues: %v", err)
	}
	got = got[:0]
	for _, issue := range acme {
		got = append(got, issue.Key)
	}
	if want := wantKeys[:7]; !slices.Equal(got, want) {
		t.Fatalf("ListUnownedP0 of ACME with the inheriting issues = %v, want %v (by number)", got, want)
	}
	for project, want := range map[string]int{"ACME": 7, "ACMEB": 1, "ACMEC": 2} {
		for _, hidesRows := range []bool{false, true} {
			if count, err := CountUnownedP0(ctx, pool, project, hidesRows); err != nil || count != want {
				t.Errorf("CountUnownedP0 of %s with the inheriting issues, hidesRows %t = %d, %v; want %d", project, hidesRows, count, err, want)
			}
		}
	}
	open, err := OpenP0Keys(ctx, pool)
	if err != nil {
		t.Fatalf("OpenP0Keys: %v", err)
	}
	for _, key := range []string{"ACME-150", "ACME-151"} {
		if _, p0 := open[key]; !p0 {
			t.Errorf("OpenP0Keys does not hold %s, an open child of the P0 ACME-2 with no priority of its own", key)
		}
	}
}

func TestAnUnownedIssueBelowAHiddenP0ParentIsListedAndCounted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	requests := storetest.Request(t, database).Pool
	p0, p1 := 0, 1
	route := "role:dora"
	seedUnownedIssueProject(t, ctx, pool, "HIDE", []unownedSeed{
		{key: "HIDE-1", number: 1, title: "the hidden P0", status: "todo", priority: &p0},
	})
	if _, err := pool.Exec(ctx, `update projects set visibility = 'private', owner = 'alice' where key = 'HIDE'`); err != nil {
		t.Fatalf("make HIDE private: %v", err)
	}
	seedUnownedIssueProject(t, ctx, pool, "ACME", []unownedSeed{
		{key: "ACME-1", number: 1, title: "one level below", status: "todo", parent: "HIDE-1"},
		{key: "ACME-2", number: 2, title: "two levels below", status: "todo", parent: "ACME-1"},
		{key: "ACME-3", number: 3, title: "its own P1 below", status: "todo", priority: &p1, parent: "HIDE-1"},
		{key: "ACME-4", number: 4, title: "routed below", status: "todo", route: &route, parent: "HIDE-1"},
		{key: "ACME-5", number: 5, title: "a P0 of its own", status: "todo", priority: &p0},
	})
	own := UnownedIssue{Key: "ACME-5", Title: "a P0 of its own"}
	visible := []UnownedIssue{{Key: "ACME-1", Title: "one level below"}, {Key: "ACME-2", Title: "two levels below"}, own}
	for _, reader := range []struct {
		name          string
		viewer        store.Viewer
		want, descent []UnownedIssue
	}{
		{"a full member outside the private project", store.Viewer{Person: "reader@example.com", Sees: []string{"ACME"}, Open: true},
			visible, []UnownedIssue{own}},
		{"a member limited to the child's project", store.Viewer{Person: "limited@example.com", Sees: []string{"ACME"}},
			visible, []UnownedIssue{own}},
		{"a member of the private project", store.Viewer{Person: "member@example.com", Sees: []string{"ACME", "HIDE"}, Open: true},
			append(slices.Clone(visible), UnownedIssue{Key: "HIDE-1", Title: "the hidden P0"}),
			append(slices.Clone(visible), UnownedIssue{Key: "HIDE-1", Title: "the hidden P0"})},
	} {
		t.Run(reader.name, func(t *testing.T) {
			as := store.WithViewer(ctx, reader.viewer)
			if listed, err := ListUnownedP0(as, requests, "", true); err != nil || !slices.Equal(listed, reader.want) {
				t.Errorf("the unowned P0 issues = %+v, %v; want %+v", listed, err, reader.want)
			}
			if listed, err := ListUnownedP0(as, requests, "ACME", true); err != nil || !slices.Equal(listed, visible) {
				t.Errorf("the unowned P0 issues of ACME = %+v, %v; want %+v", listed, err, visible)
			}
			if count, err := CountUnownedP0(as, requests, "ACME", true); err != nil || count != len(visible) {
				t.Errorf("the count of ACME = %d, %v; want %d", count, err, len(visible))
			}
			if listed, err := ListUnownedP0(as, requests, "", false); err != nil || !slices.Equal(listed, reader.descent) {
				t.Errorf("control: the descent from the P0 issues that the reader sees = %+v, %v; want %+v", listed, err, reader.descent)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheUnownedP0ReadsReadTheirPartialIndex(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	p0 := 0
	seedP0PlanProject(t, ctx, pool, "PINDEX", []unownedSeed{
		{key: "PINDEX-1", number: 1, title: "unowned", status: "todo", priority: &p0},
		{key: "PINDEX-2", number: 2, title: "under the unowned P0", status: "todo", parent: "PINDEX-1"},
		{key: "PINDEX-3", number: 3, title: "done", status: "done", priority: &p0},
		{key: "PINDEX-4", number: 4, title: "under the done P0", status: "todo", parent: "PINDEX-3"},
	})

	for _, read := range []struct {
		name      string
		statement string
		arguments []any
	}{
		{"every project's", unownedP0Query, nil},
		{"one project's", projectUnownedP0Query, []any{"PINDEX"}},
		{"one project's count", projectUnownedP0CountQuery, []any{"PINDEX"}},
	} {
		t.Run(read.name, func(t *testing.T) {
			plan, raw := explaintest.AnalyzedPlan(t, ctx, pool, read.statement, read.arguments...)
			indexScanOf(t, plan, raw, "issues_open_p0")
			indexScanOf(t, plan, raw, "issues_done_p0")
			requireDescentThroughParentKey(t, plan, raw)
		})
	}
}

func requireDescentThroughParentKey(t *testing.T, plan json.RawMessage, raw string) {
	t.Helper()
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Index == "issues_parent_key" {
			return
		}
	}
	t.Fatalf("the plan reads through no issues_parent_key; want the descent to the issues that take a P0 from above through it:\n%s", raw)
}

func seedP0PlanProject(t *testing.T, ctx context.Context, pool *store.Pool, project string, head []unownedSeed) {
	t.Helper()
	p2 := 2
	seeds := head
	for number := len(head) + 1; number <= 200; number++ {
		seeds = append(seeds, unownedSeed{key: project + "-" + strconv.Itoa(number), number: number, title: "not a P0", status: "todo", priority: &p2})
	}
	seedUnownedIssueProject(t, ctx, pool, project, seeds)
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze issues`); err != nil {
		t.Fatalf("analyze issues: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheOpenP0KeysReadReadsTheOpenP0Index(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	p0 := 0
	seedP0PlanProject(t, ctx, pool, "POPEN", []unownedSeed{
		{key: "POPEN-1", number: 1, title: "open", status: "todo", priority: &p0},
		{key: "POPEN-2", number: 2, title: "open and claimed", status: "in_progress", priority: &p0, claimedBy: new(`{"kind":"session","id":"ses_claimer"}`)},
		{key: "POPEN-3", number: 3, title: "done", status: "done", priority: &p0},
		{key: "POPEN-4", number: 4, title: "done under an open P0", status: "done", parent: "POPEN-1"},
	})
	keys, err := OpenP0Keys(ctx, pool)
	if err != nil {
		t.Fatalf("OpenP0Keys: %v", err)
	}
	if want := map[string]struct{}{"POPEN-1": {}, "POPEN-2": {}}; !maps.Equal(keys, want) {
		t.Fatalf("OpenP0Keys answers %v, want %v: the open P0 issues alone", slices.Sorted(maps.Keys(keys)), slices.Sorted(maps.Keys(want)))
	}
	plan, raw := explaintest.AnalyzedPlan(t, ctx, pool, openP0KeysQuery)
	indexScanOf(t, plan, raw, "issues_open_p0")
	indexScanOf(t, plan, raw, "issues_done_p0")
	requireDescentThroughParentKey(t, plan, raw)
	t.Logf("the open P0 keys read plans as:\n%s", raw)
}
