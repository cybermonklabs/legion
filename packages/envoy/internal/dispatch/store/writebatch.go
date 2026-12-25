package store

import (
	"context"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type WriteBatch struct {
	batch  pgx.Batch
	builds []func() ([]any, error)
	owners []queueOwner
	step   uintptr
	last   []*lastStatement
	run    string
}

type lastStatement struct {
	key    string
	values []any
	build  func(values []any) (what, sql string, args []any)
	owner  queueOwner
}

// QueueLast combines values by key after the ordinary statements. The first call for a key
// supplies its builder and statement owner, including the active RunStep owner.
func (b *WriteBatch) QueueLast(key string, value any, build func(values []any) (what, sql string, args []any)) {
	for _, last := range b.last {
		if last.key == key {
			last.values = append(last.values, value)
			return
		}
	}
	b.last = append(b.last, &lastStatement{key: key, values: []any{value}, build: build, owner: queueOwner{pc: callerPC(1), step: b.step}})
}

type runContextKey struct{}

func WithRun(ctx context.Context, run string) context.Context {
	return context.WithValue(ctx, runContextKey{}, run)
}

func RunOf(ctx context.Context) string {
	run, _ := ctx.Value(runContextKey{}).(string)
	return run
}

func NewWriteBatch(ctx context.Context) WriteBatch {
	return WriteBatch{run: RunOf(ctx)}
}

func (b *WriteBatch) Run() string { return b.run }

const LatestEventID = `(select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id')))`

type Queued struct {
	query *pgx.QueuedQuery
	what  string
}

func (b *WriteBatch) Queue(what, sql string, args ...any) Queued {
	return b.queue(callerPC(1), what, sql, args)
}

// QueueOwned is Queue for a statement whose owner is owner, the program counter of the call that
// took the statement in, recorded where a writer gathered it before this queue (docs's append
// plan).
func (b *WriteBatch) QueueOwned(owner uintptr, what, sql string, args ...any) Queued {
	return b.queue(owner, what, sql, args)
}

func (b *WriteBatch) queue(owner uintptr, what, sql string, args []any) Queued {
	return b.queueWithOwner(queueOwner{pc: owner, step: b.step}, what, sql, args)
}

func (b *WriteBatch) queueWithOwner(owner queueOwner, what, sql string, args []any) Queued {
	queued := Queued{query: b.batch.Queue(sql, args...), what: what}
	b.builds = append(b.builds, nil)
	b.owners = append(b.owners, owner)
	queued.Exec(nil)
	return queued
}

func (b *WriteBatch) QueueBuilt(what, sql string, build func() ([]any, error)) Queued {
	queued := Queued{query: b.batch.Queue(sql), what: what}
	b.builds = append(b.builds, func() ([]any, error) {
		arguments, err := build()
		return arguments, queued.failed(err)
	})
	b.owners = append(b.owners, queueOwner{pc: callerPC(1), step: b.step})
	queued.Exec(nil)
	return queued
}

// RunStep runs step on b with the saved owner of statements queued through forwarding helpers.
func (b *WriteBatch) RunStep(owner uintptr, step func(*WriteBatch) error) error {
	saved := b.step
	b.step = owner
	err := step(b)
	b.step = saved
	return err
}

func (q Queued) failed(err error) error {
	if err == nil || q.what == "" {
		return err
	}
	return fmt.Errorf("%s: %w", q.what, err)
}

func (q Queued) Exec(fn func(pgconn.CommandTag) error) {
	q.query.Fn = func(results pgx.BatchResults) error {
		tag, err := results.Exec()
		if err != nil {
			return q.failed(err)
		}
		if fn == nil {
			return nil
		}
		return fn(tag)
	}
}

func (q Queued) QueryRow(scan func(pgx.Row) error) {
	q.Query(func(rows pgx.Rows) error {
		return scan(batchRow{rows: rows, queued: q})
	})
}

func (q Queued) Query(read func(pgx.Rows) error) {
	q.query.Fn = func(results pgx.BatchResults) error {
		rows, err := results.Query()
		if err != nil {
			return q.failed(err)
		}
		defer rows.Close()
		if err := read(rows); err != nil {
			return err
		}
		rows.Close()
		return q.failed(rows.Err())
	}
}

type batchRow struct {
	rows   pgx.Rows
	queued Queued
}

func (r batchRow) Scan(dest ...any) error {
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return r.queued.failed(err)
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return r.queued.failed(err)
	}
	r.rows.Close()
	return r.queued.failed(r.rows.Err())
}

