package duty

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrFenced is the refusal of a fenced write (BeginFenced): the generation of the lease or hold
// that the write's holder took has moved past that holder's, so the write wrote nothing, and the
// context its holder's lease path gave the pass (WithFence) ends with ErrFenced as its cause. A
// later holder's advance moves it, and so does an advance of this holder's own that timed out and
// landed after the one it retried.
var ErrFenced = errors.New("the generation of the lease has moved past this holder's")

// Fence is the generation of one lease or hold name that its holder took (AdvanceGeneration).
type Fence struct {
	name       string
	generation int64
	idle       time.Duration
}

const fencedIdleBound = 10 * time.Second

const advanceGeneration = `
	insert into duty_lease_generations (name, generation) values ($1, 1)
	on conflict (name) do update set generation = duty_lease_generations.generation + 1
	returning generation`

// AdvanceGeneration advances name's generation and answers it as the caller's fence. A holder
// calls it once it holds name's lease or hold and before its first write. The advance's row lock
// waits for every open transaction of an earlier holder that read the generation (BeginFenced), so
// each write of such a transaction commits before the advance or finds the new generation and
// writes nothing. Postgres ends such a transaction once it is idle for 10 s, below the 15 s after
// which a hold can move to another process. Its row lock ends at most 10 s after its last statement
// ends. A waiting advance then proceeds; one that already timed out must be tried again.
func AdvanceGeneration(ctx context.Context, db LeaseReader, name string) (Fence, error) {
	fence := Fence{name: name, idle: fencedIdleBound}
	if err := db.QueryRow(ctx, advanceGeneration, name).Scan(&fence.generation); err != nil {
		return Fence{}, fmt.Errorf("advance the generation of the lease %s: %w", name, err)
	}
	return fence, nil
}

type fenceKey struct{}

type heldFence struct {
	Fence
	end context.CancelCauseFunc
}

// WithFence answers a context of ctx that carries fence, under which BeginFenced, WriteFenced,
// ExecFenced and CollectFenced fence each write, and the cancel that ends it. The context keeps
// every fence ctx already carries, so a pass that takes a second lease inside a first writes only
// while both generations stand. A fenced write that finds a generation moved ends the context of
// that generation's fence, with ErrFenced as its cause, so the pass that runs under it ends.
func WithFence(ctx context.Context, fence Fence) (context.Context, context.CancelFunc) {
	held := fencesOf(ctx)
	ctx, end := context.WithCancelCause(ctx)
	held = append(slices.Clip(held), heldFence{fence, end})
	return context.WithValue(ctx, fenceKey{}, held), func() { end(nil) }
}

func fencesOf(ctx context.Context) []heldFence {
	held, _ := ctx.Value(fenceKey{}).([]heldFence)
	return held
}

// Writer is the slice of a connection pool a fenced write needs: *pgxpool.Pool and *store.Pool
// both satisfy it.
type Writer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// BeginFenced begins a transaction on db with options. Where ctx carries fences (WithFence), it
// first reads each fence's generation for share in that transaction. A generation that has moved
// past its fence's rolls the transaction back, ends that fence's context with ErrFenced as its
// cause, and answers ErrFenced. Otherwise the row locks the read holds to the transaction's end
// keep a later holder's advance waiting, so every write of the transaction commits under the
// fences' generations. Without a fence it is db.BeginTx.
func BeginFenced(ctx context.Context, db Writer, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := db.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	if err := CheckFence(ctx, tx); err != nil {
		rollback(ctx, tx)
		return nil, err
	}
	return tx, nil
}

type rowLocker interface {
	LockRow(ctx context.Context, sql string, args []any, dest ...any) error
}

const readGeneration = `
	select generation, set_config('idle_in_transaction_session_timeout', $2, true)
	from duty_lease_generations where name = $1 for share`

// CheckFence is BeginFenced's check for a transaction that is open already: it holds the generation
// of each fence that ctx carries to the end of tx, in name order, or answers ErrFenced and ends the
// context of each fence whose generation moved once it has read them all, since the context of an
// inner fence ends with its outer one. A caller whose check fails rolls tx back.
func CheckFence(ctx context.Context, tx pgx.Tx) error {
	held := slices.SortedFunc(slices.Values(fencesOf(ctx)), func(a, b heldFence) int { return cmp.Compare(a.name, b.name) })
	if len(held) == 0 {
		return nil
	}
	idle := held[0].idle
	for _, fence := range held {
		idle = min(idle, fence.idle)
	}
	locker, locks := tx.(rowLocker)
	var moved []heldFence
	endMoved := func() {
		for _, fence := range moved {
			fence.end(ErrFenced)
		}
	}
	var refusal error
	for _, fence := range held {
		var generation int64
		args := []any{fence.name, strconv.FormatInt(idle.Milliseconds(), 10)}
		var err error
		if locks {
			err = locker.LockRow(ctx, readGeneration, args, &generation, nil)
		} else {
			err = tx.QueryRow(ctx, readGeneration, args...).Scan(&generation, nil)
		}
		if err == nil && generation == fence.generation {
			continue
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			endMoved()
			return fmt.Errorf("read the generation of the lease %s: %w", fence.name, err)
		}
		moved = append(moved, fence)
		refusal = cmp.Or(refusal, fmt.Errorf("%w: %s is at %d, this holder's is %d", ErrFenced, fence.name, generation, fence.generation))
	}
	endMoved()
	return refusal
}

// WriteFenced runs write in a transaction BeginFenced opens with options, and commits it where
// write answers no error. Without a fence it runs the same transaction, unfenced.
func WriteFenced(ctx context.Context, db Writer, options pgx.TxOptions, write func(pgx.Tx) error) error {
	tx, err := BeginFenced(ctx, db, options)
	if err != nil {
		return err
	}
	defer rollback(ctx, tx)
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ExecFenced runs sql as the one statement of a transaction BeginFenced opens, and commits it.
// Without a fence it is db.Exec.
func ExecFenced(ctx context.Context, db Writer, sql string, arguments ...any) (tag pgconn.CommandTag, err error) {
	if len(fencesOf(ctx)) == 0 {
		return db.Exec(ctx, sql, arguments...)
	}
	err = WriteFenced(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) (err error) {
		tag, err = tx.Exec(ctx, sql, arguments...)
		return err
	})
	return tag, err
}

// CollectFenced runs sql, a write that answers rows, as the one statement of a transaction
// BeginFenced opens, and commits it. It answers what row reads of each row, and nothing where the
// write did not commit. Without a fence it runs the same transaction, unfenced.
func CollectFenced[T any](ctx context.Context, db Writer, row pgx.RowToFunc[T], sql string, arguments ...any) ([]T, error) {
	var collected []T
	if err := WriteFenced(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, arguments...)
		if err != nil {
			return err
		}
		collected, err = pgx.CollectRows(rows, row)
		return err
	}); err != nil {
		return nil, err
	}
	return collected, nil
}

func rollback(ctx context.Context, tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseCallTimeout)
	defer cancel()
	_ = tx.Rollback(ctx)
}
