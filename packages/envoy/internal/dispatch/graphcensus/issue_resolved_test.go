package graphcensus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireIssueResolvedEqual fails the test, with the census's lines, unless issue_resolved equals
// the walks over its sources, and answers the report.
func requireIssueResolvedEqual(t *testing.T, database *store.Store, stage string) *IssueResolvedReport {
	t.Helper()
	report, err := CensusIssueResolved(context.Background(), database)
	if err != nil {
		t.Fatalf("%s: census issue_resolved: %v", stage, err)
	}
	if !report.Equal() {
		var buf bytes.Buffer
		report.Write(&buf)
		t.Fatalf("%s: issue_resolved disagrees with the walks:\n%s", stage, buf.String())
	}
	return report
}

// resolvedRow is one issue's row of issue_resolved, a null read as the empty string.
type resolvedRow struct {
	repo, priority, source, owner string
	tooDeep, present              bool
}

func readResolvedRow(t *testing.T, database *store.Store, key string) resolvedRow {
	t.Helper()
	var row resolvedRow
	err := database.Pool.QueryRow(context.Background(), `
		select coalesce(repo, ''), repo_too_deep, coalesce(priority::text, ''), coalesce(priority_source, ''), coalesce(component_owner, '')
		from issue_resolved where issue_key = $1
	`, key).Scan(&row.repo, &row.tooDeep, &row.priority, &row.source, &row.owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return row
	}
	if err != nil {
		t.Fatalf("read issue_resolved(%s): %v", key, err)
	}
	row.present = true
	return row
}

// requireResolved fails the test unless key's row holds want, stage naming the write before it.
func requireResolved(t *testing.T, database *store.Store, stage, key string, want resolvedRow) {
	t.Helper()
	want.present = true
	if got := readResolvedRow(t, database, key); got != want {
		t.Fatalf("%s: %s's row = %+v, want %+v", stage, key, got, want)
	}
}

