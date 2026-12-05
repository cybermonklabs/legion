package graphcensus

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The stops of the deploy of the stored fields of priority_members and of the lock's order. The
// runner commits each migration in its own transaction, in version order, and the release before
// serves the whole time (cmd/dispatch/README.md, "Database migrations"), so the schema after each
// migration's commit is one that writes run on until the next migration commits. No such stop may
// let two transactions of one session deadlock on priority_members_lock and the session's title
// row.

// firstPriorityMembersDeployMigration and lastPriorityMembersDeployMigration are the first and the
// last migration of that deploy: the twin on priority_tuples (20261205101959), then the stored
// fields, their triggers with the title's lock, the fields fill's progress row and the in-flight
// index (20261205102000 to 20261205102003).
const (
	firstPriorityMembersDeployMigration = 20261205101959
	lastPriorityMembersDeployMigration  = 20261205102003
)

// priorityMembersDeployStops are the versions a database stands at during the deploy: the version
// before its first migration (versionBefore) and each of its migrations, in version order, as the
// store package's migration files number them.
func priorityMembersDeployStops(t *testing.T) []int {
	t.Helper()
	entries, err := os.ReadDir("../store/migrations")
	if err != nil {
		t.Fatalf("read the migrations directory: %v", err)
	}
	stops := []int{versionBefore(t, firstPriorityMembersDeployMigration)}
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number >= firstPriorityMembersDeployMigration && number <= lastPriorityMembersDeployMigration &&
			!slices.Contains(stops, number) {
			stops = append(stops, number)
		}
	}
	slices.Sort(stops)
	return stops
}

// deployStop is a store migrated through one stop and no further, and the triggers its schema has.
type deployStop struct {
	database *store.Store
	triggers map[string]bool
}

