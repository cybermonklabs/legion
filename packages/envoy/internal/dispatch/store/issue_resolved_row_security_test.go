package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARequestWriteKeepsTheIssueResolvedRowsOfAParentItDoesNotSee (20261205103150): a write of the
// request role stores the issue_resolved rows the walks up each chain give as the owner, whatever
// its viewer sees, since issue_resolved_recompute and the two functions of the deferred triggers on
// issues and issue_components that call it run as their owner; and while a project is private,
// issue_resolved's policy (class FP) passes the request role no row.
//
// PRIV-1, of the private PRIV, has priority 1. PUB-2, of the public PUB, is its child with no
// priority of its own, and PRIV-2, of PRIV, is PUB-2's child, each written on the system pool,
// whose triggers store priority 1 from PRIV-1 for both. carol (seesPublic) sees PUB and not PRIV.
// As the request role under her viewer she writes PUB-3 under PUB-2 and moves PUB-1 under PUB-2,
// in one transaction, and commits it, which runs the triggers: then the system pool holds priority
// 1 from PRIV-1 for PUB-1 and PUB-3. In a second transaction she sets PUB-2's priority to 3 and
// commits: then the system pool holds priority 3 of its own for PUB-2, and priority 3 from PUB-2
// for PUB-1, PUB-3 and the hidden PRIV-2, whose climb her write changed. Reading issue_resolved on
// the request pool while PRIV is private, carol reads no row of it.
//
// Negative control: with the three functions made security invoker in 20261205103150, the climbs
// from PUB-3 and from PUB-1 read issues under carol's row security, which hides PRIV-1, so each
// stores no priority; and the recompute's walk down from PUB-2 does not reach PRIV-2, whose row
// keeps priority 1 from PRIV-1.
func TestARequestWriteKeepsTheIssueResolvedRowsOfAParentItDoesNotSee(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openMigratedTestStore(t, latestVersion)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := system.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", strings.Join(strings.Fields(sql), " "), err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('carol@example.com', 'full')`)
	made := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	seedRequestPoolProject(t, ctx, system, "PUB", model.ProjectPublic, "1", made)
	seedRequestPoolProject(t, ctx, system, "PRIV", model.ProjectPrivate, "2", made)
	exec(`update issues set priority = 1 where key = 'PRIV-1'`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PUB-2', 'PUB', 2, 'A child of PRIV-1', 'm', '{"kind":"user","id":"alice@example.com"}', 'PRIV-1')`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PRIV-2', 'PRIV', 2, 'A hidden child of PUB-2', 'm', '{"kind":"user","id":"alice@example.com"}', 'PUB-2')`)

	// resolved reads the rows of issue_resolved through pool under ctx, one text a row: the issue's
	// key, then its priority and the issue that priority comes from, "-" for a null.
	resolved := func(ctx context.Context, pool *Pool) []string {
		t.Helper()
		return collectKeys(t)(pool.Query(ctx, `
			select issue_key || ' ' || coalesce(priority::text, '-') || ' ' || coalesce(priority_source, '-')
			from issue_resolved order by issue_key`))
	}
	if stored, want := resolved(ctx, system.Pool), []string{"PRIV-1 1 -", "PRIV-2 1 PRIV-1", "PUB-1 - -", "PUB-2 1 PRIV-1"}; !slices.Equal(stored, want) {
		t.Fatalf("after the system pool's writes issue_resolved holds %v, want %v", stored, want)
	}

	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open the request pool beside the system pool: %v", err)
	}
	t.Cleanup(request.Close)
	viewed := WithViewer(ctx, seesPublic)
	var hidden, parent int
	if err := request.QueryRow(viewed, `select (select count(*) from issues where key in ('PRIV-1', 'PRIV-2')),
		(select count(*) from issues where key = 'PUB-2')`).Scan(&hidden, &parent); err != nil {
		t.Fatalf("read PRIV-1, PRIV-2 and PUB-2 under carol's viewer: %v", err)
	}
	if hidden != 0 || parent != 1 {
		t.Fatalf("carol, who sees PUB alone, reads %d of PRIV-1 and PRIV-2 and PUB-2 %d times, want 0 and 1, so her writes prove nothing", hidden, parent)
	}

	write := func(what string, statements ...string) {
		t.Helper()
		tx, err := request.Begin(viewed)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			if tag, err := tx.Exec(viewed, statement); err != nil || tag.RowsAffected() != 1 {
				_ = tx.Rollback(viewed)
				t.Fatalf("carol's %s (%s): %v, %d rows, want 1", what, strings.Join(strings.Fields(statement), " "), err, tag.RowsAffected())
			}
		}
		if err := tx.Commit(viewed); err != nil {
			t.Fatalf("commit carol's %s, which runs the deferred triggers on issues: %v", what, err)
		}
	}
	write("write of PUB-3 under PUB-2 and move of PUB-1 under PUB-2",
		`insert into issues (key, project_key, number, title, rank, created_by, parent_key)
			values ('PUB-3', 'PUB', 3, 'A grandchild of PRIV-1', 'm', '{"kind":"user","id":"carol@example.com"}', 'PUB-2')`,
		`update issues set parent_key = 'PUB-2' where key = 'PUB-1'`)
	if stored, want := resolved(ctx, system.Pool), []string{"PRIV-1 1 -", "PRIV-2 1 PRIV-1", "PUB-1 1 PRIV-1", "PUB-2 1 PRIV-1", "PUB-3 1 PRIV-1"}; !slices.Equal(stored, want) {
		t.Errorf("after carol's write and move as the request role issue_resolved holds %v, want %v: PUB-3 and PUB-1 take priority 1 from PRIV-1 through PUB-2, which the recompute reads as its owner",
			stored, want)
	}

	write("priority of PUB-2", `update issues set priority = 3 where key = 'PUB-2'`)
	if stored, want := resolved(ctx, system.Pool), []string{"PRIV-1 1 -", "PRIV-2 3 PUB-2", "PUB-1 3 PUB-2", "PUB-2 3 -", "PUB-3 3 PUB-2"}; !slices.Equal(stored, want) {
		t.Errorf("after carol's priority of PUB-2 as the request role issue_resolved holds %v, want %v: PRIV-2, below PUB-2, takes PUB-2's priority, which the recompute's walk down reaches as its owner",
			stored, want)
	}

	if read := collectKeys(t)(request.Query(viewed, `select issue_key from issue_resolved order by issue_key`)); len(read) != 0 {
		t.Errorf("carol reads the rows of %v of issue_resolved as the request role while PRIV is private, want none: class FP passes the request role on the fast path alone",
			read)
	}
}

// TestARestrictedViewerReadsNoRowOfIssueResolved (20261205103150): while a project is private,
// issue_resolved's policy (class FP) passes the request role no row, so a viewer who does not see
// every project reads no row of it, not even a row of an issue it sees. The owner computes each row
// over every issue, so a row of a visible issue can hold a priority and its source
// (priority_source) from an issue above it in a project the viewer does not see, and a policy on
// the row's own issue would tell that viewer of the hidden issue.
//
// PRIV-1, of the private PRIV, has priority 1, and PUB-2, of the public PUB, is its child with no
// priority of its own. PUB-1, of PUB, has priority 2, and PUB-3, of PUB, is its child with no
// priority of its own. Each is written on the system pool, whose triggers store priority 1 from
// PRIV-1 for PUB-2, a source carol does not see, and priority 2 from PUB-1 for PUB-3, a source she
// sees. carol (seesPublic) sees PUB and not PRIV. Reading issue_resolved on the request pool, she
// reads no row of PUB-2, and none of PUB-1 or PUB-3.
//
// Negative control: with the policy of class I (dispatch_issue_visible of the row's issue), carol
// reads PUB-2's row, with priority 1 from PRIV-1, and the rows of PUB-1 and PUB-3.
func TestARestrictedViewerReadsNoRowOfIssueResolved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openMigratedTestStore(t, latestVersion)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := system.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", strings.Join(strings.Fields(sql), " "), err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('carol@example.com', 'full')`)
	made := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	seedRequestPoolProject(t, ctx, system, "PUB", model.ProjectPublic, "1", made)
	seedRequestPoolProject(t, ctx, system, "PRIV", model.ProjectPrivate, "2", made)
	exec(`update issues set priority = 1 where key = 'PRIV-1'`)
	exec(`update issues set priority = 2 where key = 'PUB-1'`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PUB-2', 'PUB', 2, 'A child of PRIV-1', 'm', '{"kind":"user","id":"alice@example.com"}', 'PRIV-1')`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PUB-3', 'PUB', 3, 'A child of PUB-1', 'm', '{"kind":"user","id":"alice@example.com"}', 'PUB-1')`)

	// resolved reads the rows of issue_resolved of keys through pool under ctx, one text a row: the
	// issue's key, then its priority and the issue that priority comes from, "-" for a null.
	resolved := func(ctx context.Context, pool *Pool, keys ...string) []string {
		t.Helper()
		return collectKeys(t)(pool.Query(ctx, `
			select issue_key || ' ' || coalesce(priority::text, '-') || ' ' || coalesce(priority_source, '-')
			from issue_resolved where issue_key = any($1) order by issue_key`, keys))
	}
	if stored, want := resolved(ctx, system.Pool, "PUB-1", "PUB-2", "PUB-3"), []string{"PUB-1 2 -", "PUB-2 1 PRIV-1", "PUB-3 2 PUB-1"}; !slices.Equal(stored, want) {
		t.Fatalf("after the system pool's writes issue_resolved holds %v, want %v", stored, want)
	}

	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open the request pool beside the system pool: %v", err)
	}
	t.Cleanup(request.Close)
	viewed := WithViewer(ctx, seesPublic)
	var hidden, seen int
	if err := request.QueryRow(viewed, `select (select count(*) from issues where key = 'PRIV-1'),
		(select count(*) from issues where key in ('PUB-1', 'PUB-2', 'PUB-3'))`).Scan(&hidden, &seen); err != nil {
		t.Fatalf("read PRIV-1, PUB-1, PUB-2 and PUB-3 under carol's viewer: %v", err)
	}
	if hidden != 0 || seen != 3 {
		t.Fatalf("carol, who sees PUB alone, reads PRIV-1 %d times and %d of PUB-1, PUB-2 and PUB-3, want 0 and 3, so her reads prove nothing", hidden, seen)
	}

	if read := resolved(viewed, request, "PUB-2"); len(read) != 0 {
		t.Errorf("carol reads %v of issue_resolved as the request role while PRIV is private, want no row: PUB-2's row names PRIV-1, of a project she does not see, as its priority's source",
			read)
	}
	if read := resolved(viewed, request, "PUB-1", "PUB-3"); len(read) != 0 {
		t.Errorf("carol reads %v of issue_resolved as the request role while PRIV is private, want no row: class FP passes the request role on the fast path alone, also the row of an issue she sees whose source she sees",
			read)
	}
}
