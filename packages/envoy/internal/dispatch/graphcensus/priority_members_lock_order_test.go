package graphcensus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lockOrderFiring is how a test fires the second transaction's deferred triggers before the
// commits. Each fires them in the order the commit fires them: a row's triggers in name order, so
// agent_activity_event_written_settled (kept_values_settle) runs before events_session_title on an
// event's row, and takes what it locks before that trigger waits for the lock. A firing that stops
// at a named trigger fires every trigger the commit fires before it as well, since none of them
// can be passed over at a commit.
type lockOrderFiring struct {
	name string
	all  bool
}

var lockOrderFirings = []lockOrderFiring{{name: "to_the_named_trigger"}, {name: "in_commit_order", all: true}}

// constraint is what the firing sets immediate: the triggers of upTo, which name in commit order
// each trigger up to the one the test names, or every deferred trigger.
func (f lockOrderFiring) constraint(upTo ...string) string {
	if f.all {
		return "all"
	}
	return strings.Join(upTo, ", ")
}

// eventTriggersToTitle are the deferred triggers an event's insert queues, in commit order, up to
// and including events_session_title.
var eventTriggersToTitle = []string{"agent_activity_event_written_settled", "events_issue_sessions_inserted", "events_session_title"}

const lockOrderSession = "ses_lock_order"

var lockOrderActor = model.Actor{
	Kind: "session", ID: lockOrderSession,
	Origin: &model.ActorOrigin{SessionTitle: "The lock-order session"},
}

func openLockOrderStore(t *testing.T, project, priority string) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedPriorityProject(t, database, project)
	createPriorityNode(t, database, priority)
	return database
}

func lockOrderMember(t *testing.T, database *store.Store, project string, number int, priority string) string {
	t.Helper()
	key := insertPriorityIssue(t, database, project, number, nil)
	writeAdvance(t, database, key, priority, true)
	return key
}

func beginLockOrder(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func lockOrderExec(t *testing.T, ctx context.Context, tx pgx.Tx, what, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func appendTitled(t *testing.T, ctx context.Context, tx pgx.Tx, issueKey, eventType string) {
	t.Helper()
	key := issueKey
	if _, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &key, Type: eventType, Actor: lockOrderActor, Payload: map[string]any{},
	}); err != nil {
		t.Fatalf("append %s to %s: %v", eventType, issueKey, err)
	}
}

func fireNow(t *testing.T, ctx context.Context, tx pgx.Tx, constraint string) {
	t.Helper()
	lockOrderExec(t, ctx, tx, "fire "+constraint, `set constraints `+constraint+` immediate`)
}

func fireBehind(t *testing.T, ctx context.Context, holder, waiter pgx.Tx, constraint string) func() error {
	t.Helper()
	fired := make(chan error, 1)
	go func() {
		_, err := waiter.Exec(ctx, `set constraints `+constraint+` immediate`)
		fired <- err
	}()
	answer, early := storetest.WaitForQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), fired)
	if early {
		t.Logf("%s ran without waiting for the other transaction", constraint)
		return func() error { return answer }
	}
	t.Logf("%s waits for a lock the other transaction holds", constraint)
	return func() error {
		select {
		case err := <-fired:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type lockOrderCommit struct {
	name   string
	tx     pgx.Tx
	before func() error
}

func commitAtOnce(t *testing.T, ctx context.Context, commits ...lockOrderCommit) {
	t.Helper()
	start := make(chan struct{})
	ended := make(chan error, len(commits))
	for _, commit := range commits {
		go func() {
			<-start
			if commit.before != nil {
				if err := commit.before(); err != nil {
					ended <- fmt.Errorf("%s, before its commit: %w", commit.name, err)
					return
				}
			}
			if err := commit.tx.Commit(ctx); err != nil {
				ended <- fmt.Errorf("%s, its commit: %w", commit.name, err)
				return
			}
			ended <- nil
		}()
	}
	close(start)
	var failed []string
	for range commits {
		if err := testwait.Receive(t, "the commits", ended); err != nil {
			failed = append(failed, err.Error())
		}
	}
	if len(failed) > 0 {
		t.Fatalf("the two transactions did not both commit: %s", strings.Join(failed, "; "))
	}
}

func requireSessionTitled(t *testing.T, database *store.Store) {
	t.Helper()
	var title string
	if err := database.Pool.QueryRow(context.Background(),
		`select title from session_titles where session_id = $1`, lockOrderSession).Scan(&title); err != nil {
		t.Fatalf("read the title of %s: %v", lockOrderSession, err)
	}
	if title != lockOrderActor.Origin.SessionTitle {
		t.Fatalf("session_titles holds %q for %s, want %q", title, lockOrderSession, lockOrderActor.Origin.SessionTitle)
	}
}

func TestAStatusPatchAndACommentOfOneSessionCommitAtOnce(t *testing.T) {
	t.Parallel()
	for _, firing := range lockOrderFirings {
		t.Run(firing.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openLockOrderStore(t, "LOCKA", "lock-a")
			patched := lockOrderMember(t, database, "LOCKA", 1, "lock-a")
			commented := lockOrderMember(t, database, "LOCKA", 2, "lock-a")

			patch := beginLockOrder(t, ctx, database)
			lockOrderExec(t, ctx, patch, "move the status", `update issues set status = 'in_progress', updated_at = now() where key = $1`, patched)
			appendTitled(t, ctx, patch, patched, "issue.updated")
			comment := beginLockOrder(t, ctx, database)
			appendTitled(t, ctx, comment, commented, "comment.created")

			fireNow(t, ctx, patch, "issues_priority_members_fields")
			commentFired := fireBehind(t, ctx, patch, comment, firing.constraint(eventTriggersToTitle...))
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the status patch", tx: patch},
				lockOrderCommit{name: "the comment", tx: comment, before: commentFired})

			requirePriorityMembersEqual(t, database, "after the patch and the comment")
			requireStoredFields(t, database, patched, 1, "the patched issue")
			requireStoredFields(t, database, commented, 1, "the commented issue")
			requireSessionTitled(t, database)
		})
	}
}

