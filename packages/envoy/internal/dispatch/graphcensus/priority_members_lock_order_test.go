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

// Two transactions that write what priority_members follows, held open and committed at once
// (store/migrations/20261206010101_priority_members_fields_trigger.up.sql, the lock commentary, and
// 20261218171501_agent_activity.up.sql, kept_values_settle, for the kept rows).
// Each test fires deferred triggers of each transaction with `set constraints … immediate`, so
// that one of them holds priority_members_lock when a trigger of the other asks for it, and then
// commits both at once behind one barrier. Both commits must succeed, and the census of
// priority_members then reads no difference from the walk. Each test runs under both
// lockOrderFirings: the second transaction fires its deferred triggers in the order its commit
// fires them up to the trigger the test names, or all of them. What each test holds:
//
//   - TestAStatusPatchAndACommentOfOneSessionCommitAtOnce: a status patch and a comment of one
//     session on two issues. The triggers of both take the lock shared, beside each other, and the
//     comment's kept_values_settle and title trigger take it before the session's agent_activity
//     and title rows, so the patch waits for those rows while the comment waits for nothing the
//     patch holds.
//   - TestAChildMadeUnderAMemberAndACommentOfOneSessionCommitAtOnce: a child made under a member
//     and a comment of one session on two issues. The child's recompute holds the lock exclusive,
//     and the comment's kept_values_settle and title trigger each wait for it before they lock the
//     session's agent_activity row or its title row, so the comment holds nothing the child's
//     transaction waits for.
//   - TestATransactionThatTakesTheLockSharedAndThenExclusiveTakesItExclusiveFirst: transactions
//     that queue a trigger that takes the lock shared and then one that takes it exclusive. The
//     later trigger's twin marks the transaction, so the first trigger takes the lock exclusive and
//     no commit asks to raise a shared hold.
//
// Each test's own comment names its negative control: the change of the schema under which its
// order deadlocks.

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

// lockOrderSession is the one session every event of these tests is written by. Each event stamps
// a title, so its insert fires events_session_title, which upserts this session's row.
const lockOrderSession = "ses_lock_order"

var lockOrderActor = model.Actor{
	Kind: "session", ID: lockOrderSession,
	Origin: &model.ActorOrigin{SessionTitle: "The lock-order session"},
}

// openLockOrderStore is a store of the test's own with project and one live priority, both named
// for the test.
func openLockOrderStore(t *testing.T, project, priority string) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedPriorityProject(t, database, project)
	createPriorityNode(t, database, priority)
	return database
}

// lockOrderMember is a new issue of project that states priority itself, so priority_members holds
// its row before the test's transactions begin.
func lockOrderMember(t *testing.T, database *store.Store, project string, number int, priority string) string {
	t.Helper()
	key := insertPriorityIssue(t, database, project, number, nil)
	writeAdvance(t, database, key, priority, true)
	return key
}

// beginLockOrder opens one of the two transactions, rolled back when the test ends unless it
// committed.
func beginLockOrder(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// lockOrderExec runs one statement of a transaction, failing the test on its error.
func lockOrderExec(t *testing.T, ctx context.Context, tx pgx.Tx, what, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// appendTitled appends an event of lockOrderSession to issueKey through the broker, as every
// server path appends one: the event's insert and then the update of its issue, in one statement.
func appendTitled(t *testing.T, ctx context.Context, tx pgx.Tx, issueKey, eventType string) {
	t.Helper()
	key := issueKey
	if _, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &key, Type: eventType, Actor: lockOrderActor, Payload: map[string]any{},
	}); err != nil {
		t.Fatalf("append %s to %s: %v", eventType, issueKey, err)
	}
}

// fireNow fires the pending events of one deferred constraint trigger of tx at once.
func fireNow(t *testing.T, ctx context.Context, tx pgx.Tx, constraint string) {
	t.Helper()
	lockOrderExec(t, ctx, tx, "fire "+constraint, `set constraints `+constraint+` immediate`)
}

// fireBehind fires the pending events of one deferred constraint trigger of waiter on a goroutine
// of its own, and returns once they have run or once waiter queues behind a lock holder holds. The
// wait that waits for the firing's end is the caller's to run before it commits waiter.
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

