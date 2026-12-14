package graphcensus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The issue fields priority_members stores on each row (migrations 20261206010100 to
// 20261206010102, and the rank and creation time of 20261206095642 and 20261206095643): the
// triggers keep them in each write transaction, and the census names a row whose fields differ
// from its issue's.

// requireStoredFields stops the test unless issueKey has rows rows in priority_members and each
// stores the issue's values as the issue holds them now (PriorityMemberFields), so a census that
// reads no difference is not one over an issue with no row.
func requireStoredFields(t *testing.T, database *store.Store, issueKey string, rows int, stage string) {
	t.Helper()
	read, err := database.Pool.Query(context.Background(), `
		select m.priority_id,
		       m.project_key, m.status, m.closed_at, m.claimed, m.last_seq::bigint, m.last_event_at, m.last_event_at_seq, m.rank, m.created_at,
		       i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq::bigint, i.last_event_at, i.last_event_at_seq, i.rank, i.created_at
		from priority_members m
		join issues i on i.key = m.issue_key
		where m.issue_key = $1
		order by m.priority_id`, issueKey)
	if err != nil {
		t.Fatalf("%s: read the rows of %s: %v", stage, issueKey, err)
	}
	found, err := pgx.CollectRows(read, func(row pgx.CollectableRow) (PriorityMemberFieldsDifference, error) {
		var d PriorityMemberFieldsDifference
		targets := append([]any{&d.PriorityID}, d.Stored.scanTargets()...)
		err := row.Scan(append(targets, d.Issue.scanTargets()...)...)
		return d, err
	})
	if err != nil {
		t.Fatalf("%s: read the rows of %s: %v", stage, issueKey, err)
	}
	if len(found) != rows {
		t.Fatalf("%s: %s has %d rows in priority_members, want %d", stage, issueKey, len(found), rows)
	}
	for _, d := range found {
		if d.Stored.String() != d.Issue.String() {
			t.Fatalf("%s: the row (%s, %s) stores (%s), its issue holds (%s)", stage, d.PriorityID, issueKey, d.Stored, d.Issue)
		}
	}
}

// execIssues runs one write of issues on the pool, outside any transaction of the test's.
func execIssues(t *testing.T, database *store.Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// TestPriorityMembersKeepTheirIssueFieldsAfterEveryWriteKind proves that each row of
// priority_members stores its issue's project, status, close, claim, rank and creation time after
// every kind of write that moves one of them or the membership: a status move, a close, a reopen,
// a claim, a claim handed to another session, a release, a project move, a rank move
// (issues_priority_members_rank, 20261206095643), a rank and a status moved in one statement,
// several fields in one statement, a new issue under a priority, a parent move, a parent move and
// a status move in one transaction, and a priority tuple added and removed. After each, the census
// (CensusPriorityMembers) reads no difference, the fields each row stores included, and the moved
// issue has the rows the write leaves, each with its fields (requireStoredFields). A write of a
// field under REPEATABLE READ is refused at its commit with an error that names READ COMMITTED, as
// a parent move is. An event
// append's update of issues fires the pair's trigger: its rows take the append's pair at its
// commit, and under REPEATABLE READ the commit is refused, naming READ COMMITTED. An update that
// names no stored value fires no trigger.
//
// Negative control: 20261206010101 without its trigger leaves the status move's row with the
// status it had, and the census refuses it: `census: priority_members REFUSED (1 difference(s))`.
func TestPriorityMembersKeepTheirIssueFieldsAfterEveryWriteKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "FLD")
	seedPriorityProject(t, database, "FLDB")
	createPriorityNode(t, database, "fld-alpha")
	createPriorityNode(t, database, "fld-beta")

	root := insertPriorityIssue(t, database, "FLD", 1, nil)
	child := insertPriorityIssue(t, database, "FLD", 2, &root)
	other := insertPriorityIssue(t, database, "FLD", 3, nil)
	writeAdvance(t, database, root, "fld-alpha", true)
	writeAdvance(t, database, other, "fld-beta", true)
	requirePriorityMembersEqual(t, database, "after the asserts")
	requireStoredFields(t, database, child, 1, "after the asserts")

	for _, write := range []struct {
		what, sql string
	}{
		{"a status move", `update issues set status = 'in_progress' where key = $1`},
		{"a close", `update issues set status = 'done', closed_at = now() where key = $1`},
		{"a reopen", `update issues set status = 'todo', closed_at = null where key = $1`},
		{"a claim", `update issues set claimed_by = '{"kind":"user","id":"alice"}', claimed_at = now() where key = $1`},
		{"a claim handed to another session", `update issues set claimed_by = '{"kind":"user","id":"bob"}', claimed_at = now() where key = $1`},
		{"a release", `update issues set claimed_by = null, claimed_at = null where key = $1`},
		{"a project move", `update issues set project_key = 'FLDB', number = 902 where key = $1`},
		{"a rank move", `update issues set rank = '00000009' where key = $1`},
		{"a rank and a status moved in one statement", `update issues set rank = '0000000A', status = 'todo' where key = $1`},
		{"several fields in one statement", `update issues set status = 'testing', claimed_by = '{"kind":"user","id":"alice"}', claimed_at = now(), project_key = 'FLD', number = 2 where key = $1`},
	} {
		execIssues(t, database, write.what, write.sql, child)
		requirePriorityMembersEqual(t, database, "after "+write.what)
		requireStoredFields(t, database, child, 1, "after "+write.what)
	}

	// A new issue under a priority, in flight, claimed and closed at its insert.
	execIssues(t, database, "insert an issue under the child", `
		insert into issues (key, project_key, number, title, parent_key, status, claimed_by, claimed_at, closed_at, created_by, rank)
		values ('FLD-4', 'FLD', 4, 'New under the child', $1, 'needs_review', '{"kind":"user","id":"alice"}', now(), now(),
		        '{"kind":"user","id":"alice"}', '00000004')`, child)
	requirePriorityMembersEqual(t, database, "after a new issue under a priority")
	requireStoredFields(t, database, "FLD-4", 1, "after a new issue under a priority")

	// A parent move: the child and its own child move from root's tree, which advances fld-alpha,
	// into other's, which advances fld-beta.
	reparentIssue(t, database, child, &other)
	requirePriorityMembersEqual(t, database, "after a parent move")
	requireStoredFields(t, database, child, 1, "after a parent move")
	requireStoredFields(t, database, "FLD-4", 1, "after a parent move")
	if ok, _, _ := readMemberRow(t, database, "fld-beta", child); !ok {
		t.Fatalf("after a parent move: %s has no row of fld-beta", child)
	}

	// A parent move and a status move of the same issue in one transaction fire both triggers.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a move and a status move: %v", err)
	}
	for _, sql := range []string{
		`update issues set parent_key = '` + root + `' where key = $1`,
		`update issues set status = 'retro' where key = $1`,
	} {
		if _, err := tx.Exec(ctx, sql, child); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("move and move the status of %s in one transaction: %v", child, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit a move and a status move: %v", err)
	}
	requirePriorityMembersEqual(t, database, "after a parent move and a status move in one transaction")
	requireStoredFields(t, database, child, 1, "after a parent move and a status move in one transaction")

	// A priority tuple added and removed: the rows it adds take their fields from the issue.
	writeAdvance(t, database, child, "fld-beta", true)
	requirePriorityMembersEqual(t, database, "after a tuple added")
	requireStoredFields(t, database, child, 2, "after a tuple added")
	requireStoredFields(t, database, "FLD-4", 2, "after a tuple added")
	writeAdvance(t, database, child, "fld-beta", false)
	requirePriorityMembersEqual(t, database, "after a tuple removed")
	requireStoredFields(t, database, child, 1, "after a tuple removed")

	// A field written under REPEATABLE READ is refused at its commit, naming READ COMMITTED, as
	// the recompute refuses a parent move there.
	rrStatus, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable-read status move: %v", err)
	}
	if _, err := rrStatus.Exec(ctx, `update issues set status = 'backlog' where key = $1`, child); err != nil {
		_ = rrStatus.Rollback(ctx)
		t.Fatalf("status move under REPEATABLE READ: %v", err)
	}
	err = rrStatus.Commit(ctx)
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit a status move under REPEATABLE READ = %v, want SQLSTATE 55000 naming READ COMMITTED", err)
	}
	requirePriorityMembersEqual(t, database, "after a refused REPEATABLE READ status move")

	// An event append's update of issues moves last_seq and the pair, so it fires the pair's
	// trigger: under READ COMMITTED its rows take the append's pair at its commit, and under
	// REPEATABLE READ its commit is refused naming READ COMMITTED.
	execIssues(t, database, "an event append", `
		update issues set last_seq = last_seq + 1, last_event_at = now(), last_event_at_seq = last_seq + 1, updated_at = now()
		where key = $1`, child)
	requirePriorityMembersEqual(t, database, "after an event append")
	requireStoredFields(t, database, child, 1, "after an event append")
	rrAppend, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable-read event append: %v", err)
	}
	if _, err := rrAppend.Exec(ctx, `
		update issues set last_seq = last_seq + 1, last_event_at = now(), last_event_at_seq = last_seq + 1, updated_at = now()
		where key = $1`, child); err != nil {
		_ = rrAppend.Rollback(ctx)
		t.Fatalf("event-append update under REPEATABLE READ: %v", err)
	}
	err = rrAppend.Commit(ctx)
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit an event append under REPEATABLE READ = %v, want SQLSTATE 55000 naming READ COMMITTED", err)
	}
	// An update that names no value the table stores fires no trigger and commits under
	// REPEATABLE READ.
	rrTouch, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable-read update of updated_at: %v", err)
	}
	if _, err := rrTouch.Exec(ctx, `update issues set updated_at = now(), title = title || '.' where key = $1`, child); err != nil {
		_ = rrTouch.Rollback(ctx)
		t.Fatalf("update of updated_at and title under REPEATABLE READ: %v", err)
	}
	if err := rrTouch.Commit(ctx); err != nil {
		t.Fatalf("commit an update of updated_at and title under REPEATABLE READ failed, so a trigger fired on an update that names no stored value: %v", err)
	}
	requirePriorityMembersEqual(t, database, "after an update that names no stored value")
}

