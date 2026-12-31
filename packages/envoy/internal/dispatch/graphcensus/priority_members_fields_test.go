package graphcensus

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func requireStoredFields(t *testing.T, database *store.Store, issueKey string, rows int, stage string) {
	t.Helper()
	read, err := database.Pool.Query(context.Background(), `
		select m.priority_id,
		       m.project_key, m.status, m.closed_at, m.claimed, m.last_seq::bigint, m.last_event_at, m.last_event_at_seq, m.newest_event_hour, m.rank, m.created_at,
		       i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq::bigint, i.last_event_at, i.last_event_at_seq, `+issueNewestEventHour+`, i.rank, i.created_at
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

func execIssues(t *testing.T, database *store.Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func TestPriorityMembersKeepTheirIssueFieldsAfterEveryWriteKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "FLD")
	seedPriorityProject(t, database, "FLDB")
	execIssues(t, database, "turn the key-prefix guard off, since an issue moves project under its old key", `alter table issues disable trigger issues_key_has_project_prefix`)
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

	execIssues(t, database, "insert an issue under the child", `
		insert into issues (key, project_key, number, title, parent_key, status, claimed_by, claimed_at, closed_at, created_by, rank)
		values ('FLD-4', 'FLD', 4, 'New under the child', $1, 'needs_review', '{"kind":"user","id":"alice"}', now(), now(),
		        '{"kind":"user","id":"alice"}', '00000004')`, child)
	requirePriorityMembersEqual(t, database, "after a new issue under a priority")
	requireStoredFields(t, database, "FLD-4", 1, "after a new issue under a priority")

	reparentIssue(t, database, child, &other)
	requirePriorityMembersEqual(t, database, "after a parent move")
	requireStoredFields(t, database, child, 1, "after a parent move")
	requireStoredFields(t, database, "FLD-4", 1, "after a parent move")
	if ok, _, _ := readMemberRow(t, database, "fld-beta", child); !ok {
		t.Fatalf("after a parent move: %s has no row of fld-beta", child)
	}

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

	writeAdvance(t, database, child, "fld-beta", true)
	requirePriorityMembersEqual(t, database, "after a tuple added")
	requireStoredFields(t, database, child, 2, "after a tuple added")
	requireStoredFields(t, database, "FLD-4", 2, "after a tuple added")
	writeAdvance(t, database, child, "fld-beta", false)
	requirePriorityMembersEqual(t, database, "after a tuple removed")
	requireStoredFields(t, database, child, 1, "after a tuple removed")

	rrStatus, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable-read status move: %v", err)
	}
	if _, err := rrStatus.Exec(ctx, `update issues set status = 'backlog' where key = $1`, child); err != nil {
		_ = rrStatus.Rollback(ctx)
		t.Fatalf("status move under REPEATABLE READ: %v", err)
	}
	err = rrStatus.Commit(ctx)
	if err == nil || !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit a status move under REPEATABLE READ = %v, want SQLSTATE %s naming READ COMMITTED", err, pgerrcode.ObjectNotInPrerequisiteState)
	}
	requirePriorityMembersEqual(t, database, "after a refused REPEATABLE READ status move")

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
	if err == nil || !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit an event append under REPEATABLE READ = %v, want SQLSTATE %s naming READ COMMITTED", err, pgerrcode.ObjectNotInPrerequisiteState)
	}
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

func TestTheCensusNamesARowWhoseFieldsAreNotItsIssues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "FLDC")
	createPriorityNode(t, database, "fldc-alpha")
	root := insertPriorityIssue(t, database, "FLDC", 1, nil)
	other := insertPriorityIssue(t, database, "FLDC", 2, nil)
	writeAdvance(t, database, root, "fldc-alpha", true)
	writeAdvance(t, database, other, "fldc-alpha", true)
	requirePriorityMembersEqual(t, database, "after the asserts")
	execIssues(t, database, "write the row's status apart from its issue's",
		`update priority_members set status = 'done' where issue_key = $1`, root)
	execIssues(t, database, "write the hour of the other row's newest event apart from its stored time",
		`update priority_members set newest_event_hour = '2026-01-01 05:00:00+00' where issue_key = $1`, other)

	report, err := CensusPriorityMembers(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("census priority_members: %v", err)
	}
	var lines bytes.Buffer
	report.Write(&lines)
	t.Logf("the census of a row whose status is not its issue's and one whose hour is not its time's:\n%s", lines.String())
	if report.Equal() || report.FieldsDiffering != 2 || report.OnlyInTable+report.OnlyInWalk != 0 {
		t.Fatalf("the census reads %d rows whose fields differ and %d pairs that differ, want 2 and 0:\n%s",
			report.FieldsDiffering, report.OnlyInTable+report.OnlyInWalk, lines.String())
	}
	for _, want := range []string{
		fmt.Sprintf("census: priority_members fields_differ priority=fldc-alpha issue=%s stored=(project=FLDC status=done closed_at=null claimed=false last_seq=", root),
		"issue=(project=FLDC status=triage closed_at=null claimed=false last_seq=",
		fmt.Sprintf("census: priority_members fields_differ priority=fldc-alpha issue=%s stored=(project=FLDC status=triage", other),
		"newest_event_hour=2026-01-01T05:00:00Z",
		"census: priority_members REFUSED (2 difference(s))",
	} {
		if !strings.Contains(lines.String(), want) {
			t.Fatalf("the census does not name the row and refuse it with\n%s\nin:\n%s", want, lines.String())
		}
	}
}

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
