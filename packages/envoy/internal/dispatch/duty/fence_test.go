package duty_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fencedLease = "fenced-loop"

func fencedWrites(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `create table fenced_writes (holder text primary key)`); err != nil {
		t.Fatal(err)
	}
}

func writtenBy(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select holder from fenced_writes order by holder`)
	if err != nil {
		t.Fatal(err)
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return holders
}

func fenceOf(t *testing.T, database *store.Store) context.Context {
	t.Helper()
	fence, err := duty.AdvanceGeneration(t.Context(), database.Pool, fencedLease)
	if err != nil {
		t.Fatal(err)
	}
	ctx, end := duty.WithFence(t.Context(), fence)
	t.Cleanup(end)
	return ctx
}

func TestAFencedWriteOfAHolderWhoseGenerationASuccessorAdvancedWritesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fencedWrites(t, database)
	former := fenceOf(t, database)
	successor := fenceOf(t, database)

	if _, err := duty.ExecFenced(former, database.Pool, `insert into fenced_writes (holder) values ('former')`); !errors.Is(err, duty.ErrFenced) {
		t.Fatalf("the former holder's write answered %v, want %v", err, duty.ErrFenced)
	}
	if cause := context.Cause(former); !errors.Is(cause, duty.ErrFenced) {
		t.Errorf("the former holder's pass goes on after its refused write (cause %v), want it ended by %v", cause, duty.ErrFenced)
	}
	if _, err := duty.ExecFenced(successor, database.Pool, `insert into fenced_writes (holder) values ('successor')`); err != nil {
		t.Fatalf("the successor's write: %v", err)
	}
	if got := writtenBy(t, database); !slices.Equal(got, []string{"successor"}) {
		t.Fatalf("written by %q, want the successor alone", got)
	}
}

func TestAWriteWithNoFenceLandsWhateverTheGeneration(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fencedWrites(t, database)
	fenceOf(t, database)
	fenceOf(t, database)

	if _, err := duty.ExecFenced(t.Context(), database.Pool, `insert into fenced_writes (holder) values ('unleased statement')`); err != nil {
		t.Fatalf("an unfenced statement: %v", err)
	}
	tx, err := duty.BeginFenced(t.Context(), database.Pool, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("an unfenced transaction: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `insert into fenced_writes (holder) values ('unleased transaction')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := writtenBy(t, database); !slices.Equal(got, []string{"unleased statement", "unleased transaction"}) {
		t.Fatalf("written by %q, want both unfenced writes", got)
	}
}

