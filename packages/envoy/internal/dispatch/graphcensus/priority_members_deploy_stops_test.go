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

type priorityMembersDeploy struct{ first, last int }

var priorityMembersDeploys = []priorityMembersDeploy{
	{first: 20261206010000, last: 20261206010103},
	{first: 20261206095642, last: 20261206095645},
}

var firstPriorityMembersDeployMigration = priorityMembersDeploys[0].first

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
		inADeploy := slices.ContainsFunc(priorityMembersDeploys, func(deploy priorityMembersDeploy) bool {
			return number >= deploy.first && number <= deploy.last
		})
		if inADeploy && !slices.Contains(stops, number) {
			stops = append(stops, number)
		}
	}
	slices.Sort(stops)
	return stops
}

type deployStop struct {
	database *store.Store
	triggers map[string]bool
}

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

func (s deployStop) fireNow(t *testing.T, ctx context.Context, tx pgx.Tx, constraint string) {
	t.Helper()
	if !s.triggers[constraint] {
		t.Logf("%s does not exist at this stop, so no event of it waits to fire", constraint)
		return
	}
	fireNow(t, ctx, tx, constraint)
}

func (s deployStop) fireBehind(t *testing.T, ctx context.Context, holder, waiter pgx.Tx, constraint string) func() error {
	t.Helper()
	if !s.triggers[constraint] {
		t.Logf("%s does not exist at this stop, so no event of it waits to fire", constraint)
		return nil
	}
	return fireBehind(t, ctx, holder, waiter, constraint)
}

func moveAppendAssert(t *testing.T, ctx context.Context, tx pgx.Tx, moved, asserted, priority string) {
	t.Helper()
	lockOrderExec(t, ctx, tx, "move the status of "+moved, `update issues set status = 'in_progress', updated_at = now() where key = $1`, moved)
	appendTitled(t, ctx, tx, moved, "issue.updated")
	if err := prioritystore.Advance(ctx, tx, asserted, priority, priorityMembersActor, time.Now().UTC()); err != nil {
		t.Fatalf("assert %s on %s: %v", priority, asserted, err)
	}
}

func moveAppendAttach(t *testing.T, ctx context.Context, tx pgx.Tx, moved, attached string) {
	t.Helper()
	lockOrderExec(t, ctx, tx, "move the status of "+moved, `update issues set status = 'in_progress', updated_at = now() where key = $1`, moved)
	appendTitled(t, ctx, tx, moved, "issue.updated")
	lockOrderExec(t, ctx, tx, "attach "+attached, `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Not architectural')`, attached)
}

type deployStopForm struct {
	name string
	run  func(t *testing.T, ctx context.Context, stop deployStop, project, priority string)
}

// TestTwoTransactionsOfOneSessionCommitAtOnceAtEveryStopOfTheDeploy migrates a database through
// each stop of the deploys in turn, from the version before the first deploy's first migration to
// the second's last (priorityMembersDeployStops: eleven stops, the stops after the concurrent builds
// of issues_in_flight and of priority_members_order included), and at each stop runs five forms of
// two transactions of one session, 55 cases in all, each committed at once behind one barrier with
// neither commit allowed to fail (no 40P01, no lock timeout). A deferred trigger the stop does not
// have yet queued no event, so its firing is skipped there.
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
//   - two_status_moves_that_attach: two transactions each move a member's status, append its event
//     and insert the issue_components row of another issue (moveAppendAttach), whose recompute of
//     issue_resolved takes the lock exclusive. The first fires its fields trigger, the second its
//     fields trigger behind it.
//
// From 20261206010101 on, events_session_title takes the lock before the title row and every
// trigger that takes the lock exclusive has its twin, so each first transaction holds the lock
// exclusive and the other waits for it holding nothing; before it, no trigger takes the lock shared
// and the title takes no lock. The rank trigger of 20261206095643 takes the lock shared, as the
// fields trigger does, and needs no twin. The forms run one after another at a stop: they share its
// database, whose one lock they are about.
//
// Negative control: the title's replacement moved out of 20261206010101, and the twins on
// priority_tuples and on issue_components out of 20261206010000 and 20261206010001, into a
// migration after 20261206010103, so that from 20261206010101 to 20261206010103 the triggers on
// issues take the lock shared while the title takes no lock and neither an assert nor an
// attachment marks a transaction. At after_20261206010101, after_20261206010102 and
// after_20261206010103 a_child_made_under_a_member_beside_a_comment, two_status_moves_that_assert,
// a_status_move_that_asserts_beside_a_status_patch and two_status_moves_that_attach each fail with
// SQLSTATE 40P01. A second control, the title's replacement in 20261206010100 rather than
// 20261206010101, fails an_append_then_a_child_made_under_a_member_beside_a_comment at
// after_20261206010100 with SQLSTATE 40P01: the title takes the lock shared before the twins on
// issues exist, and the recompute then asks for it exclusive. A third control, 20261206010001
// numbered after 20261206010103 (20261206010104), which takes its stop out of the list and leaves
// issue_components with no twin from 20261206010101 to 20261206010103, fails
// two_status_moves_that_attach at after_20261206010101, after_20261206010102 and
// after_20261206010103 with SQLSTATE 40P01: each transaction's fields trigger takes the lock
// shared, beside the other's, and its recompute of issue_resolved then asks for it exclusive.
func TestTwoTransactionsOfOneSessionCommitAtOnceAtEveryStopOfTheDeploy(t *testing.T) {
	t.Parallel()
	forms := []deployStopForm{
		{"a_child_made_under_a_member_beside_a_comment", func(t *testing.T, ctx context.Context, stop deployStop, project, priority string) {
			parent := lockOrderMember(t, stop.database, project, 1, priority)
			commented := lockOrderMember(t, stop.database, project, 2, priority)
			made := beginLockOrder(t, ctx, stop.database)
			child := insertIssue(t, ctx, made, project, 3, &parent)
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
			insertIssue(t, ctx, first, project, 3, &parent)
			comment := beginLockOrder(t, ctx, stop.database)
			appendTitled(t, ctx, comment, commented, "comment.created")

			stop.fireNow(t, ctx, first, "events_session_title")
			commentFired := stop.fireBehind(t, ctx, first, comment, "events_session_title")
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the append and the child's making", tx: first},
				lockOrderCommit{name: "the comment", tx: comment, before: commentFired})
		}},
		{"two_status_moves_that_attach", func(t *testing.T, ctx context.Context, stop deployStop, project, priority string) {
			movedFirst := lockOrderMember(t, stop.database, project, 1, priority)
			movedSecond := lockOrderMember(t, stop.database, project, 2, priority)
			attachedFirst := insertPriorityIssue(t, stop.database, project, 3, nil)
			attachedSecond := insertPriorityIssue(t, stop.database, project, 4, nil)
			first := beginLockOrder(t, ctx, stop.database)
			moveAppendAttach(t, ctx, first, movedFirst, attachedFirst)
			second := beginLockOrder(t, ctx, stop.database)
			moveAppendAttach(t, ctx, second, movedSecond, attachedSecond)

			stop.fireNow(t, ctx, first, "issues_priority_members_fields")
			secondFired := stop.fireBehind(t, ctx, first, second, "issues_priority_members_fields")
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the first status move and attachment", tx: first},
				lockOrderCommit{name: "the second status move and attachment", tx: second, before: secondFired})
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