func execResolved(t *testing.T, database *store.Store, what, sql string, arguments ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), sql, arguments...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// TestIssueResolvedEqualsTheWalkAfterEveryWriteKind proves that issue_resolved equals the walks
// the listing climbs (the census: counts, digests, zero differences in either direction) after
// every kind of write that can move what an issue resolves, each in its own transaction as the
// routes write it: an issue created under a chain; a repository, then a priority, set on an
// ancestor and cleared; component attachments set on an ancestor, set nearer, moved to another
// mode, and removed; a parent move into a deeper chain, out of one, and across projects; an
// issue's project changed; a chain deeper than refs.IssueDepthCap (32), whose issue 32 links below
// the root takes the root's values and whose issue 33 below takes none and reads its repository
// walk too deep, and then the same chain shortened; a two-issue cycle and a self-loop, then broken.
// An event append's update of issues fires no trigger (it commits under REPEATABLE READ), while a
// priority write under REPEATABLE READ is refused naming READ COMMITTED.
func TestIssueResolvedEqualsTheWalkAfterEveryWriteKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "RES")
	seedPriorityProject(t, database, "RESX")

	root := insertPriorityIssue(t, database, "RES", 1, nil)
	child := insertPriorityIssue(t, database, "RES", 2, &root)
	grandchild := insertPriorityIssue(t, database, "RES", 3, &child)
	other := insertPriorityIssue(t, database, "RES", 4, nil)
	requireIssueResolvedEqual(t, database, "after the first inserts")
	requireResolved(t, database, "after the first inserts", grandchild, resolvedRow{})

	// 1. A repository and a priority on the root, which the chain inherits.
	execResolved(t, database, "set the root's repository and priority", `update issues set repo = 'acme/res-root', priority = 1 where key = $1`, root)
	requireIssueResolvedEqual(t, database, "after the root's repository and priority")
	requireResolved(t, database, "after the root's repository and priority", grandchild, resolvedRow{repo: "acme/res-root", priority: "1", source: root})
	requireResolved(t, database, "after the root's repository and priority", root, resolvedRow{repo: "acme/res-root", priority: "1"})

	// 2. An issue created under the chain.
	leaf := insertPriorityIssue(t, database, "RES", 5, &grandchild)
	requireIssueResolvedEqual(t, database, "after an issue created under the chain")
	requireResolved(t, database, "after an issue created under the chain", leaf, resolvedRow{repo: "acme/res-root", priority: "1", source: root})

	// 3. A repository, then a priority, set on an ancestor nearer the leaf, then cleared.
	execResolved(t, database, "set the child's repository", `update issues set repo = 'acme/res-child' where key = $1`, child)
	requireIssueResolvedEqual(t, database, "after the child's repository")
	requireResolved(t, database, "after the child's repository", leaf, resolvedRow{repo: "acme/res-child", priority: "1", source: root})
	execResolved(t, database, "set the child's priority", `update issues set priority = 3 where key = $1`, child)
	requireIssueResolvedEqual(t, database, "after the child's priority")
	requireResolved(t, database, "after the child's priority", leaf, resolvedRow{repo: "acme/res-child", priority: "3", source: child})
	execResolved(t, database, "clear the child's repository and priority", `update issues set repo = null, priority = null where key = $1`, child)
	requireIssueResolvedEqual(t, database, "after clearing the child's repository and priority")
	requireResolved(t, database, "after clearing the child's repository and priority", leaf, resolvedRow{repo: "acme/res-root", priority: "1", source: root})

	// 4. Component attachments: on the root, then nearer on the child, the child's moved to another
	// mode (which moves no owner), and the child's removed.
	execResolved(t, database, "attach the root to no component", `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Not architectural')`, root)
	requireIssueResolvedEqual(t, database, "after the root's attachment")
	requireResolved(t, database, "after the root's attachment", leaf, resolvedRow{repo: "acme/res-root", priority: "1", source: root, owner: root})
	execResolved(t, database, "attach the child explicitly", `insert into issue_components (issue_key, mode) values ($1, 'explicit')`, child)
	requireIssueResolvedEqual(t, database, "after the child's attachment")
	requireResolved(t, database, "after the child's attachment", leaf, resolvedRow{repo: "acme/res-root", priority: "1", source: root, owner: child})
	requireResolved(t, database, "after the child's attachment", root, resolvedRow{repo: "acme/res-root", priority: "1", owner: root})
	execResolved(t, database, "move the child's attachment to none", `update issue_components set mode = 'none', reason = 'Moved' where issue_key = $1`, child)
	requireIssueResolvedEqual(t, database, "after the child's attachment moved to none")
	execResolved(t, database, "remove the child's attachment", `delete from issue_components where issue_key = $1`, child)
	requireIssueResolvedEqual(t, database, "after the child's attachment removed")
	requireResolved(t, database, "after the child's attachment removed", leaf, resolvedRow{repo: "acme/res-root", priority: "1", source: root, owner: root})

	// 5. A parent move into a deeper chain, out of one, and across projects: the repository and the
	// attachment stop at a parent of another project, and the priority does not.
	reparentIssue(t, database, other, &leaf)
	requireIssueResolvedEqual(t, database, "after a move into the chain")
	requireResolved(t, database, "after a move into the chain", other, resolvedRow{repo: "acme/res-root", priority: "1", source: root, owner: root})
	reparentIssue(t, database, other, nil)
	requireIssueResolvedEqual(t, database, "after a move out of the chain")
	requireResolved(t, database, "after a move out of the chain", other, resolvedRow{})
	foreign := insertPriorityIssue(t, database, "RESX", 1, nil)
	execResolved(t, database, "set the foreign root's repository and priority", `update issues set repo = 'acme/resx', priority = 0 where key = $1`, foreign)
	reparentIssue(t, database, child, &foreign)
	requireIssueResolvedEqual(t, database, "after a move across projects")
	requireResolved(t, database, "after a move across projects", leaf, resolvedRow{priority: "0", source: foreign})
	reparentIssue(t, database, child, &root)
	requireIssueResolvedEqual(t, database, "after the move back")

	// 6. An issue's project changed: the chain below it now climbs into a parent of another project.
	execResolved(t, database, "move the child to project RESX", `update issues set project_key = 'RESX', number = 2 where key = $1`, child)
	requireIssueResolvedEqual(t, database, "after the child's project changed")
	requireResolved(t, database, "after the child's project changed", child, resolvedRow{priority: "1", source: root})
	execResolved(t, database, "move the child back to project RES", `update issues set project_key = 'RES', number = 2 where key = $1`, child)
	requireIssueResolvedEqual(t, database, "after the child's project changed back")

	// 7. A chain deeper than refs.IssueDepthCap: depth 0..32 take the root's values, 33 and below
	// take none and read their repository walks too deep; then shortened.
	chain := make([]string, refs.IssueDepthCap+3)
	for i := range chain {
		var parent *string
		if i > 0 {
			parent = &chain[i-1]
		}
		chain[i] = insertPriorityIssue(t, database, "RES", 100+i, parent)
	}
	execResolved(t, database, "set the deep root's values", `update issues set repo = 'acme/deep', priority = 2 where key = $1`, chain[0])
	execResolved(t, database, "attach the deep root", `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Deep')`, chain[0])
	requireIssueResolvedEqual(t, database, "after a chain deeper than the cap")
	requireResolved(t, database, "after a chain deeper than the cap", chain[refs.IssueDepthCap], resolvedRow{repo: "acme/deep", priority: "2", source: chain[0], owner: chain[0]})
	requireResolved(t, database, "after a chain deeper than the cap", chain[refs.IssueDepthCap+1], resolvedRow{tooDeep: true})
	reparentIssue(t, database, chain[2], &chain[0])
	requireIssueResolvedEqual(t, database, "after shortening the deep chain")
	requireResolved(t, database, "after shortening the deep chain", chain[refs.IssueDepthCap+1], resolvedRow{repo: "acme/deep", priority: "2", source: chain[0], owner: chain[0]})

	// 8. A two-issue cycle and a self-loop, then broken: the walks stop at the cap.
	cycA := insertPriorityIssue(t, database, "RES", 10, nil)
	cycB := insertPriorityIssue(t, database, "RES", 11, &cycA)
	cycLeaf := insertPriorityIssue(t, database, "RES", 12, &cycB)
	reparentIssue(t, database, cycA, &cycB)
	requireIssueResolvedEqual(t, database, "after a two-issue cycle")
	requireResolved(t, database, "after a two-issue cycle", cycLeaf, resolvedRow{tooDeep: true})
	execResolved(t, database, "set a priority inside the cycle", `update issues set priority = 0 where key = $1`, cycA)
	requireIssueResolvedEqual(t, database, "after a priority inside the cycle")
	selfLoop := insertPriorityIssue(t, database, "RES", 13, nil)
	reparentIssue(t, database, selfLoop, &selfLoop)
	requireIssueResolvedEqual(t, database, "after a self-loop")
	reparentIssue(t, database, cycA, nil)
	reparentIssue(t, database, selfLoop, nil)
	requireIssueResolvedEqual(t, database, "after breaking the cycles")
	requireResolved(t, database, "after breaking the cycles", cycLeaf, resolvedRow{priority: "0", source: cycA})

	// 9. An event append's update of issues names no column a trigger follows, so it commits under
	// REPEATABLE READ; a priority write there is refused at its commit, naming READ COMMITTED.
	eventTx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable-read event update: %v", err)
	}
	if _, err := eventTx.Exec(ctx, `update issues set last_seq = last_seq + 1, last_event_at = now(), updated_at = now() where key = $1`, root); err != nil {
		_ = eventTx.Rollback(ctx)
		t.Fatalf("an event's update under REPEATABLE READ: %v", err)
	}
	if err := eventTx.Commit(ctx); err != nil {
		t.Fatalf("commit an event's update under REPEATABLE READ (a trigger fired on it): %v", err)
	}
	priorityTx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable-read priority write: %v", err)
	}
	if _, err := priorityTx.Exec(ctx, `update issues set priority = 2 where key = $1`, root); err != nil {
		_ = priorityTx.Rollback(ctx)
		t.Fatalf("a priority write under REPEATABLE READ: %v", err)
	}
	err = priorityTx.Commit(ctx)
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit a priority write under REPEATABLE READ = %v, want SQLSTATE 55000 naming READ COMMITTED", err)
	}
	requireIssueResolvedEqual(t, database, "after the refused REPEATABLE READ priority write")
}

