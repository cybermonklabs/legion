package deliverytest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var errRolledBack = errors.New("the test rolls this write back")

// HeldWrite is a pull request's write that holds the change log's lock and stands at its commit.
type HeldWrite struct {
	finish chan error
	done   chan error
}

// HoldChangeLog takes the change log's lock in a transaction that ends with the test, or before it
// where the caller ends it.
func HoldChangeLog(t testing.TB, database *store.Store) pgx.Tx {
	t.Helper()
	lock, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the change log's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `select pg_advisory_xact_lock(6900, 0)`); err != nil {
		t.Fatalf("take the change log's lock: %v", err)
	}
	return lock
}

// HoldPullRequestWrite credits the stored pull request to issue, in another process, through the
// write of its head, and holds that write open at its commit until Commit, RollBack or the test's
// end.
func HoldPullRequestWrite(t testing.TB, database *store.Store, pr delivery.DeliveryPullRequest, issue string) *HeldWrite {
	t.Helper()
	held := &HeldWrite{finish: make(chan error, 1), done: make(chan error, 1)}
	stands := make(chan error, 1)
	ctx := store.WithBeforeCommit(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		var locked bool
		err := tx.QueryRow(ctx, `select exists (
			select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and classid = 6900 and objid = 0 and granted
		)`).Scan(&locked)
		if err == nil && !locked {
			err = errors.New("the write stands at its commit without the change log's lock")
		}
		stands <- err
		return <-held.finish
	})
	writer := storetest.SecondProcess(t, database)
	checked := time.Now().UTC()
	go func() {
		defer close(held.done)
		held.done <- delivery.UpsertPullRequestHead(ctx, writer.Pool, events.NewBroker(), delivery.PullRequestHead{
			Repo: pr.Repo, Number: pr.Number, HeadSHA: strings.Repeat("a", 40), HeadRef: "topic", BaseRef: "main", State: "merged",
			IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, Title: pr.Title, URL: pr.URL, CheckedAt: &checked,
		})
	}()
	testcleanup.Add(t, func() {
		select {
		case held.finish <- errRolledBack:
		default:
		}
		testwait.ReceiveInCleanup(t, "the held pull request write to end", held.done)
	})
	err := testwait.UntilBeforeAnswer(t, "the pull request's write to stand at its commit", "the write", held.done, func() (error, bool) {
		select {
		case err := <-stands:
			return err, true
		default:
			return nil, false
		}
	})
	if err != nil {
		t.Fatalf("hold the pull request's write: %v", err)
	}
	return held
}

// Commit lets the write commit.
func (h *HeldWrite) Commit(t testing.TB) {
	t.Helper()
	h.finish <- nil
	if err := testwait.Receive(t, "the held pull request write to commit", h.done); err != nil {
		t.Fatalf("commit the held pull request write: %v", err)
	}
}

// RollBack rolls the write back.
func (h *HeldWrite) RollBack(t testing.TB) {
	t.Helper()
	h.finish <- errRolledBack
	if err := testwait.Receive(t, "the held pull request write to roll back", h.done); !errors.Is(err, errRolledBack) {
		t.Fatalf("roll the held pull request write back: %v, want %v", err, errRolledBack)
	}
}

// ChangeLogTurn is one session's wait for the change log's lock: a session that gave its place up
// and queued again waits in another transaction.
type ChangeLogTurn struct {
	PID   uint32
	Since time.Time
}

// ChangeLogTurns answers every session of the database that waits for the change log's lock. Postgres
// reads the locks and the sessions one after the other, so a session that ends its transaction in
// between still shows its lock and has no xact_start: it waits no longer.
func ChangeLogTurns(t testing.TB, database *store.Store) []ChangeLogTurn {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select lock.pid, session.xact_start
		from pg_locks lock join pg_stat_activity session using (pid)
		where lock.locktype = 'advisory' and lock.classid = 6900 and lock.objid = 0 and not lock.granted
			and lock.database = (select oid from pg_database where datname = current_database())
			and session.xact_start is not null
		order by lock.pid`)
	if err != nil {
		t.Fatalf("read who waits for the change log's lock: %v", err)
	}
	turns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ChangeLogTurn])
	if err != nil {
		t.Fatalf("read who waits for the change log's lock: %v", err)
	}
	return turns
}

// AwaitChangeLogTurn waits until exactly one session waits for the change log's lock, and answers it.
func AwaitChangeLogTurn(t testing.TB, database *store.Store) ChangeLogTurn {
	t.Helper()
	return testwait.Until(t, "one session to wait for the change log's lock", func() ([]ChangeLogTurn, bool) {
		turns := ChangeLogTurns(t, database)
		return turns, len(turns) == 1
	})[0]
}

// AwaitNoWaitingChange waits until every change has moved into the change log.
func AwaitNoWaitingChange(t testing.TB, database *store.Store) {
	t.Helper()
	testwait.Until(t, "every waiting change to reach the change log", func() ([]delivery.WaitingChange, bool) {
		waiting, err := delivery.WaitingChanges(testwait.Context(t), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, len(waiting) == 0
	})
}