// lockOrderCommit is one of the transactions commitAtOnce commits: before, where not nil, is what
// it waits for before its commit.
type lockOrderCommit struct {
	name   string
	tx     pgx.Tx
	before func() error
}

// commitAtOnce commits every transaction at once, behind one barrier, and fails the test naming
// each one whose wait or commit failed.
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

// requireSessionTitled stops the test unless session_titles holds the session's row.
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

// TestAStatusPatchAndACommentOfOneSessionCommitAtOnce commits at once a status patch of one issue
// and a comment of the same session on another issue, in an order that deadlocks under its
// negative control. The patch moves its issue's status and appends its event, as
// PATCH /api/v1/issues/{key} does (api/issue_patch.go), so its fields trigger is queued before its
// event's triggers; the comment appends its event, whose triggers are queued before its pair
// trigger. The patch fires its fields trigger, which takes priority_members_lock; the comment then
// fires its event's triggers in commit order: kept_values_settle takes the lock, shared beside the
// patch's, before it locks the session's agent_activity row, and events_session_title takes the
// session's title row. Then both commit: the patch's settle waits for the agent_activity row until
// the comment, whose pair trigger already holds the lock, commits.
//
// Negative control: priority_members_lock_shared taking the lock exclusive, and kept_values_settle
// and events_session_title taking no lock before their rows: the comment locks both rows, the
// patch holds the lock and its settle waits for the agent_activity row, the comment's pair trigger
// waits for the lock, and one commit fails with SQLSTATE 40P01.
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

// TestAChildMadeUnderAMemberAndACommentOfOneSessionCommitAtOnce commits at once a transaction that
// makes an issue under a member issue and appends the new issue's event, and a comment of the same
// session on another issue. The insert queues the recompute (issues_priority_members_insert)
// before the event's triggers. The first fires its recompute, which takes priority_members_lock
// exclusive; the comment then fires its event's triggers in commit order, whose first,
// kept_values_settle, waits for the lock before it locks the session's agent_activity row, and
// whose events_session_title takes the lock before the session's title row. Then both commit: the
// first takes those rows, which no one holds, and commits, and the comment's triggers take the
// lock and the rows after it.
//
// Negative control: kept_values_settle with no priority_members_lock_shared before its first kept
// row: the comment's settle locks the session's agent_activity row, its title trigger waits for the
// lock, the first transaction's settle waits for that row, and one commit fails with SQLSTATE
// 40P01.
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

// TestATransactionThatTakesTheLockSharedAndThenExclusiveTakesItExclusiveFirst commits at once
// transactions whose first trigger at the commit takes priority_members_lock shared and a later one
// exclusive. Each write that queues the later trigger fires its immediate twin, which marks the
// transaction, so the first trigger takes the lock exclusive and no later one asks to raise it.
//
//   - two_upgraders: one transaction moves an issue's status and then moves another issue under it
//     (issues_priority_members_fields, then issues_priority_members_parent), and one appends an
//     event to an issue and then asserts a priority on another (its event's kept_values_settle and
//     issues_priority_members_pair, then priority_tuples_priority_members). Each fires its triggers
//     up to its first that takes the lock; the second waits for the first's exclusive hold, and
//     both commit one after the other.
//   - beside_a_title_holder: one transaction appends an event of the session and then makes an
//     issue under a member (its event's kept_values_settle and events_session_title, then
//     issues_priority_members_insert), beside a comment of the same session on another issue. The
//     first fires its event's triggers, whose settle takes the lock exclusive and then the session's
//     agent_activity row, and whose title trigger takes the session's title row; the comment's
//     settle waits for the lock, holding nothing, and both commit.
//
// Negative control: priority_members_lock_shared taking the lock shared whatever the transaction
// set. In two_upgraders each first trigger takes it shared, each recompute asks for it exclusive
// behind the other's shared hold, and one fails with SQLSTATE 40P01; in beside_a_title_holder the
// comment holds the lock shared and waits for the agent_activity row, the first transaction's
// recompute waits for the comment's shared hold, and one fails with SQLSTATE 40P01.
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
