package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A caller's write waits for its owners' locks no later than its write-request bound, through
// every read-phase entry that waits (lockOwnersAt): LockOwner, LockOwners, LockOwnerAndRead,
// LockOwnersAndRead and LockOwnersShared, and LockOwner again on the caller's context with the
// client's cancellation taken off (context.WithoutCancel), which has no Done and is still the
// caller's write. One transaction holds every owner's lock exclusively (LockOwners), which the
// shared lock conflicts with too, and the rows run at once, each in a transaction and a goroutine
// of its own, on one caller's context with a Done, marked with one write deadline a few seconds
// ahead (WithCallerWriteDeadline). Every row is seen waiting on the locks, an answer before that
// failing the test, then each is answered with that deadline (context.DeadlineExceeded in its
// chain) while the holder still holds the locks, so nothing but the caller's bound ended its
// wait, and no earlier than the deadline: a lower bound alone, since load only moves the answer
// later. left is the time the rows have to reach the locks and queue on them.
func TestAnOwnerLockOfACallersWriteWaitsNoLaterThanItsWriteRequestBound(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	const left = 3 * time.Second
	rows := []struct {
		name string
		lock func(ctx context.Context, tx pgx.Tx) error
	}{
		{"LockOwner", func(ctx context.Context, tx pgx.Tx) error { return LockOwner(ctx, tx, owners.issueA) }},
		{"LockOwners", func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, owners.all()...) }},
		{"LockOwnerAndRead", func(ctx context.Context, tx pgx.Tx) error {
			var title string
			return LockOwnerAndRead(ctx, tx, owners.issueA, `select title from issues where key = $1`, []any{owners.issueA.Key}, &title)
		}},
		{"LockOwnersAndRead", func(ctx context.Context, tx pgx.Tx) error {
			var title string
			return LockOwnersAndRead(ctx, tx, []Owner{owners.issueB, owners.project}, `select title from issues where key = $1`, []any{owners.issueB.Key}, &title)
		}},
		{"LockOwnersShared", func(ctx context.Context, tx pgx.Tx) error {
			return LockOwnersShared(ctx, tx, owners.document, owners.issueA)
		}},
		{"LockOwner on context.WithoutCancel", func(ctx context.Context, tx pgx.Tx) error {
			return LockOwner(context.WithoutCancel(ctx), tx, owners.issueB)
		}},
	}

	ctx := context.Background()
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the holder's transaction: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := LockOwners(ctx, holder, owners.all()...); err != nil {
		t.Fatalf("hold the owner locks of %v: %v", lockKeys(owners.all()), err)
	}
	request, endRequest := context.WithCancel(ctx)
	defer endRequest()
	deadline := time.Now().Add(left)
	caller := WithCallerWriteDeadline(request, deadline)

	// answer is a row's error and when it came.
	type answer struct {
		err error
		at  time.Time
	}
	answers := make([]chan answer, len(rows))
	for index, row := range rows {
		answered := make(chan answer, 1)
		answers[index] = answered
		go func() {
			tx, err := s.Pool.Begin(ctx)
			if err != nil {
				answered <- answer{err: err, at: time.Now()}
				return
			}
			defer tx.Rollback(ctx)
			err = row.lock(caller, tx)
			answered <- answer{err: err, at: time.Now()}
		}()
	}
	testwait.Until(t, fmt.Sprintf("each of the caller's %d locks to wait on the locks the holder holds (the waiters last read)", len(rows)), func() (int, bool) {
		for index, answered := range answers {
			select {
			case early := <-answered:
				t.Fatalf("the caller's %s was answered %v before every row waited on the locks the holder holds", rows[index].name, early.err)
			default:
			}
		}
		var waiting int
		if err := s.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting); err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting, waiting == len(rows)
	})

	got := make([]*answer, len(rows))
	testwait.Until(t, "each of the caller's locks to be answered while the holder keeps the locks (the rows still unanswered)", func() ([]string, bool) {
		var unanswered []string
		for index, answered := range answers {
			if got[index] != nil {
				continue
			}
			select {
			case received := <-answered:
				got[index] = &received
			default:
				unanswered = append(unanswered, rows[index].name)
			}
		}
		return unanswered, len(unanswered) == 0
	})
	for index, row := range rows {
		if !errors.Is(got[index].err, context.DeadlineExceeded) {
			t.Errorf("the caller's %s, while another transaction held the locks, was answered %v, want its write deadline (context.DeadlineExceeded) in the chain", row.name, got[index].err)
		}
		if got[index].at.Before(deadline) {
			t.Errorf("the caller's %s was answered %s before its write deadline: something other than that deadline ended its wait", row.name, deadline.Sub(got[index].at))
		}
	}
}