// TestTheCensusNamesARowWhoseFieldsAreNotItsIssues writes a row's status apart from its issue's,
// as a write that fired no trigger would leave it, and holds the census to refusing it: one
// difference, the row named with what it stores and what its issue holds. The pairs agree, so the
// refusal is the fields' alone.
func TestTheCensusNamesARowWhoseFieldsAreNotItsIssues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "FLDC")
	createPriorityNode(t, database, "fldc-alpha")
	root := insertPriorityIssue(t, database, "FLDC", 1, nil)
	writeAdvance(t, database, root, "fldc-alpha", true)
	requirePriorityMembersEqual(t, database, "after the assert")
	execIssues(t, database, "write the row's status apart from its issue's",
		`update priority_members set status = 'done' where issue_key = $1`, root)

	report, err := CensusPriorityMembers(context.Background(), database)
	if err != nil {
		t.Fatalf("census priority_members: %v", err)
	}
	var lines bytes.Buffer
	report.Write(&lines)
	t.Logf("the census of a row whose status is not its issue's:\n%s", lines.String())
	if report.Equal() || report.FieldsDiffering != 1 || report.OnlyInTable+report.OnlyInWalk != 0 {
		t.Fatalf("the census reads %d rows whose fields differ and %d pairs that differ, want 1 and 0:\n%s",
			report.FieldsDiffering, report.OnlyInTable+report.OnlyInWalk, lines.String())
	}
	for _, want := range []string{
		fmt.Sprintf("census: priority_members fields_differ priority=fldc-alpha issue=%s stored=(project=FLDC status=done closed_at=null claimed=false last_seq=", root),
		"issue=(project=FLDC status=triage closed_at=null claimed=false last_seq=",
		"census: priority_members REFUSED (1 difference(s))",
	} {
		if !strings.Contains(lines.String(), want) {
			t.Fatalf("the census does not name the row and refuse it with\n%s\nin:\n%s", want, lines.String())
		}
	}
}

