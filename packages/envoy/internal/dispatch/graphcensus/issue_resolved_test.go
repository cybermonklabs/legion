package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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
// An event append's update of issues queues none of issue_resolved's triggers (under REPEATABLE
// READ, setting its update trigger immediate raises nothing; its commit there is refused by
// issues_priority_members_pair, which every event append fires), while a priority write under
// REPEATABLE READ is refused naming READ COMMITTED. Last, the two writes no route makes and a
// direct write can: an attachment's row moved to another issue (the trigger on
// an update of issue_components.issue_key), and an issue's delete, which takes the issue's row
// (issue_resolved's key, on delete cascade) and leaves the rows of the issues above it.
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

	// 9. An event append's update of issues names none of the four columns issue_resolved's update
	// trigger follows, so it queues none of its triggers: under REPEATABLE READ, setting that trigger
	// immediate, which would fire a queued one at once and be refused, raises nothing. The update
	// moves last_seq, so it fires issues_priority_members_pair (20261206010101), and its commit
	// there is refused naming that trigger. A priority write there is refused at its commit, naming
	// READ COMMITTED.
	var pgErr *pgconn.PgError
	eventTx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable-read event update: %v", err)
	}
	if _, err := eventTx.Exec(ctx, `update issues set last_seq = last_seq + 1, last_event_at = now(), updated_at = now() where key = $1`, root); err != nil {
		_ = eventTx.Rollback(ctx)
		t.Fatalf("an event's update under REPEATABLE READ: %v", err)
	}
	if _, err := eventTx.Exec(ctx, `set constraints issues_issue_resolved_update immediate`); err != nil {
		_ = eventTx.Rollback(ctx)
		t.Fatalf("fire issue_resolved's update trigger at once after an event's update under REPEATABLE READ (the update queued it): %v", err)
	}
	err = eventTx.Commit(ctx)
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" || !strings.Contains(err.Error(), "issues_priority_members_pair") {
		t.Fatalf("commit an event's update under REPEATABLE READ = %v, want SQLSTATE 55000 from issues_priority_members_pair", err)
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
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit a priority write under REPEATABLE READ = %v, want SQLSTATE 55000 naming READ COMMITTED", err)
	}
	requireIssueResolvedEqual(t, database, "after the refused REPEATABLE READ priority write")

	// 10. An attachment's row moved to another issue: the root's row moved to the child makes the
	// child the owner of its subtree and leaves the root with none.
	execResolved(t, database, "move the root's attachment to the child", `update issue_components set issue_key = $1 where issue_key = $2`, child, root)
	requireIssueResolvedEqual(t, database, "after the root's attachment moved to the child")
	requireResolved(t, database, "after the root's attachment moved to the child", leaf, resolvedRow{repo: "acme/res-root", priority: "1", source: root, owner: child})
	requireResolved(t, database, "after the root's attachment moved to the child", root, resolvedRow{repo: "acme/res-root", priority: "1"})

	// 11. An issue's delete takes its row and leaves the rows of the issues above it.
	execResolved(t, database, "delete the leaf", `delete from issues where key = $1`, leaf)
	requireIssueResolvedEqual(t, database, "after the leaf's delete")
	if row := readResolvedRow(t, database, leaf); row.present {
		t.Fatalf("after the leaf's delete: issue_resolved holds %s's row %+v, want none", leaf, row)
	}
	requireResolved(t, database, "after the leaf's delete", grandchild, resolvedRow{repo: "acme/res-root", priority: "1", source: root, owner: child})
}