// openDeployStop is a clone of the template through the version before the deploy (openBefore),
// which this tree's runner then migrates through stop, each migration as a deploy applies it.
func openDeployStop(t *testing.T, stop int) deployStop {
	t.Helper()
	ctx := context.Background()
	database := openBefore(t, firstPriorityMembersDeployMigration, "TestTwoTransactionsOfOneSessionCommitAtOnceAtEveryStopOfTheDeploy")
	if err := database.MigrateThrough(ctx, stop); err != nil {
		t.Fatalf("migrate through %d: %v", stop, err)
	}
	rows, err := database.Pool.Query(ctx, `
		select t.tgname
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace`)
	if err != nil {
		t.Fatalf("read the triggers through %d: %v", stop, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the triggers through %d: %v", stop, err)
	}
	triggers := make(map[string]bool, len(names))
	for _, name := range names {
		triggers[name] = true
	}
	return deployStop{database: database, triggers: triggers}
}

// fireNow fires the pending events of one deferred constraint trigger of tx at once, where the
// stop has that trigger. Where it does not, no write queued an event of it, and the step is logged
// and skipped.
func (s deployStop) fireNow(t *testing.T, ctx context.Context, tx pgx.Tx, constraint string) {
	t.Helper()
	if !s.triggers[constraint] {
		t.Logf("%s does not exist at this stop, so no event of it waits to fire", constraint)
		return
	}
	fireNow(t, ctx, tx, constraint)
}

// fireBehind is fireBehind where the stop has the trigger, and nil, nothing to wait for before the
// commit, where it does not.
func (s deployStop) fireBehind(t *testing.T, ctx context.Context, holder, waiter pgx.Tx, constraint string) func() error {
	t.Helper()
	if !s.triggers[constraint] {
		t.Logf("%s does not exist at this stop, so no event of it waits to fire", constraint)
		return nil
	}
	return fireBehind(t, ctx, holder, waiter, constraint)
}

// makeChildUnder inserts the issue number of project under parent in tx, as POST /api/v1/issues
// does for a child, and answers its key.
func makeChildUnder(t *testing.T, ctx context.Context, tx pgx.Tx, project string, number int, parent string) string {
	t.Helper()
	key := fmt.Sprintf("%s-%d", project, number)
	lockOrderExec(t, ctx, tx, "make "+key+" under "+parent, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ($1, $2, $3, 'Made under a member', $4, '{"kind":"user","id":"alice"}', $5)`,
		key, project, number, parent, fmt.Sprintf("%08d", number))
	return key
}

// moveAppendAssert moves moved's status and appends its event, as PATCH /api/v1/issues/{key}
// does, and then asserts priority on asserted, in tx. The event's insert comes before the assert,
// whose twin marks the transaction: the order in which a title that took the lock at the insert
// would take it shared. events_session_title is deferred, so at the commit it reads the mark the
// later write set (cmd/dispatch/README.md, the paragraphs of the lock of priority_members).
func moveAppendAssert(t *testing.T, ctx context.Context, tx pgx.Tx, moved, asserted, priority string) {
	t.Helper()
	lockOrderExec(t, ctx, tx, "move the status of "+moved, `update issues set status = 'in_progress', updated_at = now() where key = $1`, moved)
	appendTitled(t, ctx, tx, moved, "issue.updated")
	if err := prioritystore.Advance(ctx, tx, asserted, priority, priorityMembersActor, time.Now().UTC()); err != nil {
		t.Fatalf("assert %s on %s: %v", priority, asserted, err)
	}
}

// deployStopForm is one two-session form: run seeds its rows in project, under priority, holds its
// two transactions open with the form's writes, fires their deferred triggers in the order that
// deadlocks where the lock's order is broken, and commits both at once (commitAtOnce).
type deployStopForm struct {
	name string
	run  func(t *testing.T, ctx context.Context, stop deployStop, project, priority string)
}

// TestTwoTransactionsOfOneSessionCommitAtOnceAtEveryStopOfTheDeploy migrates a database through
// each stop of the deploy in turn, from the version before its first migration to its last
// (priorityMembersDeployStops), the stop after the concurrent build of issues_in_flight included,
// and at each stop runs four forms of two transactions of one session, each committed at once
// behind one barrier with neither commit allowed to fail (no 40P01, no lock timeout). A deferred
// trigger the stop does not have yet queued no event, so its firing is skipped there.
//
//   - a_child_made_under_a_member_beside_a_comment: one transaction makes an issue under a member
//     and appends its issue.created event, as POST /api/v1/issues does, beside a comment of the
//     same session on another issue. The first fires its recompute (exclusive); the comment then
//     fires its title trigger.
//   - two_status_moves_that_assert: two transactions each move a member's status, append its event
//     and assert the priority on another issue (moveAppendAssert). The first fires its fields
//     trigger, the second its fields trigger behind it.
//   - a_status_move_that_asserts_beside_a_status_patch: the first as above fires its fields trigger
//     and then its title trigger, which takes the session's title row; a status patch of the same
//     session on another member then fires its fields trigger behind it.
//   - an_append_then_a_child_made_under_a_member_beside_a_comment: one transaction appends an event
//     to a member and then makes an issue under it, so its title trigger is queued before its
//     recompute, beside a comment of the same session. The first fires its title trigger; the
//     comment then fires its own.
//
// From 20261205102001 on, events_session_title takes the lock before the title row and every
// trigger that takes the lock exclusive has its twin, so each first transaction holds the lock
// exclusive and the other waits for it holding nothing; before it, no trigger takes the lock shared
// and the title takes no lock. The forms run one after another at a stop: they share its database,
// whose one lock they are about.
//
// Negative control: the migrations as cybermonklabs/legion#7266 stood at e1d112a0, where
// 20261205102001 creates the triggers that take the lock shared and 20261205204952, after the
// in-flight index, replaces the title and twins priority_tuples. At after_20261205102001,
// after_20261205102002 and after_20261205102003 a_child_made_under_a_member_beside_a_comment,
// two_status_moves_that_assert and a_status_move_that_asserts_beside_a_status_patch each fail with
// SQLSTATE 40P01. A second control, the title's replacement in 20261205102000 rather than
// 20261205102001, fails an_append_then_a_child_made_under_a_member_beside_a_comment at
// after_20261205102000 with SQLSTATE 40P01: the title takes the lock shared before the twins on
// issues exist, and the recompute then asks for it exclusive.
func TestTwoTransactionsOfOneSessionCommitAtOnceAtEveryStopOfTheDeploy(t *testing.T) {
	t.Parallel()
	forms := []deployStopForm{
		{"a_child_made_under_a_member_beside_a_comment", func(t *testing.T, ctx context.Context, stop deployStop, project, priority string) {
			parent := lockOrderMember(t, stop.database, project, 1, priority)
			commented := lockOrderMember(t, stop.database, project, 2, priority)
			made := beginLockOrder(t, ctx, stop.database)
			child := makeChildUnder(t, ctx, made, project, 3, parent)
			appendTitled(t, ctx, made, child, "issue.created")
			comment := beginLockOrder(t, ctx, stop.database)
			appendTitled(t, ctx, comment, commented, "comment.created")

			stop.fireNow(t, ctx, made, "issues_priority_members_insert")
			commentFired := stop.fireBehind(t, ctx, made, comment, "events_session_title")
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the child's making", tx: made},
				lockOrderCommit{name: "the comment", tx: comment, before: commentFired})
		}},
		{"two_status_moves_that_assert", func(t *testing.T, ctx context.Context, stop deployStop, project, priority string) {
			movedFirst := lockOrderMember(t, stop.database, project, 1, priority)
			movedSecond := lockOrderMember(t, stop.database, project, 2, priority)
			assertedFirst := insertPriorityIssue(t, stop.database, project, 3, nil)
			assertedSecond := insertPriorityIssue(t, stop.database, project, 4, nil)
			first := beginLockOrder(t, ctx, stop.database)
			moveAppendAssert(t, ctx, first, movedFirst, assertedFirst, priority)
			second := beginLockOrder(t, ctx, stop.database)
			moveAppendAssert(t, ctx, second, movedSecond, assertedSecond, priority)

			stop.fireNow(t, ctx, first, "issues_priority_members_fields")
			secondFired := stop.fireBehind(t, ctx, first, second, "issues_priority_members_fields")
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the first status move and assert", tx: first},
				lockOrderCommit{name: "the second status move and assert", tx: second, before: secondFired})
		}},
		{"a_status_move_that_asserts_beside_a_status_patch", func(t *testing.T, ctx context.Context, stop deployStop, project, priority string) {
			moved := lockOrderMember(t, stop.database, project, 1, priority)
			patched := lockOrderMember(t, stop.database, project, 2, priority)
			asserted := insertPriorityIssue(t, stop.database, project, 3, nil)
			first := beginLockOrder(t, ctx, stop.database)
			moveAppendAssert(t, ctx, first, moved, asserted, priority)
			patch := beginLockOrder(t, ctx, stop.database)
			lockOrderExec(t, ctx, patch, "move the status of "+patched, `update issues set status = 'in_progress', updated_at = now() where key = $1`, patched)
			appendTitled(t, ctx, patch, patched, "issue.updated")

			stop.fireNow(t, ctx, first, "issues_priority_members_fields")
			stop.fireNow(t, ctx, first, "events_session_title")
			patchFired := stop.fireBehind(t, ctx, first, patch, "issues_priority_members_fields")
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the status move and assert", tx: first},
				lockOrderCommit{name: "the status patch", tx: patch, before: patchFired})
		}},
		{"an_append_then_a_child_made_under_a_member_beside_a_comment", func(t *testing.T, ctx context.Context, stop deployStop, project, priority string) {
			parent := lockOrderMember(t, stop.database, project, 1, priority)
			commented := lockOrderMember(t, stop.database, project, 2, priority)
			first := beginLockOrder(t, ctx, stop.database)
			appendTitled(t, ctx, first, parent, "comment.created")
			makeChildUnder(t, ctx, first, project, 3, parent)
			comment := beginLockOrder(t, ctx, stop.database)
			appendTitled(t, ctx, comment, commented, "comment.created")

			stop.fireNow(t, ctx, first, "events_session_title")
			commentFired := stop.fireBehind(t, ctx, first, comment, "events_session_title")
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the append and the child's making", tx: first},
				lockOrderCommit{name: "the comment", tx: comment, before: commentFired})
		}},
	}
	for _, version := range priorityMembersDeployStops(t) {
		t.Run(fmt.Sprintf("after_%d", version), func(t *testing.T) {
			t.Parallel()
			stop := openDeployStop(t, version)
			for at, form := range forms {
				t.Run(form.name, func(t *testing.T) {
					ctx := testwait.Context(t)
					project := fmt.Sprintf("STOP%c", 'A'+at)
					priority := fmt.Sprintf("stop-%c", 'a'+at)
					seedPriorityProject(t, stop.database, project)
					createPriorityNode(t, stop.database, priority)
					form.run(t, ctx, stop, project, priority)
					requireSessionTitled(t, stop.database)
				})
			}
		})
	}
}