// TestADeletedIssueLeavesNoRowOfPriorityMembers deletes two issues priority_members holds rows of,
// one that states a priority itself and one that inherits it from its parent, and holds that
// their rows are gone once each delete commits (issues_priority_members_delete, 20261206010101),
// that the parent's row stays, and that the census reads no difference: the walk reads existing
// issues alone, so it holds no row of them either. It is in this package rather than the store's,
// since the census (CensusPriorityMembers) is this package's and this package imports the store.
//
// Negative control: 20261206010101 without that trigger leaves both issues' rows, and the census
// refuses them as only_in_table.
func TestADeletedIssueLeavesNoRowOfPriorityMembers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "DEL")
	createPriorityNode(t, database, "del-p")
	parent := insertPriorityIssue(t, database, "DEL", 1, nil)
	child := insertPriorityIssue(t, database, "DEL", 2, &parent)
	stating := insertPriorityIssue(t, database, "DEL", 3, nil)
	writeAdvance(t, database, parent, "del-p", true)
	writeAdvance(t, database, stating, "del-p", true)
	for _, key := range []string{parent, child, stating} {
		if present, _, _ := readMemberRow(t, database, "del-p", key); !present {
			t.Fatalf("priority_members holds no row of %s before the deletes", key)
		}
	}
	requirePriorityMembersEqual(t, database, "before the deletes")

	execIssues(t, database, "delete the child", `delete from issues where key = $1`, child)
	execIssues(t, database, "delete the issue that states the priority", `delete from issues where key = $1`, stating)
	for _, key := range []string{child, stating} {
		if present, _, _ := readMemberRow(t, database, "del-p", key); present {
			t.Errorf("priority_members holds a row of %s after its delete committed, want none", key)
		}
	}
	if present, _, _ := readMemberRow(t, database, "del-p", parent); !present {
		t.Errorf("priority_members holds no row of %s, which no delete removed, after the deletes", parent)
	}
	requirePriorityMembersEqual(t, database, "after the deletes")
}
