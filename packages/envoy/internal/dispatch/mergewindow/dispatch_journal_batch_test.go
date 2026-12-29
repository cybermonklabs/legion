package mergewindow_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestDispatchJournalDrainsBacklogWithoutLosingSources(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'acme/widgets')`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by) values
		('ACME-1', 'ACME', 1, 'Claim', 'a', '{}'), ('ACME-2', 'ACME', 2, 'Wrong broad attribution', 'b', '{}')`)
	exec(`insert into merge_window_repositories (repo, default_branch, base_sha, read_at, required_checks)
		values ('Acme/Widgets', 'main', 'base', now(), '{}')`)
	exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at, issue_key)
		values ('Acme/Widgets', 7, 'head-7', 'branch-7', 'main', 'open', now(), 'ACME-2'),
		('Acme/Widgets', 8, 'head-8', 'branch-8', 'main', 'open', now(), 'ACME-2')`)
	exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
		values ('Acme/Widgets', 7, 'head-7', 'ACME-1', true)`)
	exec(`insert into merge_window_dispatch_changes (issue, repo, number, kind, source_id, changed_at)
		select 'ACME-1', null, null, 'result', 'result-' || least(g, 1200), now() from generate_series(1, 1201) g
		union all select null, 'acme/widgets', 8, 'issue_link', 'direct', now()
		union all select null, 'acme/widgets', 9, 'issue_link', 'closed-or-absent', now()`)
	const drain = `select merge_window_journal_claimed_dispatch_changes(array['ACME/widgets'])`
	pending := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from merge_window_dispatch_changes`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if got := pending(); got != 1203 {
		t.Fatalf("seeded %d pending changes, want 1203", got)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, drain); err != nil {
		t.Fatal(err)
	}
	var concurrentSource string
	if err := pool.QueryRow(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('ACME-1', 1, 'result.recorded', '{}', '{}', false) returning id::text`).Scan(&concurrentSource); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var written int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_events`).Scan(&written); err != nil || written != 0 {
		t.Fatalf("rolled-back batch left %d journal rows: %v", written, err)
	}
	if got := pending(); got != 1204 {
		t.Fatalf("rollback or the concurrent event trigger lost a change: pending=%d, want 1204", got)
	}
	left := 1204
	for pass := 1; left > 0 && pass <= 10; pass++ {
		exec(drain)
		got := pending()
		if got >= left || left-got > 1000 {
			t.Fatalf("pass %d drained %d of %d pending changes, want forward progress of at most 1000", pass, left-got, left)
		}
		if pass == 1 {
			var oldest, direct bool
			if err := pool.QueryRow(ctx, `select
				exists(select from merge_window_events where source_id = 'result-1'),
				exists(select from merge_window_events where source_id = 'direct')`).Scan(&oldest, &direct); err != nil || !oldest || direct {
				t.Fatalf("first batch: oldest written=%t, later direct change written=%t: %v", oldest, direct, err)
			}
		}
		left = got
	}
	if left != 0 {
		t.Fatalf("repeated passes left %d pending changes", left)
	}
	var result, missing, duplicate, direct, concurrent, other int
	if err := pool.QueryRow(ctx, `select
		count(*) filter (where kind = 'result' and number = 7 and head = 'head-7' and source_id like 'result-%'),
		(select count(*) from generate_series(1, 1200) g where not exists (
			select from merge_window_events where source_id = 'result-' || g and number = 7 and head = 'head-7')),
		count(*) filter (where source_id = 'result-1200'),
		count(*) filter (where kind = 'issue_link' and source_id = 'direct' and number = 8 and head = 'head-8'),
		count(*) filter (where kind = 'result' and source_id = $1 and number = 7 and head = 'head-7'),
		count(*) filter (where kind = 'result' and number <> 7 or source_id = 'closed-or-absent')
		from merge_window_events where repo = 'Acme/Widgets' and source = 'dispatch'`, concurrentSource).
		Scan(&result, &missing, &duplicate, &direct, &concurrent, &other); err != nil {
		t.Fatal(err)
	}
	if result != 1200 || missing != 0 || duplicate != 1 || direct != 1 || concurrent != 1 || other != 0 {
		t.Fatalf("journal: results=%d missing=%d duplicate=%d direct=%d concurrent=%d wrong or absent heads=%d", result, missing, duplicate, direct, concurrent, other)
	}
	exec(`insert into merge_window_dispatch_changes (issue, kind, source_id, changed_at) values ('ACME-2', 'rank', 'legacy', now())`)
	exec(`select merge_window_journal_dispatch_changes()`)
	var legacy int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_events where source_id = 'legacy' and number in (7, 8)`).Scan(&legacy); err != nil || legacy != 2 || pending() != 0 {
		t.Fatalf("legacy journal attributed %d of 2 heads: %v", legacy, err)
	}
	exec(`insert into merge_window_dispatch_changes (issue, kind, source_id, changed_at)
		select 'ACME-2', 'rank', 'no-claim-' || g, now() from generate_series(1, 1200) g`)
	listener, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, `listen `+mergewindow.MergeWindowChannel); err != nil {
		t.Fatal(err)
	}
	exec(drain)
	exec(`select pg_notify('dispatch_merge_window', 'marker')`)
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	got, err := listener.Conn().WaitForNotification(waitCtx)
	if err != nil || got.Payload != "" {
		t.Fatalf("a full batch with no journal entries did not wake the next pass before the marker: %v, %v", got, err)
	}
	var unexpected int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_events where source_id like 'no-claim-%'`).Scan(&unexpected); err != nil || unexpected != 0 {
		t.Fatalf("wake control produced %d journal rows for unclaimed changes: %v", unexpected, err)
	}
}
