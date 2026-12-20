package duty_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stop lapsing an unanswered take must wait for that take's transaction even when its row was
// absent or named the previous holder. The first transaction writes the new holder but does not
// commit until PostgreSQL reports that the lapse is waiting on it. A lapse that returns instead
// misses the in-flight take and can leave the stopped holder live after the commit.
func TestLapseOfUnansweredTakeWaitsForItsUncommittedRow(t *testing.T) {
	t.Parallel()
	for _, previous := range []bool{false, true} {
		t.Run(fmt.Sprintf("previous holder exists: %t", previous), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			holder := uuid.New()
			if previous {
				_, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at)
					values ($1, $2, 'previous', now() - interval '1 second')`, holdName, uuid.New())
				if err != nil {
					t.Fatal(err)
				}
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			var holderPID int32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at)
				values ($1, $2, 'new', now() + interval '1 hour')
				on conflict (name) do update set holder = excluded.holder, token = excluded.token, expires_at = excluded.expires_at`, holdName, holder)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			waiterPID := conn.Conn().PgConn().PID()
			type answer struct {
				lapsed bool
				err    error
			}
			done := make(chan answer, 1)
			finished := make(chan struct{})
			waitCtx, cancel := context.WithCancel(ctx)
			t.Cleanup(func() {
				cancel()
				_ = tx.Rollback(context.Background())
				testwait.Receive(t, "the lapse query to finish", finished)
				conn.Release()
			})
			go func() {
				defer close(finished)
				lapsed, err := duty.LapseHeldBy(waitCtx, conn, holdName, holder)
				done <- answer{lapsed, err}
			}()
			var early *answer
			testwait.Until(t, "the lapse to wait for the uncommitted take or return", func() (string, bool) {
				select {
				case result := <-done:
					early = &result
					return "lapse returned before the take committed", true
				default:
				}
				var waiting bool
				if err := database.Pool.QueryRow(ctx, `select $1::integer = any(pg_blocking_pids($2::integer))`, holderPID, waiterPID).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return "lapse has not yet reached the row lock", waiting
			})
			if early != nil {
				t.Fatalf("lapse returned before the take committed: lapsed=%t err=%v", early.lapsed, early.err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			result := testwait.Receive(t, "the lapse to return after the take commits", done)
			if result.err != nil || !result.lapsed {
				t.Fatalf("lapse = %t, %v; want the committed hold lapsed", result.lapsed, result.err)
			}
			left, _, err := duty.Expiry(ctx, database.Pool, holdName)
			if err != nil || left > 0 {
				t.Fatalf("hold has %s left after the lapse: %v", left, err)
			}
		})
	}
}

// An unanswered take leaves a lapsed placeholder if no row exists, but never changes a row
// another holder has already taken.
func TestLapseOfUnansweredTakeKeepsAnotherHolder(t *testing.T) {
	t.Parallel()
	for _, occupied := range []bool{false, true} {
		t.Run(fmt.Sprintf("another holder exists: %t", occupied), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			other, stopped := uuid.New(), uuid.New()
			if occupied {
				_, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at)
					values ($1, $2, 'other', now() + interval '1 hour')`, holdName, other)
				if err != nil {
					t.Fatal(err)
				}
			}
			lapsed, err := duty.LapseHeldBy(ctx, database.Pool, holdName, stopped)
			if err != nil || lapsed == occupied {
				t.Fatalf("lapse with occupied=%t = %t, %v", occupied, lapsed, err)
			}
			holder, token, _ := holdRow(t, database.Pool)
			left, _, err := duty.Expiry(ctx, database.Pool, holdName)
			if err != nil {
				t.Fatal(err)
			}
			if occupied && (holder != other || token != "other" || left <= 0) {
				t.Fatalf("other holder changed: holder=%s token=%q left=%s", holder, token, left)
			}
			if !occupied && (holder != stopped || token != "" || left > 0) {
				t.Fatalf("placeholder is not lapsed: holder=%s token=%q left=%s", holder, token, left)
			}
		})
	}
}
