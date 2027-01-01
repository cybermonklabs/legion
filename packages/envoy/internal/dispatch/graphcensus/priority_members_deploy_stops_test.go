package graphcensus

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

const eventRecipientsMigration = "20261223090100_event_recipients"

func openDeployStop(t *testing.T, stop int) deployStop {
	t.Helper()
	ctx := context.Background()
	database := openBefore(t, firstPriorityMembersDeployMigration)
	if err := storetest.MigrateThrough(ctx, database, stop); err != nil {
		t.Fatalf("migrate through %d: %v", stop, err)
	}
	// The broker needs these tables; their migration changes none of this stop's tables or triggers.
	recipientTables, err := fs.ReadFile(store.Migrations(), "migrations/"+eventRecipientsMigration+".up.sql")
	if err != nil {
		t.Fatalf("read %s: %v", eventRecipientsMigration, err)
	}
	if err := storetest.RunScript(ctx, database.Pool, string(recipientTables)); err != nil {
		t.Fatalf("apply %s at the stop %d: %v", eventRecipientsMigration, stop, err)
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
	appendTitled(t, ctx, tx, moved, "comment.created")
	if err := prioritystore.Advance(ctx, tx, asserted, priority, priorityMembersActor, time.Now().UTC()); err != nil {
		t.Fatalf("assert %s on %s: %v", priority, asserted, err)
	}
}

func moveAppendAttach(t *testing.T, ctx context.Context, tx pgx.Tx, moved, attached string) {
	t.Helper()
	lockOrderExec(t, ctx, tx, "move the status of "+moved, `update issues set status = 'in_progress', updated_at = now() where key = $1`, moved)
	appendTitled(t, ctx, tx, moved, "comment.created")
	lockOrderExec(t, ctx, tx, "attach "+attached, `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Not architectural')`, attached)
}

type deployStopForm struct {
	name string
	run  func(t *testing.T, ctx context.Context, stop deployStop, project, priority string)
}

func TestTwoTransactionsOfOneSessionCommitAtOnceAtEveryStopOfTheDeploy(t *testing.T) {
	t.Parallel()
	forms := []deployStopForm{
		{"a_child_made_under_a_member_beside_a_comment", func(t *testing.T, ctx context.Context, stop deployStop, project, priority string) {
			parent := lockOrderMember(t, stop.database, project, 1, priority)
			commented := lockOrderMember(t, stop.database, project, 2, priority)
			made := beginLockOrder(t, ctx, stop.database)
			child := insertIssue(t, ctx, made, project, 3, &parent)
			appendTitled(t, ctx, made, child, "comment.created")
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
			appendTitled(t, ctx, patch, patched, "comment.created")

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