// TestTheCensusNamesAnIssueResolvedRowThatDiffersFromTheWalk holds CensusIssueResolved, the oracle
// of every test of issue_resolved in this package and of the two-build suite's, to refusing a table
// that is not the walks, and to naming each row that differs with its own side's values. A priority
// written into a row and held by no source is a difference in each direction: the table's row with
// the written priority and the walk's with the priority the chain resolves. So are a row's
// ancestors set null, as a row stored before 20261208100000_issue_resolved_ancestors holds them
// until the ancestry fill writes them: null is unknown, never the walk's chain. A recompute of that
// row writes the chain, since the row it would write differs from the stored one in its ancestors
// alone. A row taken out of the table is a difference of the walk alone. A census that read no
// difference whatever the table held would let each of those tests pass over a projection that its
// triggers no longer keep.
//
// Negative controls: a census that leaves ancestors out of its comparison reads the null row as
// equal and fails with `want it to refuse with the table's row {... Ancestors:} and the walk's
// {... Ancestors:{RCEN-1}}`; a recompute whose write-only-a-changed-row comparison leaves ancestors
// out leaves the null row as it is, and the test fails at `after the child's null ancestors are
// recomputed: issue_resolved disagrees with the walk`.
func TestTheCensusNamesAnIssueResolvedRowThatDiffersFromTheWalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "RCEN")
	root := insertPriorityIssue(t, database, "RCEN", 1, nil)
	child := insertPriorityIssue(t, database, "RCEN", 2, &root)
	execResolved(t, database, "set the root's repository and priority", `update issues set repo = 'acme/rcen', priority = 1 where key = $1`, root)
	requireIssueResolvedEqual(t, database, "after the root's repository and priority")

	census := func(stage string) (*IssueResolvedReport, string) {
		t.Helper()
		report, err := CensusIssueResolved(ctx, database)
		if err != nil {
			t.Fatalf("%s: take the census: %v", stage, err)
		}
		var lines strings.Builder
		report.Write(&lines)
		return report, lines.String()
	}
	walked := IssueResolvedRow{IssueKey: child, Repo: "acme/rcen", Priority: "1", PrioritySource: root, Ancestors: "{" + root + "}"}

	const written = "after a priority no source holds is written into the child's row"
	execResolved(t, database, "write a priority no source holds into the child's row", `update issue_resolved set priority = 3, priority_source = null where issue_key = $1`, child)
	report, lines := census(written)
	stored := IssueResolvedRow{IssueKey: child, Repo: "acme/rcen", Priority: "3", Ancestors: "{" + root + "}"}
	if report.Equal() || report.OnlyInTable != 1 || report.OnlyInWalk != 1 ||
		!slices.Equal(report.ReportedOnlyInTable, []IssueResolvedRow{stored}) ||
		!slices.Equal(report.ReportedOnlyInWalk, []IssueResolvedRow{walked}) ||
		!strings.Contains(lines, "census: issue_resolved REFUSED (2 difference(s))\n") {
		t.Fatalf("%s, the census reads:\n%swant it to refuse with the table's row %+v and the walk's %+v", written, lines, stored, walked)
	}
	t.Logf("%s:\n%s", written, lines)
	execResolved(t, database, "recompute the child's row", `select public.issue_resolved_recompute(array[$1::text], false)`, child)
	requireIssueResolvedEqual(t, database, "after the child's row is recomputed")

	const unfilled = "after the child's ancestors are set null, as a row stored before the ancestry migration holds them"
	execResolved(t, database, "set the child's ancestors null", `update issue_resolved set ancestors = null where issue_key = $1`, child)
	report, lines = census(unfilled)
	unknown := walked
	unknown.Ancestors = ""
	if report.Equal() || report.OnlyInTable != 1 || report.OnlyInWalk != 1 ||
		!slices.Equal(report.ReportedOnlyInTable, []IssueResolvedRow{unknown}) ||
		!slices.Equal(report.ReportedOnlyInWalk, []IssueResolvedRow{walked}) ||
		!strings.Contains(lines, "census: issue_resolved REFUSED (2 difference(s))\n") {
		t.Fatalf("%s, the census reads:\n%swant it to refuse with the table's row %+v and the walk's %+v", unfilled, lines, unknown, walked)
	}
	t.Logf("%s:\n%s", unfilled, lines)
	execResolved(t, database, "recompute the child's row over its null ancestors", `select public.issue_resolved_recompute(array[$1::text], false)`, child)
	requireIssueResolvedEqual(t, database, "after the child's null ancestors are recomputed")

	const removed = "after the child's row is taken out of the table"
	execResolved(t, database, "take the child's row out of the table", `delete from issue_resolved where issue_key = $1`, child)
	report, lines = census(removed)
	if report.Equal() || report.OnlyInTable != 0 || report.OnlyInWalk != 1 ||
		!slices.Equal(report.ReportedOnlyInWalk, []IssueResolvedRow{walked}) ||
		!strings.Contains(lines, "census: issue_resolved REFUSED (1 difference(s))\n") {
		t.Fatalf("%s, the census reads:\n%swant it to refuse with the walk's row %+v alone", removed, lines, walked)
	}
	t.Logf("%s:\n%s", removed, lines)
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
	database := storetest.Open(t)
	seedPriorityProject(t, database, "RCON")
	raceMoveAgainstAncestorWrite(t, database, "RCON",
		[]racedWrite{{"ancestor", func(ctx context.Context, tx pgx.Tx, round racedRound) error {
			if _, err := tx.Exec(ctx, `update issues set repo = $1, priority = 2 where key = $2`, "acme/"+round.priority, round.ancestor); err != nil {
				return fmt.Errorf("write the ancestor's repository and priority: %w", err)
			}
			if _, err := tx.Exec(ctx, `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Concurrent')`, round.ancestor); err != nil {
				return fmt.Errorf("attach the ancestor: %w", err)
			}
			if err := prioritystore.Advance(ctx, tx, round.ancestor, round.priority, priorityMembersActor, time.Now().UTC()); err != nil {
				return fmt.Errorf("assert %s on the ancestor: %w", round.priority, err)
			}
			return nil
		}}},
		[]racedOrder{
			{"move_first", []string{"move", "ancestor"}},
			{"ancestor_first", []string{"ancestor", "move"}},
		},
		func(t *testing.T, round racedRound, stage string) {
			requireIssueResolvedEqual(t, database, stage)
			requirePriorityMembersEqual(t, database, stage)
			requireResolved(t, database, stage, round.y, resolvedRow{repo: "acme/" + round.priority, priority: "2", source: round.ancestor, owner: round.ancestor})
		})
}

