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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The issue fields priority_members stores on each row (migrations 20261206010100 to
// 20261206010102, and the rank and creation time of 20261206095642 to 20261206095644): the
// triggers keep them in the transaction of each write, the fills write them into the rows stored
// before, and the census names a row whose fields are not its issue's.

// firstPriorityMembersFieldsMigration is the first of the stored fields' three migrations,
// 20261206010100 to 20261206010102.
const firstPriorityMembersFieldsMigration = 20261206010100

// priorityMembersFieldsFillWaitingLine is the line FillPriorityMembersFields logs once, when it
// begins to wait for the transactions older than its migration: the text of the store package's
// constant of the same name.
const priorityMembersFieldsFillWaitingLine = "dispatch: the priority_members fields fill is waiting for transactions older than the migration"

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
	if err == nil || !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit a status move under REPEATABLE READ = %v, want SQLSTATE %s naming READ COMMITTED", err, pgerrcode.ObjectNotInPrerequisiteState)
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
	if err == nil || !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit an event append under REPEATABLE READ = %v, want SQLSTATE %s naming READ COMMITTED", err, pgerrcode.ObjectNotInPrerequisiteState)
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

// TestPriorityMembersFieldsFillWritesTheRowsStoredBeforeItsMigration seeds a database through the
// membership's migrations and its fill but before the stored fields' (openBefore
// 20261206010100), so every row of priority_members is one the recompute wrote without fields,
// holds an older transaction with a transaction id open across the fields' migrations, and applies
// them. The census then names every row: each holds its fields null. The fill
// (FillPriorityMembersFields) waits for the older transaction, logging that it waits once, and its
// record reads not done while it waits; once the transaction ends, it runs in batches of fewer
// issues than the store holds while another connection moves the status of, claims, closes,
// reparents and asserts on issues, and makes issues under a priority. Its record then reads done
// and the census reads no difference.
//
// It stays serial: it reads the fill's log through the default logger, which a fill in another
// test of this package would write to as well.
//
// Negative control: a FillPriorityMembersFields that skips its wait records itself done while the
// older transaction is still open, and the test fails with
// `PriorityMembersFieldsFill.Done = true (<nil>) while a transaction older than the migration was still open, want false`.
//
//nolint:paralleltest // it reads the fill's log through the default logger (logtest.SetDefault), which a fill in another test of this package writes to as well.
func TestPriorityMembersFieldsFillWritesTheRowsStoredBeforeItsMigration(t *testing.T) {
	ctx := context.Background()
	database := openBefore(t, firstPriorityMembersFieldsMigration)

	seedPriorityProject(t, database, "FILF")
	createPriorityNode(t, database, "filf-p1")
	createPriorityNode(t, database, "filf-p2")
	// 1,200 issues in trees four levels deep, a third of them in flight and a tenth of those
	// claimed, and 60 relations: their rows take more than two batches of the fill below.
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
	if done, err := store.PriorityMembersFieldsFill.Done(ctx, database.Pool); err != nil || done {
		t.Fatalf("PriorityMembersFieldsFill.Done = %t (%v) before the fill ran, want false", done, err)
	}

	fillResult, returned, returnedErr := startFillUntilWaiting(t, database.FillPriorityMembersFields, priorityMembersFieldsFillWaitingLine,
		"the fields fill to reach its wait for the older transaction, or to return")
	if done, err := store.PriorityMembersFieldsFill.Done(ctx, database.Pool); err != nil || done {
		t.Fatalf("PriorityMembersFieldsFill.Done = %t (%v) while a transaction older than the migration was still open, want false", done, err)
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
	if done, err := store.PriorityMembersFieldsFill.Done(ctx, database.Pool); err != nil || !done {
		t.Fatalf("PriorityMembersFieldsFill.Done = %t (%v) after the fill, want true", done, err)
	}
	fillPriorityMembersOrder(t, database, "after the fields fill while writes went on")
	report := requirePriorityMembersEqual(t, database, "after the fields fill while writes went on")
	t.Logf("after the fill: table=%d walk=%d fields_differing=%d", report.TableCount, report.WalkCount, report.FieldsDiffering)
}

// fillPriorityMembersOrder runs the fill of the rank and the creation time priority_members stores
// (store.FillPriorityMembersOrder) and stops the test unless it then reads done: a row written
// before 20261206095642 holds the two null until it runs, which the census reads as a row whose
// fields are not its issue's. Its record's migration_xid is set below every transaction first,
// since what this package's tests hold is the fields fill's wait, not this one's, and the wait
// counts the transactions of every database on the server.
func fillPriorityMembersOrder(t *testing.T, database *store.Store, stage string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update priority_members_order_fill set migration_xid = '0'::xid8`); err != nil {
		t.Fatalf("%s: set the order fill's migration_xid below every transaction: %v", stage, err)
	}
	if _, err := database.FillPriorityMembersOrder(ctx); err != nil {
		t.Fatalf("%s: FillPriorityMembersOrder: %v", stage, err)
	}
	if done, err := store.PriorityMembersOrderFill.Done(ctx, database.Pool); err != nil || !done {
		t.Fatalf("%s: PriorityMembersOrderFill.Done = %t (%v) after the fill, want true", stage, done, err)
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

// rowsOfGoneIssues counts the rows of priority_members whose issue is gone.
func rowsOfGoneIssues(t *testing.T, database *store.Store, stage string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from priority_members m where not exists (select from issues i where i.key = m.issue_key)`).Scan(&rows); err != nil {
		t.Fatalf("%s: count the rows of issues that are gone: %v", stage, err)
	}
	return rows
}

// TestTheFieldsFillDeletesTheRowsOfAnIssueGoneBeforeItsTriggers seeds a database through the
// membership's migrations but before the stored fields' (openBefore 20261206010100), with a
// priority stated on one issue, inherited by its child and stated on a third issue, and deletes the
// child and the third issue there, before 20261206010101 creates the trigger that deletes a
// deleted issue's rows: their two rows stay, as a deployment holds the rows of an issue deleted
// before this release. It then applies the fields' migrations, and the census names the two rows
// as rows the walk lacks. The fill of the fields (FillPriorityMembersFields) runs; its last batch
// deletes every row whose issue is gone, so no such row is left, the census reads no difference,
// and the issue that stays has its one row with its fields. The read over the stored fields counts
// the table with no join to issues, so a row left would be counted under no status
// (TestThePrioritiesReadAnswersAsTheWalkOverARowOfAnIssueGoneBeforeTheFieldsFill in
// internal/dispatch/api holds the read's answer to the walk's).
//
// Negative control: the fill without its last statement leaves both rows, and the test fails with
// `2 rows of priority_members are of issues that are gone after the fill of the fields, want 0`.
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

	// This test checks orphan cleanup, not the migration wait. The separate fields-fill
	// test holds an older transaction open; here a writer in another database can otherwise
	// delay the fill because PostgreSQL's transaction horizon spans the server.
	execIssues(t, database, "clear the fields fill's migration horizon", `update priority_members_fields_fill set migration_xid = '0'::xid8`)

	if _, err := database.FillPriorityMembersFields(ctx); err != nil {
		t.Fatalf("FillPriorityMembersFields: %v", err)
	}
	if done, err := store.PriorityMembersFieldsFill.Done(ctx, database.Pool); err != nil || !done {
		t.Fatalf("PriorityMembersFieldsFill.Done = %t (%v) after the fill, want true", done, err)
	}
	if gone := rowsOfGoneIssues(t, database, "after the fill"); gone != 0 {
		t.Fatalf("%d rows of priority_members are of issues that are gone after the fill of the fields, want 0", gone)
	}
	fillPriorityMembersOrder(t, database, "after the fill of the fields")
	requirePriorityMembersEqual(t, database, "after the fill of the fields")
	requireStoredFields(t, database, kept, 1, "the issue that stays")
}