// TestConcurrentWritesLeaveIssueResolvedEqualToTheWalk: two concurrent transactions, one moving Y
// under X and one writing an ancestor A of X (its repository, its priority, an attachment, and an
// `advances` relation, whose trigger is priority_members'), execute their statements before either
// commits, and then commit at once, in both launch orders. Each transaction's deferred triggers
// recompute at its commit under the one advisory lock both projections take, so whichever commits
// second reads the first's write: no round deadlocks, and every round ends with Y resolving A's
// values and zero census differences, of issue_resolved and of priority_members.
//
// Negative control: removing the lock from issue_resolved_recompute lets both recomputes read
// before either transaction commits, so Y keeps the values it had before it moved, and the census
// refuses at once.
func TestConcurrentWritesLeaveIssueResolvedEqualToTheWalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "RCON")

	// A and Y each hold 150 descendants, so each recompute does real work at its commit and an
	// unlocked race overlaps by design rather than by luck.
	const subtreeSize = 150
	for _, commitOrder := range []string{"move_first", "ancestor_first"} {
		t.Run(commitOrder, func(t *testing.T) {
			offset := 0
			if commitOrder == "ancestor_first" {
				offset = 100000
			}
			for round := range 6 {
				base := 10000*(round+1) + offset
				prioID := fmt.Sprintf("rcon-%s-%d", commitOrder, round)
				createPriorityNode(t, database, prioID)
				anc := insertPriorityIssue(t, database, "RCON", base+1, nil)
				nodeX := insertPriorityIssue(t, database, "RCON", base+2, &anc)
				nodeY := insertPriorityIssue(t, database, "RCON", base+3, nil)
				for _, subtree := range []struct {
					from   int
					parent string
				}{{base + 10, anc}, {base + 500, nodeY}} {
					execResolved(t, database, "seed a subtree", `
						insert into issues (key, project_key, number, title, parent_key, created_by, rank)
						select 'RCON-' || ($1::int + n), 'RCON', $1::int + n, 'Sub ' || n, $2, '{"kind":"user","id":"alice"}', lpad(($1::int + n)::text, 8, '0')
						from generate_series(1, $3::int) n`, subtree.from, subtree.parent, subtreeSize)
				}

				txMove, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the move: %v", err)
				}
				txAncestor, err := database.Pool.Begin(ctx)
				if err != nil {
					_ = txMove.Rollback(ctx)
					t.Fatalf("begin the ancestor's write: %v", err)
				}
				fail := func(format string, args ...any) {
					_ = txMove.Rollback(ctx)
					_ = txAncestor.Rollback(ctx)
					t.Fatalf(format, args...)
				}
				if _, err := txMove.Exec(ctx, `update issues set parent_key = $1 where key = $2`, nodeX, nodeY); err != nil {
					fail("move Y under X: %v", err)
				}
				repo := "acme/" + prioID
				if _, err := txAncestor.Exec(ctx, `update issues set repo = $1, priority = 2 where key = $2`, repo, anc); err != nil {
					fail("write the ancestor's repository and priority: %v", err)
				}
				if _, err := txAncestor.Exec(ctx, `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Concurrent')`, anc); err != nil {
					fail("attach the ancestor: %v", err)
				}
				if err := prioritystore.Advance(ctx, txAncestor, anc, prioID, priorityMembersActor, time.Now().UTC()); err != nil {
					fail("assert %s on the ancestor: %v", prioID, err)
				}

				start := make(chan struct{})
				errs := make(chan error, 2)
				commit := func(name string, tx pgx.Tx, delay time.Duration) {
					<-start
					if delay > 0 {
						time.Sleep(delay)
					}
					if err := tx.Commit(ctx); err != nil {
						errs <- fmt.Errorf("%s commit: %w", name, err)
						return
					}
					errs <- nil
				}
				var moveDelay, ancestorDelay time.Duration
				if commitOrder == "move_first" {
					ancestorDelay = time.Millisecond
				} else {
					moveDelay = time.Millisecond
				}
				go commit("move", txMove, moveDelay)
				go commit("ancestor", txAncestor, ancestorDelay)
				close(start)
				for range 2 {
					if err := testwait.Receive(t, "a concurrent commit", errs); err != nil {
						t.Fatal(err)
					}
				}

				stage := fmt.Sprintf("%s round %d", commitOrder, round)
				requireIssueResolvedEqual(t, database, stage)
				requirePriorityMembersEqual(t, database, stage)
				requireResolved(t, database, stage, nodeY, resolvedRow{repo: repo, priority: "2", source: anc, owner: anc})
			}
		})
	}
}

