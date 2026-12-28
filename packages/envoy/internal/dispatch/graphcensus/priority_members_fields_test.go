package graphcensus

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const firstPriorityMembersFieldsMigration = 20261206010100

const priorityMembersFieldsFillWaitingLine = "dispatch: the priority_members fields fill is waiting for transactions older than the migration"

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
	keylesstest.DropConstraints(t, database.Pool)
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

//nolint:paralleltest // it reads the fill's log through the default logger (logtest.SetDefault), which a fill in another test of this package writes to as well.
func TestPriorityMembersFieldsFillWritesTheRowsStoredBeforeItsMigration(t *testing.T) {
	ctx := context.Background()
	database := openBefore(t, firstPriorityMembersFieldsMigration)

	seedPriorityProject(t, database, "FILF")
	createPriorityNode(t, database, "filf-p1")
	createPriorityNode(t, database, "filf-p2")
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, status, claimed_by, claimed_at, created_by, rank)
		select 'FILF-' || lpad(n::text, 4, '0'),
		       'FILF',
		       n,
		       'Before the fields ' || n,
		       case when n <= 100 then null else 'FILF-' || lpad(((n - 1) / 3)::text, 4, '0') end,
		       case when n % 3 = 0 then 'in_progress' else 'todo' end,
		       case when n % 30 = 0 then '{"kind":"user","id":"alice"}'::jsonb end,
		       case when n % 30 = 0 then now() end,
		       '{"kind":"user","id":"alice"}',
		       lpad(n::text, 8, '0')
		from generate_series(1, 1200) n
	`); err != nil {
		t.Fatalf("seed 1200 issues before the fields: %v", err)
	}
	for n := 1; n <= 60; n++ {
		priority := "filf-p1"
		if n%2 == 0 {
			priority = "filf-p2"
		}
		writeAdvance(t, database, fmt.Sprintf("FILF-%04d", n), priority, true)
	}
	if _, err := database.Pool.Exec(ctx, `update priority_members_fill set migration_xid = '0'::xid8`); err != nil {
		t.Fatalf("set the membership fill's migration_xid below every transaction: %v", err)
	}
	if _, err := database.FillPriorityMembers(ctx); err != nil {
		t.Fatalf("fill the membership before the fields: %v", err)
	}

	oldTx := holdOlderTransaction(t, database)

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the fields' migrations: %v", err)
	}
	before, err := CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatalf("census before the fill: %v", err)
	}
	var beforeLines bytes.Buffer
	before.Write(&beforeLines)
	t.Logf("before the fill:\n%s", beforeLines.String())
	if before.OnlyInTable+before.OnlyInWalk != 0 || before.FieldsDiffering != before.TableCount || before.TableCount == 0 {
		t.Fatalf("before the fill the census reads %d rows of %d whose fields differ and %d pairs that differ, want every row's fields and no pair:\n%s",
			before.FieldsDiffering, before.TableCount, before.OnlyInTable+before.OnlyInWalk, beforeLines.String())
	}
	if done, err := database.PriorityMembersFieldsFillDone(ctx); err != nil || done {
		t.Fatalf("PriorityMembersFieldsFillDone = %t (%v) before the fill ran, want false", done, err)
	}

	fillResult, returned, returnedErr := startFillUntilWaiting(t, database.FillPriorityMembersFields, priorityMembersFieldsFillWaitingLine,
		"the fields fill to reach its wait for the older transaction, or to return")
	if done, err := database.PriorityMembersFieldsFillDone(ctx); err != nil || done {
		t.Fatalf("PriorityMembersFieldsFillDone = %t (%v) while a transaction older than the migration was still open, want false", done, err)
	}
	if returned {
		t.Fatalf("FillPriorityMembersFields returned (%v) while a transaction older than the migration was still open", returnedErr)
	}

	if err := oldTx.Commit(ctx); err != nil {
		t.Fatalf("end the transaction older than the migration: %v", err)
	}
	var writers sync.WaitGroup
	writeErrs := make(chan error, 1)
	writers.Add(1)
	go func() {
		defer writers.Done()
		for i := range 25 {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				writeErrs <- fmt.Errorf("begin write %d: %w", i, err)
				return
			}
			for _, write := range []struct {
				sql  string
				args []any
			}{
				{`update issues set status = 'needs_review' where key = $1`, []any{fmt.Sprintf("FILF-%04d", 100+i)}},
				{`update issues set claimed_by = '{"kind":"user","id":"bob"}', claimed_at = now() where key = $1`, []any{fmt.Sprintf("FILF-%04d", 300+i)}},
				{`update issues set status = 'done', closed_at = now() where key = $1`, []any{fmt.Sprintf("FILF-%04d", 900+i)}},
				{`update issues set parent_key = $1 where key = $2`, []any{fmt.Sprintf("FILF-%04d", 1+i%10), fmt.Sprintf("FILF-%04d", 700+i)}},
				{`insert into issues (key, project_key, number, title, parent_key, status, created_by, rank)
				  values ($1, 'FILF', $2, 'Made while the fill runs', $3, 'in_progress', '{"kind":"user","id":"alice"}', $4)`,
					[]any{fmt.Sprintf("FILF-%04d", 2000+i), 2000 + i, fmt.Sprintf("FILF-%04d", 1+i%10), fmt.Sprintf("%08d", 2000+i)}},
			} {
				if _, err := tx.Exec(ctx, write.sql, write.args...); err != nil {
					_ = tx.Rollback(ctx)
					writeErrs <- fmt.Errorf("write %d: %w", i, err)
					return
				}
			}
			if err := prioritystore.Advance(ctx, tx, fmt.Sprintf("FILF-%04d", 61+i), "filf-p1", priorityMembersActor, time.Now().UTC()); err != nil {
				_ = tx.Rollback(ctx)
				writeErrs <- fmt.Errorf("assert %d: %w", i, err)
				return
			}
			if err := tx.Commit(ctx); err != nil {
				writeErrs <- fmt.Errorf("commit write %d: %w", i, err)
				return
			}
		}
		writeErrs <- nil
	}()

	if err := testwait.Receive(t, "FillPriorityMembersFields to finish", fillResult); err != nil {
		t.Fatalf("FillPriorityMembersFields failed: %v", err)
	}
	writers.Wait()
	if err := <-writeErrs; err != nil {
		t.Fatalf("a write while the fill ran failed: %v", err)
	}
	if done, err := database.PriorityMembersFieldsFillDone(ctx); err != nil || !done {
		t.Fatalf("PriorityMembersFieldsFillDone = %t (%v) after the fill, want true", done, err)
	}
	fillPriorityMembersOrder(t, database, "after the fields fill while writes went on")
	report := requirePriorityMembersEqual(t, database, "after the fields fill while writes went on")
	t.Logf("after the fill: table=%d walk=%d fields_differing=%d", report.TableCount, report.WalkCount, report.FieldsDiffering)
}

func fillPriorityMembersOrder(t *testing.T, database *store.Store, stage string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update priority_members_order_fill set migration_xid = '0'::xid8`); err != nil {
		t.Fatalf("%s: set the order fill's migration_xid below every transaction: %v", stage, err)
	}
	if _, err := database.FillPriorityMembersOrder(ctx); err != nil {
		t.Fatalf("%s: FillPriorityMembersOrder: %v", stage, err)
	}
	if done, err := database.PriorityMembersOrderFillDone(ctx); err != nil || !done {
		t.Fatalf("%s: PriorityMembersOrderFillDone = %t (%v) after the fill, want true", stage, done, err)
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

func rowsOfGoneIssues(t *testing.T, database *store.Store, stage string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from priority_members m where not exists (select from issues i where i.key = m.issue_key)`).Scan(&rows); err != nil {
		t.Fatalf("%s: count the rows of issues that are gone: %v", stage, err)
	}
	return rows
}

func TestTheFieldsFillDeletesTheRowsOfAnIssueGoneBeforeItsTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openBefore(t, firstPriorityMembersFieldsMigration)
	seedPriorityProject(t, database, "GONE")
	createPriorityNode(t, database, "gone-p")
	kept := insertPriorityIssue(t, database, "GONE", 1, nil)
	child := insertPriorityIssue(t, database, "GONE", 2, &kept)
	stating := insertPriorityIssue(t, database, "GONE", 3, nil)
	writeAdvance(t, database, kept, "gone-p", true)
	writeAdvance(t, database, stating, "gone-p", true)
	execIssues(t, database, "delete the child and the issue that states the priority", `delete from issues where key = any($1)`, []string{child, stating})
	if gone := rowsOfGoneIssues(t, database, "before the fields' migrations"); gone != 2 {
		t.Fatalf("%d rows of priority_members are of issues that are gone before the fields' migrations, want 2", gone)
	}

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the fields' migrations: %v", err)
	}
	before, err := CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatalf("census before the fill: %v", err)
	}
	if before.OnlyInTable != 2 || before.OnlyInWalk != 0 {
		var lines bytes.Buffer
		before.Write(&lines)
		t.Fatalf("before the fill the census reads %d rows the walk lacks and %d the table lacks, want 2 and 0:\n%s",
			before.OnlyInTable, before.OnlyInWalk, lines.String())
	}

	execIssues(t, database, "clear the fields fill's migration horizon", `update priority_members_fields_fill set migration_xid = '0'::xid8`)

	if _, err := database.FillPriorityMembersFields(ctx); err != nil {
		t.Fatalf("FillPriorityMembersFields: %v", err)
	}
	if done, err := database.PriorityMembersFieldsFillDone(ctx); err != nil || !done {
		t.Fatalf("PriorityMembersFieldsFillDone = %t (%v) after the fill, want true", done, err)
	}
	if gone := rowsOfGoneIssues(t, database, "after the fill"); gone != 0 {
		t.Fatalf("%d rows of priority_members are of issues that are gone after the fill of the fields, want 0", gone)
	}
	fillPriorityMembersOrder(t, database, "after the fill of the fields")
	requirePriorityMembersEqual(t, database, "after the fill of the fields")
	requireStoredFields(t, database, kept, 1, "the issue that stays")
}