func TestASuccessorsAdvanceWaitsForAnOlderHoldersOpenFencedWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fencedWrites(t, database)
	ctx := t.Context()
	former := fenceOf(t, database)
	tx, err := duty.BeginFenced(former, database.Pool, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("open the former holder's write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	type advance struct {
		fence duty.Fence
		err   error
	}
	advanced := make(chan advance, 1)
	go func() {
		fence, err := duty.AdvanceGeneration(ctx, conn, fencedLease)
		advanced <- advance{fence, err}
	}()
	if _, early := storetest.WaitForQueuedBehind(t, tx, conn.Conn().PgConn().PID(), advanced); early {
		t.Fatal("the successor's advance answered while the former holder's fenced write was open")
	}
	if _, err := tx.Exec(ctx, `insert into fenced_writes (holder) values ('former')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the former holder's write: %v", err)
	}
	successor := testwait.Receive(t, "the successor's advance", advanced)
	if successor.err != nil {
		t.Fatalf("the successor's advance: %v", successor.err)
	}
	if got := writtenBy(t, database); !slices.Equal(got, []string{"former"}) {
		t.Fatalf("written by %q, want the former holder's write, which began before the advance", got)
	}
	if _, err := duty.ExecFenced(former, database.Pool, `insert into fenced_writes (holder) values ('former, after the advance')`); !errors.Is(err, duty.ErrFenced) {
		t.Fatalf("the former holder's write after the advance answered %v, want %v", err, duty.ErrFenced)
	}
}

func TestAPassOfAHolderThatLostItsLeaseWritesNothingOnceItsSuccessorHoldsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	fencedWrites(t, database)
	ctx := t.Context()

	entered, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	var formerRan bool
	var formerErr, formerCause error
	formerDone := make(chan struct{})
	formerLeases := leasesOf(t, database)
	go func() {
		defer close(formerDone)
		formerRan = duty.ExclusiveFenced(ctx, nil, formerLeases, fencedLease, time.Time{}, 0, func(ctx context.Context) {
			close(entered)
			<-release
			_, formerErr = duty.ExecFenced(ctx, database.Pool, `insert into fenced_writes (holder) values ('former')`)
			formerCause = context.Cause(ctx)
		})
	}()
	defer func() {
		letGo()
		<-formerDone
	}()
	testwait.Receive(t, "the former holder's pass", entered)
	dutytest.LoseLease(t, database.Pool, fencedLease)

	var successorErr error
	if !duty.ExclusiveFenced(ctx, nil, leasesOf(t, other), fencedLease, time.Time{}, 0, func(ctx context.Context) {
		_, successorErr = duty.ExecFenced(ctx, other.Pool, `insert into fenced_writes (holder) values ('successor')`)
	}) {
		t.Fatal("the successor did not take the lease the former holder lost")
	}
	if successorErr != nil {
		t.Fatalf("the successor's write: %v", successorErr)
	}
	letGo()
	testwait.Receive(t, "the former holder's pass to end", formerDone)
	if formerRan {
		t.Error("the former holder's pass, whose write was refused, reported a pass that ran")
	}
	if !errors.Is(formerErr, duty.ErrFenced) || !errors.Is(formerCause, duty.ErrFenced) {
		t.Errorf("the former holder's write answered %v and its pass ended by %v, want %v for both", formerErr, formerCause, duty.ErrFenced)
	}
	if got := writtenBy(t, database); !slices.Equal(got, []string{"successor"}) {
		t.Fatalf("written by %q, want the successor alone", got)
	}
}

func TestAHolderIdleInAFencedWriteDelaysItsSuccessorByTheIdleBoundAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fencedWrites(t, database)
	fence, err := duty.AdvanceGeneration(t.Context(), database.Pool, fencedLease)
	if err != nil {
		t.Fatal(err)
	}
	former, end := duty.WithFence(t.Context(), fence.WithIdleBound(2*time.Second))
	t.Cleanup(end)
	tx, err := duty.BeginFenced(former, database.Pool, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("open the former holder's write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `insert into fenced_writes (holder) values ('former')`); err != nil {
		t.Fatal(err)
	}
	successor := fenceOf(t, database)
	if _, err := duty.ExecFenced(successor, database.Pool, `insert into fenced_writes (holder) values ('successor')`); err != nil {
		t.Fatalf("the successor's write: %v", err)
	}
	if err := tx.Commit(t.Context()); err == nil {
		t.Error("the former holder's idle write committed after its successor's advance")
	}
	if got := writtenBy(t, database); !slices.Equal(got, []string{"successor"}) {
		t.Fatalf("written by %q, want the successor alone", got)
	}
}

func TestAFencedWriteInsideASecondLeaseNeedsBothGenerations(t *testing.T) {
	t.Parallel()
	for _, moved := range []string{"outer", "inner"} {
		t.Run(moved, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			fencedWrites(t, database)
			names := map[string]string{"outer": fencedLease, "inner": fencedLease + "-inner"}
			advance := func(name string) duty.Fence {
				t.Helper()
				fence, err := duty.AdvanceGeneration(t.Context(), database.Pool, name)
				if err != nil {
					t.Fatal(err)
				}
				return fence
			}
			outer, endOuter := duty.WithFence(t.Context(), advance(names["outer"]))
			t.Cleanup(endOuter)
			inner, endInner := duty.WithFence(outer, advance(names["inner"]))
			t.Cleanup(endInner)
			if _, err := duty.ExecFenced(inner, database.Pool, `insert into fenced_writes (holder) values ('both standing')`); err != nil {
				t.Fatalf("control: the write while both generations stand: %v", err)
			}
			advance(names[moved])
			if _, err := duty.ExecFenced(inner, database.Pool, `insert into fenced_writes (holder) values ('inner pass')`); !errors.Is(err, duty.ErrFenced) {
				t.Fatalf("the inner pass's write after the %s generation moved answered %v, want %v", moved, err, duty.ErrFenced)
			}
			if cause := context.Cause(inner); !errors.Is(cause, duty.ErrFenced) {
				t.Errorf("the inner pass goes on after its refused write (cause %v), want it ended by %v", cause, duty.ErrFenced)
			}
			_, err := duty.ExecFenced(outer, database.Pool, `insert into fenced_writes (holder) values ('outer pass')`)
			if moved == "outer" && err == nil || moved == "inner" && err != nil {
				t.Fatalf("the outer pass's write after the %s generation moved answered %v, want a refusal only where the outer generation moved", moved, err)
			}
			if ended := errors.Is(context.Cause(outer), duty.ErrFenced); ended != (moved == "outer") {
				t.Errorf("after the %s generation moved, the outer pass ended %t (cause %v)", moved, ended, context.Cause(outer))
			}
			want := []string{"both standing"}
			if moved == "inner" {
				want = append(want, "outer pass")
			}
			if got := writtenBy(t, database); !slices.Equal(got, want) {
				t.Fatalf("written by %q, want %q", got, want)
			}
		})
	}
}

// CheckFence reads each generation that its context carries in a transaction that is open already.
// A transaction of Pool.BeginTx reads them with its own queries, and the opening of a transaction
// of Pool.BeginInTurn through its LockRow, as the turn's callers do (delivery's pull request heads).
// Each way fails the check where either of two generations moved, and ends only the context of the
// fence that moved and those inside it. It reads the outer fence first, though the inner fence's
// name sorts first, and stops at the first fence that moved: where the outer generation moved while
// another transaction locks the inner fence's row, the check answers at once, with the outer fence.
func TestTheCheckOfAnOpenTransactionNeedsEveryGenerationItsContextCarries(t *testing.T) {
	t.Parallel()
	type rowLocker interface {
		LockRow(ctx context.Context, sql string, args []any, dest ...any) error
	}
	for _, open := range []struct {
		name    string
		lockRow bool
		check   func(t *testing.T, database *store.Store, ctx context.Context, check func(context.Context, pgx.Tx) error) error
	}{
		{"BeginTx", false, func(t *testing.T, database *store.Store, ctx context.Context, check func(context.Context, pgx.Tx) error) error {
			t.Helper()
			tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			return check(ctx, tx)
		}},
		{"BeginInTurn", true, func(t *testing.T, database *store.Store, ctx context.Context, check func(context.Context, pgx.Tx) error) error {
			t.Helper()
			tx, err := database.Pool.BeginInTurn(ctx, check)
			if err == nil {
				_ = tx.Rollback(context.WithoutCancel(t.Context()))
			}
			return err
		}},
	} {
		for _, moved := range []string{"outer", "inner", "outer, inner locked"} {
			t.Run(open.name+"/"+moved, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				names := map[string]string{"outer": fencedLease, "inner": "a-" + fencedLease + "-inner"}
				advance := func(name string) duty.Fence {
					t.Helper()
					fence, err := duty.AdvanceGeneration(t.Context(), database.Pool, name)
					if err != nil {
						t.Fatal(err)
					}
					return fence
				}
				outer, endOuter := duty.WithFence(t.Context(), advance(names["outer"]))
				t.Cleanup(endOuter)
				inner, endInner := duty.WithFence(outer, advance(names["inner"]))
				t.Cleanup(endInner)
				check := func(ctx context.Context, tx pgx.Tx) error {
					if _, locks := tx.(rowLocker); locks != open.lockRow {
						t.Errorf("the transaction of %s reads the generations through LockRow %t, want %t", open.name, locks, open.lockRow)
					}
					return duty.CheckFence(ctx, tx)
				}
				if err := open.check(t, database, inner, check); err != nil {
					t.Fatalf("control: the check while both generations stand: %v", err)
				}
				checkCtx := inner
				switch moved {
				case "outer, inner locked":
					advance(names["outer"])
					locker, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{})
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = locker.Rollback(context.WithoutCancel(t.Context())) }()
					var generation int64
					if err := locker.QueryRow(t.Context(), `select generation from duty_lease_generations where name = $1 for update`, names["inner"]).Scan(&generation); err != nil {
						t.Fatal(err)
					}
					// A check that read the inner fence would wait for this lock, or fail on it where it
					// reads through LockRow, so it would answer no ErrFenced within this bound.
					var cancel context.CancelFunc
					checkCtx, cancel = context.WithTimeout(inner, 10*time.Second)
					defer cancel()
				default:
					advance(names[moved])
				}
				err := open.check(t, database, checkCtx, check)
				if !errors.Is(err, duty.ErrFenced) {
					t.Fatalf("the check after the %s generation moved answered %v, want %v", moved, err, duty.ErrFenced)
				}
				if first := strings.TrimSuffix(moved, ", inner locked"); !strings.Contains(err.Error(), names[first]+" is at") {
					t.Errorf("the check after the %s generation moved answered %v, want it to name %s", moved, err, names[first])
				}
				if cause := context.Cause(inner); !errors.Is(cause, duty.ErrFenced) {
					t.Errorf("the inner pass goes on after its check failed (cause %v), want it ended by %v", cause, duty.ErrFenced)
				}
				if ended := errors.Is(context.Cause(outer), duty.ErrFenced); ended != strings.HasPrefix(moved, "outer") {
					t.Errorf("after the %s generation moved, the outer pass ended %t (cause %v)", moved, ended, context.Cause(outer))
				}
			})
		}
	}
}