func (b *WriteBatch) Send(ctx context.Context, tx pgx.Tx) error {
	last := b.last
	b.last = nil
	for _, statement := range last {
		what, sql, args := statement.build(statement.values)
		b.queueWithOwner(statement.owner, what, sql, args)
	}
	if b.batch.Len() == 0 {
		return nil
	}
	queued, builds, owners := b.batch.QueuedQueries, b.builds, b.owners
	b.batch, b.builds, b.owners = pgx.Batch{}, nil, nil
	measured := make([]int, len(queued))
	for index := range measured {
		measured[index] = -1
	}
	size := func(index int) (int, error) {
		if measured[index] >= 0 {
			return measured[index], nil
		}
		if build := builds[index]; build != nil {
			arguments, err := build()
			if err != nil {
				return 0, err
			}
			queued[index].Arguments = arguments
		}
		bytes := 0
		for _, argument := range queued[index].Arguments {
			bytes += argumentBytes(argument)
		}
		measured[index] = bytes
		return bytes, nil
	}
	for start := 0; start < len(queued); {
		end, buildErr := partEnd(start, len(queued), sendBound, size)
		if end > start {
			batch := pgx.Batch{QueuedQueries: queued[start:end]}
			if err := tx.SendBatch(withQueueOwners(ctx, &batch, owners[start:end]), &batch).Close(); err != nil {
				return err
			}
			for index := start; index < end; index++ {
				queued[index].Arguments, queued[index] = nil, nil
			}
		}
		if buildErr != nil {
			return buildErr
		}
		start = end
	}
	return nil
}

const sendBound = 16 << 20

func partEnd(start, count, bound int, size func(index int) (int, error)) (int, error) {
	total := 0
	for index := start; index < count; index++ {
		bytes, err := size(index)
		if err != nil {
			return index, err
		}
		if index > start && total+bytes > bound {
			return index, nil
		}
		total += bytes
	}
	return count, nil
}

func argumentBytes(argument any) int {
	if bytes, known := knownArgumentBytes(argument, elementLengthBytes); known {
		return bytes
	}
	return valueBytes(reflect.ValueOf(argument))
}

const elementLengthBytes = 4

func valueBytes(value reflect.Value) int {
	switch value.Kind() {
	case reflect.Invalid:
		return 0
	case reflect.String:
		return value.Len()
	case reflect.Pointer, reflect.Interface:
		if value.IsNil() {
			return 0
		}
		return valueBytes(value.Elem())
	case reflect.Slice, reflect.Array:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return value.Len()
		}
		bytes := 0
		for index := range value.Len() {
			bytes += elementLengthBytes + valueBytes(value.Index(index))
		}
		return bytes
	default:
		return 8
	}
}

func RunWrite(ctx context.Context, tx pgx.Tx, write func(*WriteBatch) error) error {
	batch := NewWriteBatch(ctx)
	if err := write(&batch); err != nil {
		return batch.SendFailed(ctx, tx, err)
	}
	return batch.Send(ctx, tx)
}

func (b *WriteBatch) SendFailed(ctx context.Context, tx pgx.Tx, err error) error {
	b.last = nil
	if sendErr := b.Send(ctx, tx); sendErr != nil {
		return sendErr
	}
	return err
}
