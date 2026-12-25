package duty

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrFenced is the refusal of a fenced write (BeginFenced): another holder of the lease or hold
// that the write's holder took has advanced its generation since, so the write wrote nothing, and
// the context its holder's lease path gave the pass (WithFence) ends with ErrFenced as its cause.
var ErrFenced = errors.New("another holder advanced the generation of this holder's lease")

// Fence is the generation of one lease or hold name that its holder took (AdvanceGeneration).
type Fence struct {
	name       string
	generation int64
	idle       time.Duration
}

const fencedIdleBound = 10 * time.Second

const (
	advanceGeneration = `
		insert into duty_lease_generations (name, generation) values ($1, 1)
		on conflict (name) do update set generation = duty_lease_generations.generation + 1
		returning generation`
	readGeneration = `
		select generation, set_config('idle_in_transaction_session_timeout', $2, true)
		from duty_lease_generations where name = $1 for share`
)

// AdvanceGeneration advances name's generation and answers it as the caller's fence. A holder
// calls it once it holds name's lease or hold and before its first write. The advance's row lock
// waits for every open transaction of an earlier holder that read the generation (BeginFenced), so
// each write of such a transaction commits before the advance or finds the new generation and
// writes nothing. Postgres ends such a transaction once it is idle for 10 s, below the 15 s after
// which a hold can move to another process, so a holder frozen inside a write delays its successor
// by no more than that.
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

// WithFence answers a context of ctx that carries fence, under which BeginFenced and ExecFenced
// fence each write, and the cancel that ends it. A fenced write that finds the generation moved
// ends it too, with ErrFenced as its cause, so the pass that runs under it ends.
func WithFence(ctx context.Context, fence Fence) (context.Context, context.CancelFunc) {
	ctx, end := context.WithCancelCause(ctx)
	return context.WithValue(ctx, fenceKey{}, heldFence{fence, end}), func() { end(nil) }
}

// Writer is the slice of a connection pool a fenced write needs: *pgxpool.Pool and *store.Pool
// both satisfy it.
type Writer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// BeginFenced begins a transaction on db with options. Where ctx carries a fence (WithFence), it
// first reads the fence's generation for share in that transaction. A generation that has moved
// past the fence's rolls the transaction back, ends the fence's context with ErrFenced as its
// cause, and answers ErrFenced. Otherwise the row lock the read holds to the transaction's end
// keeps a later holder's advance waiting, so every write of the transaction commits under the
// fence's generation. Without a fence it is db.BeginTx.
func BeginFenced(ctx context.Context, db Writer, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := db.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	held, fenced := ctx.Value(fenceKey{}).(heldFence)
	if !fenced {
		return tx, nil
	}
	var generation int64
	err = tx.QueryRow(ctx, readGeneration, held.name, strconv.FormatInt(held.idle.Milliseconds(), 10)).Scan(&generation, nil)
	if err == nil && generation == held.generation {
		return tx, nil
	}
	rollback(ctx, tx)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the generation of the lease %s: %w", held.name, err)
	}
	held.end(ErrFenced)
	return nil, fmt.Errorf("%w: the lease %s is at generation %d, this holder's is %d", ErrFenced, held.name, generation, held.generation)
}

// ExecFenced runs sql as the one statement of a transaction BeginFenced opens, and commits it.
// Without a fence it is db.Exec.
func ExecFenced(ctx context.Context, db Writer, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if _, fenced := ctx.Value(fenceKey{}).(heldFence); !fenced {
		return db.Exec(ctx, sql, arguments...)
	}
	tx, err := BeginFenced(ctx, db, pgx.TxOptions{})
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer rollback(ctx, tx)
	tag, err := tx.Exec(ctx, sql, arguments...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, tx.Commit(ctx)
}

func rollback(ctx context.Context, tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseCallTimeout)
	defer cancel()
	_ = tx.Rollback(ctx)
}
