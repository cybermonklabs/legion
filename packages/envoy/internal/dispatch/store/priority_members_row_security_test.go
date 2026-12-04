package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARequestWriteKeepsThePriorityMembershipOfAnAncestorItDoesNotSee (20261203101735): a write
// of the request role keeps the stored priority membership that an ancestor issue its viewer does
// not see gives, since priority_members_recompute, which the write's deferred triggers on issues
// call at its commit, reads every issue and every tuple as its owner; and the writer reads back,
// through priority_members' policy (class I), the rows of the issues it sees and none of the
// hidden ancestor's.
//
// PRIV-1, of the private PRIV, advances the priority X, and PUB-2, of the public PUB, is its child,
// each written on the system pool, whose triggers store (X, PRIV-1) own and (X, PUB-2) inherited.
// carol (seesPublic) sees PUB and not PRIV. As the request role under her viewer, she writes PUB-3
// under PUB-2 and moves PUB-1 under PUB-2, in one transaction, and commits it, which runs the
// triggers. Then the system pool holds (X, PUB-1) and (X, PUB-3), each inherited and not own,
// beside (X, PRIV-1) own and (X, PUB-2); and carol, reading priority_members on the request pool,
// reads X's rows of PUB-1, PUB-2 and PUB-3, and none of PRIV-1, which the system pool holds.
//
// Negative control: with priority_members_recompute made security invoker in 20261203101735, its
// climb from PUB-3 and from PUB-1 reads issues and priority_tuples under carol's row security, so
// its seeds hold no tuple of PRIV-1, and neither PUB-3 nor PUB-1 gets a row.
func TestARequestWriteKeepsThePriorityMembershipOfAnAncestorItDoesNotSee(t *testing.T) {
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
	const priority = "prio-hidden-ancestor"
	exec(`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', 'PRIV-1', 'advances', 'priority', $1, now(), '{"kind":"user","id":"alice@example.com"}', 0, true)`, priority)
	exec(`insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PUB-2', 'PUB', 2, 'A child of PRIV-1', 'm', '{"kind":"user","id":"alice@example.com"}', 'PRIV-1')`)

	// members reads X's rows of priority_members through pool under ctx, one text a row: the
	// issue's key, then own and inherited where each holds.
	members := func(ctx context.Context, pool *Pool) []string {
		t.Helper()
		return collectKeys(t)(pool.Query(ctx, `
			select issue_key || case when own then ' own' else '' end || case when inherited then ' inherited' else '' end
			from priority_members where priority_id = $1 order by issue_key`, priority))
	}
	if stored, want := members(ctx, system.Pool), []string{"PRIV-1 own", "PUB-2 inherited"}; !slices.Equal(stored, want) {
		t.Fatalf("after the system pool's writes priority_members holds %v of %s, want %v", stored, priority, want)
	}

	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open the request pool beside the system pool: %v", err)
	}
	t.Cleanup(request.Close)
	viewed := WithViewer(ctx, seesPublic)
	var hiddenIssue, hiddenTuple, parent int
	if err := request.QueryRow(viewed, `select (select count(*) from issues where key = 'PRIV-1'),
		(select count(*) from priority_tuples where from_id = 'PRIV-1'), (select count(*) from issues where key = 'PUB-2')`).Scan(&hiddenIssue, &hiddenTuple, &parent); err != nil {
		t.Fatalf("read PRIV-1, its tuple and PUB-2 under carol's viewer: %v", err)
	}
	if hiddenIssue != 0 || hiddenTuple != 0 || parent != 1 {
		t.Fatalf("carol, who sees PUB alone, reads PRIV-1 %d times, its advances tuple %d times and PUB-2 %d times, want 0, 0 and 1, so her write proves nothing",
			hiddenIssue, hiddenTuple, parent)
	}

	tx, err := request.Begin(viewed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(viewed, `insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PUB-3', 'PUB', 3, 'A grandchild of PRIV-1', 'm', '{"kind":"user","id":"carol@example.com"}', 'PUB-2')`); err != nil {
		t.Fatalf("carol's write of PUB-3 under PUB-2: %v", err)
	}
	if tag, err := tx.Exec(viewed, `update issues set parent_key = 'PUB-2' where key = 'PUB-1'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("carol's move of PUB-1 under PUB-2: %v, %d rows, want 1", err, tag.RowsAffected())
	}
	if err := tx.Commit(viewed); err != nil {
		t.Fatalf("commit carol's writes, which runs the deferred triggers on issues: %v", err)
	}

	if stored, want := members(ctx, system.Pool), []string{"PRIV-1 own", "PUB-1 inherited", "PUB-2 inherited", "PUB-3 inherited"}; !slices.Equal(stored, want) {
		t.Errorf("after carol's writes as the request role priority_members holds %v of %s, want %v: PUB-3 and PUB-1 inherit %s from PRIV-1 through PUB-2, which the recompute reads as its owner",
			stored, priority, want, priority)
	}
	if read, want := members(viewed, request), []string{"PUB-1 inherited", "PUB-2 inherited", "PUB-3 inherited"}; !slices.Equal(read, want) {
		t.Errorf("carol reads %v of %s's rows of priority_members as the request role, want %v: the rows of the issues she sees, and none of PRIV-1, whose project she does not see",
			read, priority, want)
	}
}
