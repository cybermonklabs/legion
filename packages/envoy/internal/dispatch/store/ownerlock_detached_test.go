package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The server's own work waits for an owner lock on its own context alone. A continuation the API
// detaches from a caller's request (context.WithoutCancel) keeps the request's values, its write
// deadline among them (WithCallerWriteDeadline), so the server's own work takes that mark off
// where it starts (WithoutCallerWriteDeadline); a bound read from the mark would otherwise hold it
// to the caller's deadline. Each row detaches from a caller whose write deadline has already
// passed and takes the mark off through the helper - as it is, and with a deadline of its own an
// hour later - and its owner lock must wait while another transaction holds the lock, and take it
// once that transaction lets it go, rather than fail at the caller's deadline.
func TestTheServersOwnDetachedWorkWaitsForAnOwnerLockPastTheCallersBound(t *testing.T) {
	t.Parallel()
	s, owners := openFleetStore(t)
	request, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	caller := WithCallerWriteDeadline(request, time.Now().Add(-time.Second))
	if _, bounded := CallerWriteDeadline(caller); !bounded {
		t.Fatal("the caller's context carries no write deadline, so the rows below test nothing")
	}
	for _, row := range []struct {
		name  string
		owner Owner
		work  func() (context.Context, context.CancelFunc)
	}{
		{"a continuation detached from the request", owners.issueA, func() (context.Context, context.CancelFunc) {
			return WithoutCallerWriteDeadline(context.WithoutCancel(caller)), func() {}
		}},
		{"a detached continuation with a deadline of its own past the caller's", owners.issueB, func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(WithoutCallerWriteDeadline(context.WithoutCancel(caller)), time.Now().Add(time.Hour))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			holder, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("open the holder's transaction: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := LockOwner(ctx, holder, row.owner); err != nil {
				t.Fatalf("hold %s's owner lock: %v", row.owner.LockKey(), err)
			}
			work, cancel := row.work()
			defer cancel()
			answered := make(chan error, 1)
			go func() {
				tx, err := s.Pool.Begin(ctx)
				if err != nil {
					answered <- err
					return
				}
				defer tx.Rollback(ctx)
				answered <- LockOwner(work, tx, row.owner)
			}()
			// The server's own lock must still be waiting while the holder keeps the lock: an
			// answer before the holder lets it go is the caller's deadline ending the wait.
			testwait.Until(t, "the server's own lock to wait on "+row.owner.LockKey(), func() (int, bool) {
				select {
				case err := <-answered:
					t.Fatalf("the server's own owner lock of %s was answered %v while another transaction held the lock, past the caller's write deadline: it waited on the caller's deadline, not its own context", row.owner.LockKey(), err)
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
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the owner lock go: %v", err)
			}
			if err := testwait.Receive(t, "the server's own owner lock once the holder let it go", answered); err != nil {
				t.Fatalf("the server's own owner lock of %s, once the lock was free, was answered %v, want it taken", row.owner.LockKey(), err)
			}
		})
	}
}