// firstIssueResolvedMigration is the first of issue_resolved's three migrations, 20261205103100
// to 20261205103102.
const firstIssueResolvedMigration = 20261205103100

// issueResolvedFillWaitingLine is the line FillIssueResolved logs once, when it begins to wait for
// the transactions older than the migration: the text of the store package's constant of the same
// name.
const issueResolvedFillWaitingLine = "dispatch: the issue_resolved fill is waiting for transactions older than the migration"

// openBeforeIssueResolved is a store this tree's runner migrated through the version right before
// issue_resolved's three migrations and no further, so a test can write rows the triggers never
// saw, as a deployment holds them before this release, and then apply the migrations with
// database.Migrate.
func openBeforeIssueResolved(t *testing.T) *store.Store {
	t.Helper()
	entries, err := os.ReadDir("../store/migrations")
	if err != nil {
		t.Fatalf("read the migrations directory: %v", err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number < firstIssueResolvedMigration && number > before {
			before = number
		}
	}
	if before == 0 {
		t.Fatalf("no migration sorts before %d", firstIssueResolvedMigration)
	}
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (openBeforeIssueResolved)", before), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
}

// TestIssueResolvedFillBackfillsPreMigrationRowsWhileWritesContinue seeds a database before
// issue_resolved's migrations exist (1,200 issues in trees four deep, with priorities, repositories
// and component attachments, more than two batches), holds an older transaction open across the
// migrations, and requires that the fill waits for it (it has not returned, and its record still
// reads not done); then it ends that transaction and runs live writes of every kind the triggers
// follow on another connection while the batched fill runs (moves, priorities and repositories
// set, attachments added and removed, new children), and requires the record done and zero census
// differences at the end.
//
// Not parallel: it reads the fill's log through the default logger, which a fill in another test of
// this package would write to as well.
//
// Negative control: a FillIssueResolved that skips its wait for the transactions older than the
// migration records itself done while oldTx is still open, and the test fails with
// `IssueResolvedFillDone = true while the pre-migration transaction was still open`.
func TestIssueResolvedFillBackfillsPreMigrationRowsWhileWritesContinue(t *testing.T) {
	ctx := context.Background()
	database := openBeforeIssueResolved(t)
	seedPriorityProject(t, database, "RFIL")
	execResolved(t, database, "seed 1200 pre-migration issues", `
		insert into issues (key, project_key, number, title, parent_key, priority, repo, created_by, rank)
		select 'RFIL-' || lpad(n::text, 4, '0'), 'RFIL', n, 'Pre-migration ' || n,
		       case when n <= 100 then null else 'RFIL-' || lpad(((n - 1) / 3)::text, 4, '0') end,
		       case when n % 7 = 0 then (n % 4)::smallint end,
		       case when n % 11 = 0 then 'acme/rfil-' || n end,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, 1200) n`)
	execResolved(t, database, "seed pre-migration attachments", `
		insert into issue_components (issue_key, mode, reason)
		select 'RFIL-' || lpad(n::text, 4, '0'), 'none', 'Pre-migration'
		from generate_series(1, 1200) n where n % 13 = 0`)

	oldConn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the pre-migration transaction: %v", err)
	}
	defer oldConn.Close(ctx)
	oldTx, err := oldConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pre-migration transaction: %v", err)
	}
	defer oldTx.Rollback(ctx)
	if _, err := oldTx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("assign an xid to the pre-migration transaction: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply issue_resolved's migrations: %v", err)
	}
	if done, err := database.IssueResolvedFillDone(ctx); err != nil || done {
		t.Fatalf("IssueResolvedFillDone = %t (%v) before the fill ran, want false", done, err)
	}

	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fillResult := make(chan error, 1)
	go func() {
		_, err := database.FillIssueResolved(ctx)
		fillResult <- err
	}()
	var returned bool
	var returnedErr error
	testwait.Eventually(t, "the fill to reach its wait for the pre-migration transaction, or to return", func() bool {
		for _, record := range records.Records() {
			if record.Message == issueResolvedFillWaitingLine {
				return true
			}
		}
		select {
		case returnedErr = <-fillResult:
			returned = true
			return true
		default:
			return false
		}
	})
	if done, err := database.IssueResolvedFillDone(ctx); err != nil || done {
		t.Fatalf("IssueResolvedFillDone = %t (%v) while the pre-migration transaction was still open, want false", done, err)
	}
	if returned {
		t.Fatalf("FillIssueResolved returned (%v) while the pre-migration transaction was still open", returnedErr)
	}

	if err := oldTx.Commit(ctx); err != nil {
		t.Fatalf("commit the pre-migration transaction: %v", err)
	}
	var writers sync.WaitGroup
	writeErrs := make(chan error, 1)
	writers.Add(1)
	go func() {
		defer writers.Done()
		for i := range 25 {
			moved := fmt.Sprintf("RFIL-%04d", 700+i)
			parent := fmt.Sprintf("RFIL-%04d", 1+(i%10))
			ancestor := fmt.Sprintf("RFIL-%04d", 11+i)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				writeErrs <- fmt.Errorf("begin live write %d: %w", i, err)
				return
			}
			statements := []struct {
				sql       string
				arguments []any
			}{
				{`update issues set parent_key = $1 where key = $2`, []any{parent, moved}},
				{`update issues set priority = $1, repo = $2 where key = $3`, []any{i % 4, fmt.Sprintf("acme/live-%d", i), ancestor}},
				{`insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Live') on conflict (issue_key) do nothing`, []any{parent}},
				{`delete from issue_components where issue_key = $1`, []any{fmt.Sprintf("RFIL-%04d", 13*(1+i))}},
				{`insert into issues (key, project_key, number, title, parent_key, created_by, rank)
					values ($1, 'RFIL', $2, 'Live child', $3, '{"kind":"user","id":"alice"}', $4)`,
					[]any{fmt.Sprintf("RFIL-%04d", 2000+i), 2000 + i, moved, fmt.Sprintf("%08d", 2000+i)}},
			}
			for _, statement := range statements {
				if _, err := tx.Exec(ctx, statement.sql, statement.arguments...); err != nil {
					_ = tx.Rollback(ctx)
					writeErrs <- fmt.Errorf("live write %d: %w", i, err)
					return
				}
			}
			if err := tx.Commit(ctx); err != nil {
				writeErrs <- fmt.Errorf("commit live write %d: %w", i, err)
				return
			}
		}
		writeErrs <- nil
	}()

	if err := testwait.Receive(t, "FillIssueResolved to finish", fillResult); err != nil {
		t.Fatalf("FillIssueResolved failed: %v", err)
	}
	writers.Wait()
	if err := <-writeErrs; err != nil {
		t.Fatalf("the concurrent live writer failed: %v", err)
	}
	if done, err := database.IssueResolvedFillDone(ctx); err != nil || !done {
		t.Fatalf("IssueResolvedFillDone = %t (%v) after the fill completed, want true", done, err)
	}
	report := requireIssueResolvedEqual(t, database, "after the fill with concurrent live writes")
	t.Logf("fill census: table=%d walk=%d md5=%s", report.TableCount, report.WalkCount, report.TableDigest)
	if report.TableCount < 1225 {
		t.Fatalf("issue_resolved holds %d rows after the fill, want one for each of the 1,225 issues", report.TableCount)
	}
}
