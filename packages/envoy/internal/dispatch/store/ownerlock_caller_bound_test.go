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
// LockOwnersAndRead and LockOwnersShared. In each row another transaction holds the row's owners'
// locks exclusively (LockOwners), which the shared lock conflicts with too, and the caller's write
// runs on a context with a Done, marked with a write deadline a few seconds ahead
// (WithCallerWriteDeadline). It is seen waiting on the lock, then answered with that deadline
// (context.DeadlineExceeded in its chain) while the holder still holds the lock, so nothing but the
// caller's bound ended the wait, and no earlier than the deadline: a lower bound alone, since load
// only moves the answer later. left is the time the write has to reach the lock and queue on it.
func TestAnOwnerLockOfACallersWriteWaitsNoLaterThanItsWriteRequestBound(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	const left = 3 * time.Second
	for _, row := range []struct {
		name   string
		owners []Owner
		lock   func(ctx context.Context, tx pgx.Tx) error
	}{
		{"LockOwner", []Owner{owners.issueA}, func(ctx context.Context, tx pgx.Tx) error { return LockOwner(ctx, tx, owners.issueA) }},
		{"LockOwners", owners.all(), func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, owners.all()...) }},
		{"LockOwnerAndRead", []Owner{owners.issueA}, func(ctx context.Context, tx pgx.Tx) error {
			var title string
			return LockOwnerAndRead(ctx, tx, owners.issueA, `select title from issues where key = $1`, []any{owners.issueA.Key}, &title)
		}},
		{"LockOwnersAndRead", []Owner{owners.issueB, owners.project}, func(ctx context.Context, tx pgx.Tx) error {
			var title string
			return LockOwnersAndRead(ctx, tx, []Owner{owners.issueB, owners.project}, `select title from issues where key = $1`, []any{owners.issueB.Key}, &title)
		}},
		{"LockOwnersShared", []Owner{owners.document, owners.issueA}, func(ctx context.Context, tx pgx.Tx) error {
			return LockOwnersShared(ctx, tx, owners.document, owners.issueA)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			holder, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("open the holder's transaction: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := LockOwners(ctx, holder, row.owners...); err != nil {
				t.Fatalf("hold the owner locks of %v: %v", lockKeys(row.owners), err)
			}
			request, endRequest := context.WithCancel(ctx)
			defer endRequest()
			deadline := time.Now().Add(left)
			caller := WithCallerWriteDeadline(request, deadline)
			answered := make(chan error, 1)
			go func() {
				tx, err := s.Pool.Begin(ctx)
				if err != nil {
					answered <- err
					return
				}
				defer tx.Rollback(ctx)
				answered <- row.lock(caller, tx)
			}()
			testwait.Until(t, fmt.Sprintf("the caller's %s to wait on the locks of %v", row.name, lockKeys(row.owners)), func() (int, bool) {
				select {
				case err := <-answered:
					t.Fatalf("the caller's %s of %v was answered %v before it waited on the locks another transaction holds", row.name, lockKeys(row.owners), err)
				default:
				}
				var waiting int
				if err := s.Pool.QueryRow(ctx, `
					select count(*) from pg_stat_activity
					where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting); err != nil {
					t.Fatalf("read the lock waits: %v", err)
				}
				return waiting, waiting > 0
			})
			err = testwait.Receive(t, "the caller's "+row.name+" answered while the holder keeps the locks", answered)
			answeredAt := time.Now()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the caller's %s of %v, while another transaction held the locks, was answered %v, want its write deadline (context.DeadlineExceeded) in the chain", row.name, lockKeys(row.owners), err)
			}
			if answeredAt.Before(deadline) {
				t.Fatalf("the caller's %s was answered %s before its write deadline: something other than that deadline ended its wait", row.name, deadline.Sub(answeredAt))
			}
		})
	}
}
