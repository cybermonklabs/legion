package graphcensus

import (
	"context"
	"fmt"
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

// The order in which two transactions of one Dispatch session take priority_members_lock and the
// session's row of session_titles at their commits (cmd/dispatch/README.md, "Database
// migrations", the paragraphs of the lock of priority_members). Each test holds two transactions
// open, fires the deferred triggers of each, one constraint at a time with `set constraints …
// immediate`, in an order that deadlocked before events_session_title took the lock before the
// title row (20261205102001) and the trigger on priority_tuples had its twin (20261205101959), and
// then commits both at once behind one barrier. Both commits must succeed, and the census of
// priority_members then reads no difference from the walk.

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

// TestAStatusPatchAndACommentOfOneSessionCommitAtOnce commits at once, in the order that
// deadlocked, a status patch of one issue and a comment of the same session on another issue
// (review 6205729278 of cybermonklabs/legion#7266). The patch moves its issue's status and appends
// its event, as PATCH /api/v1/issues/{key} does (api/issue_patch.go), so its fields trigger is
// queued before its event's title trigger; the comment appends its event, whose title trigger is
// queued before its pair trigger. The patch fires its fields trigger, which takes
// priority_members_lock; the comment then fires its title trigger, which takes the lock, shared
// beside the patch's, before it locks the session's title row. Then both commit: the patch's
// title trigger waits for the row until the comment, whose pair trigger already holds the lock,
// commits.
//
// Negative control: priority_members_lock_shared taking the lock exclusive and events_session_title
// as 20261117100015 wrote it, which takes no lock before the row, as cybermonklabs/legion#7266 stood
// at e2a8ea96: the comment locks the row, the patch holds the lock and waits for the row, the
// comment's pair trigger waits for the lock, and one commit fails with SQLSTATE 40P01.
func TestAStatusPatchAndACommentOfOneSessionCommitAtOnce(t *testing.T) {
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
	commentFired := fireBehind(t, ctx, patch, comment, "events_session_title")
	commitAtOnce(t, ctx,
		lockOrderCommit{name: "the status patch", tx: patch},
		lockOrderCommit{name: "the comment", tx: comment, before: commentFired})

	requirePriorityMembersEqual(t, database, "after the patch and the comment")
	requireStoredFields(t, database, patched, 1, "the patched issue")
	requireStoredFields(t, database, commented, 1, "the commented issue")
	requireSessionTitled(t, database)
}

// TestAChildMadeUnderAMemberAndACommentOfOneSessionCommitAtOnce commits at once a transaction that
// makes an issue under a member issue and appends the new issue's event, and a comment of the same
// session on another issue. The insert queues the recompute (issues_priority_members_insert)
// before the event's title trigger. The first fires its recompute, which takes
// priority_members_lock exclusive; the comment then fires its title trigger, which waits for the
// lock before it locks the session's title row. Then both commit: the first takes the title row,
// which no one holds, and commits, and the comment's trigger takes the lock and the row after it.
//
// Negative control: events_session_title as 20261117100015 wrote it, which takes no lock before
// the row: the comment locks the row, the first transaction holds the lock and waits for the row,
// the comment's pair trigger waits for the lock, and one commit fails with SQLSTATE 40P01.
func TestAChildMadeUnderAMemberAndACommentOfOneSessionCommitAtOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openLockOrderStore(t, "LOCKB", "lock-b")
	parent := lockOrderMember(t, database, "LOCKB", 1, "lock-b")
	commented := lockOrderMember(t, database, "LOCKB", 2, "lock-b")
	child := "LOCKB-3"

	made := beginLockOrder(t, ctx, database)
	lockOrderExec(t, ctx, made, "make "+child+" under "+parent, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ($1, 'LOCKB', 3, 'Made under a member', $2, '{"kind":"user","id":"alice"}', '00000003')`, child, parent)
	appendTitled(t, ctx, made, child, "issue.created")
	comment := beginLockOrder(t, ctx, database)
	appendTitled(t, ctx, comment, commented, "comment.created")

	fireNow(t, ctx, made, "issues_priority_members_insert")
	commentFired := fireBehind(t, ctx, made, comment, "events_session_title")
	commitAtOnce(t, ctx,
		lockOrderCommit{name: "the child's making", tx: made},
		lockOrderCommit{name: "the comment", tx: comment, before: commentFired})

	requirePriorityMembersEqual(t, database, "after the child's making and the comment")
	requireStoredFields(t, database, child, 1, "the child")
	requireStoredFields(t, database, commented, 1, "the commented issue")
	requireSessionTitled(t, database)
}

// TestATransactionThatTakesTheLockSharedAndThenExclusiveTakesItExclusiveFirst commits at once
// transactions whose first trigger at the commit takes priority_members_lock shared and a later one
// exclusive. Each write that queues the later trigger fires its immediate twin, which marks the
// transaction, so the first trigger takes the lock exclusive and no later one asks to raise it.
//
//   - two_upgraders: one transaction moves an issue's status and then moves another issue under it
//     (issues_priority_members_fields, then issues_priority_members_parent), and one appends an
//     event to an issue and then asserts a priority on another (issues_priority_members_pair, then
//     priority_tuples_priority_members). Each fires its first trigger; the second waits for the
//     first's exclusive hold, and both commit one after the other.
//   - beside_a_title_holder: one transaction appends an event of the session and then makes an
//     issue under a member (events_session_title, then issues_priority_members_insert), beside a
//     comment of the same session on another issue. The first fires its title trigger, which takes
//     the lock exclusive and then the session's title row; the comment's title trigger waits for
//     the lock, holding nothing, and both commit.
//
// Negative control: priority_members_lock_shared taking the lock shared whatever the transaction
// set. In two_upgraders each first trigger takes it shared, each recompute asks for it exclusive
// behind the other's shared hold, and one fails with SQLSTATE 40P01; in beside_a_title_holder the
// comment holds the lock shared and waits for the title row, the first transaction's recompute
// waits for the comment's shared hold, and one fails with SQLSTATE 40P01.
func TestATransactionThatTakesTheLockSharedAndThenExclusiveTakesItExclusiveFirst(t *testing.T) {
	t.Parallel()
	t.Run("two_upgraders", func(t *testing.T) {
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
		secondFired := fireBehind(t, ctx, first, second, "issues_priority_members_pair")
		commitAtOnce(t, ctx,
			lockOrderCommit{name: "the status move and reparent", tx: first},
			lockOrderCommit{name: "the append and assert", tx: second, before: secondFired})

		requirePriorityMembersEqual(t, database, "after the two transactions")
		requireStoredFields(t, database, moved, 1, "the moved issue")
		requireStoredFields(t, database, reparented, 1, "the reparented issue")
		requireStoredFields(t, database, asserted, 1, "the asserted issue")
	})
	t.Run("beside_a_title_holder", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database := openLockOrderStore(t, "LOCKD", "lock-d")
		parent := lockOrderMember(t, database, "LOCKD", 1, "lock-d")
		commented := lockOrderMember(t, database, "LOCKD", 2, "lock-d")
		child := "LOCKD-3"

		first := beginLockOrder(t, ctx, database)
		appendTitled(t, ctx, first, parent, "comment.created")
		lockOrderExec(t, ctx, first, "make "+child+" under "+parent, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1, 'LOCKD', 3, 'Made under a member', $2, '{"kind":"user","id":"alice"}', '00000003')`, child, parent)
		comment := beginLockOrder(t, ctx, database)
		appendTitled(t, ctx, comment, commented, "comment.created")

		fireNow(t, ctx, first, "events_session_title")
		commentFired := fireBehind(t, ctx, first, comment, "events_session_title")
		commitAtOnce(t, ctx,
			lockOrderCommit{name: "the append and the child's making", tx: first},
			lockOrderCommit{name: "the comment", tx: comment, before: commentFired})

		requirePriorityMembersEqual(t, database, "after the two transactions")
		requireStoredFields(t, database, child, 1, "the child")
		requireStoredFields(t, database, commented, 1, "the commented issue")
		requireSessionTitled(t, database)
	})
}