// firstIssueResolvedMigration is the first of issue_resolved's three migrations, 20261205103100
// to 20261205103102.
const firstIssueResolvedMigration = 20261205103100

// issueResolvedFillWaitingLine is the line FillIssueResolved logs once, when it begins to wait for
// the transactions older than the migration: the text of the store package's constant of the same
// name.
const issueResolvedFillWaitingLine = "dispatch: the issue_resolved fill is waiting for transactions older than the migration"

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
// `IssueResolvedFillDone = true while the pre-migration transaction was still open, want false`.
func TestIssueResolvedFillBackfillsPreMigrationRowsWhileWritesContinue(t *testing.T) {
	database := openBefore(t, firstIssueResolvedMigration, "openBeforeIssueResolved")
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

	fillWhileWritesContinue(t, database, fillRace{
		name:        "IssueResolvedFill",
		fill:        (*store.Store).FillIssueResolved,
		done:        (*store.Store).IssueResolvedFillDone,
		waitingLine: issueResolvedFillWaitingLine,
	}, func(ctx context.Context, tx pgx.Tx, i int) error {
		moved := fmt.Sprintf("RFIL-%04d", 700+i)
		parent := fmt.Sprintf("RFIL-%04d", 1+(i%10))
		ancestor := fmt.Sprintf("RFIL-%04d", 11+i)
		for _, statement := range []struct {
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
		} {
			if _, err := tx.Exec(ctx, statement.sql, statement.arguments...); err != nil {
				return fmt.Errorf("live write %d: %w", i, err)
			}
		}
		return nil
	})

	report := requireIssueResolvedEqual(t, database, "after the fill with concurrent live writes")
	t.Logf("fill census: table=%d walk=%d md5=%s", report.TableCount, report.WalkCount, report.TableDigest)
	if report.TableCount < 1225 {
		t.Fatalf("issue_resolved holds %d rows after the fill, want one for each of the 1,225 issues", report.TableCount)
	}
}