func TestAChildMadeUnderAMemberAndACommentOfOneSessionCommitAtOnce(t *testing.T) {
	t.Parallel()
	for _, firing := range lockOrderFirings {
		t.Run(firing.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openLockOrderStore(t, "LOCKB", "lock-b")
			parent := lockOrderMember(t, database, "LOCKB", 1, "lock-b")
			commented := lockOrderMember(t, database, "LOCKB", 2, "lock-b")

			made := beginLockOrder(t, ctx, database)
			child := insertIssue(t, ctx, made, "LOCKB", 3, &parent)
			appendTitled(t, ctx, made, child, "issue.created")
			comment := beginLockOrder(t, ctx, database)
			appendTitled(t, ctx, comment, commented, "comment.created")

			fireNow(t, ctx, made, "issues_priority_members_insert")
			commentFired := fireBehind(t, ctx, made, comment, firing.constraint(eventTriggersToTitle...))
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the child's making", tx: made},
				lockOrderCommit{name: "the comment", tx: comment, before: commentFired})

			requirePriorityMembersEqual(t, database, "after the child's making and the comment")
			requireStoredFields(t, database, child, 1, "the child")
			requireStoredFields(t, database, commented, 1, "the commented issue")
			requireSessionTitled(t, database)
		})
	}
}

func TestATransactionThatTakesTheLockSharedAndThenExclusiveTakesItExclusiveFirst(t *testing.T) {
	t.Parallel()
	for _, firing := range lockOrderFirings {
		t.Run("two_upgraders/"+firing.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openLockOrderStore(t, "LOCKC", "lock-c")
			moved := lockOrderMember(t, database, "LOCKC", 1, "lock-c")
			appended := lockOrderMember(t, database, "LOCKC", 2, "lock-c")
			reparented := insertPriorityIssue(t, database, "LOCKC", 3, nil)
			asserted := insertPriorityIssue(t, database, "LOCKC", 4, nil)

			first := beginLockOrder(t, ctx, database)
			lockOrderExec(t, ctx, first, "move the status", `update issues set status = 'in_progress' where key = $1`, moved)
			lockOrderExec(t, ctx, first, "move "+reparented+" under "+moved, `update issues set parent_key = $1 where key = $2`, moved, reparented)
			second := beginLockOrder(t, ctx, database)
			appendTitled(t, ctx, second, appended, "comment.created")
			if err := prioritystore.Advance(ctx, second, asserted, "lock-c", priorityMembersActor, time.Now().UTC()); err != nil {
				t.Fatalf("assert lock-c on %s: %v", asserted, err)
			}

			fireNow(t, ctx, first, "issues_priority_members_fields")
			secondFired := fireBehind(t, ctx, first, second, firing.constraint(slices.Concat(eventTriggersToTitle, []string{"issues_priority_members_pair"})...))
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the status move and reparent", tx: first},
				lockOrderCommit{name: "the append and assert", tx: second, before: secondFired})

			requirePriorityMembersEqual(t, database, "after the two transactions")
			requireStoredFields(t, database, moved, 1, "the moved issue")
			requireStoredFields(t, database, reparented, 1, "the reparented issue")
			requireStoredFields(t, database, asserted, 1, "the asserted issue")
		})
		t.Run("beside_a_title_holder/"+firing.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openLockOrderStore(t, "LOCKD", "lock-d")
			parent := lockOrderMember(t, database, "LOCKD", 1, "lock-d")
			commented := lockOrderMember(t, database, "LOCKD", 2, "lock-d")

			first := beginLockOrder(t, ctx, database)
			appendTitled(t, ctx, first, parent, "comment.created")
			child := insertIssue(t, ctx, first, "LOCKD", 3, &parent)
			comment := beginLockOrder(t, ctx, database)
			appendTitled(t, ctx, comment, commented, "comment.created")

			fireNow(t, ctx, first, strings.Join(eventTriggersToTitle, ", "))
			commentFired := fireBehind(t, ctx, first, comment, firing.constraint(eventTriggersToTitle...))
			commitAtOnce(t, ctx,
				lockOrderCommit{name: "the append and the child's making", tx: first},
				lockOrderCommit{name: "the comment", tx: comment, before: commentFired})

			requirePriorityMembersEqual(t, database, "after the two transactions")
			requireStoredFields(t, database, child, 1, "the child")
			requireStoredFields(t, database, commented, 1, "the commented issue")
			requireSessionTitled(t, database)
		})
	}
}
