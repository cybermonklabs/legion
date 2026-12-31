package store

import (
	"context"
	"fmt"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type WriteBatch struct {
	batch  pgx.Batch
	builds []func() ([]any, error)
	last   []*lastStatement
	run    string
	locks  queuedLocks

	ownerRules []OwnerRule
	switches   []ownerSwitches
	asOwner    bool
}

type lastStatement struct {
	key    string
	values []any
	build  func(values []any) (what, sql string, args []any)
}

func (b *WriteBatch) QueueLast(key string, value any, build func(values []any) (what, sql string, args []any)) {
	for _, last := range b.last {
		if last.key == key {
			last.values = append(last.values, value)
			return
		}
	}
	b.last = append(b.last, &lastStatement{key: key, values: []any{value}, build: build})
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

// WithoutRun runs step while the batch names no run, so that no write step queues names one: a
// batch can carry the close that a run made beside the edits of other people that the close saves.
func (b *WriteBatch) WithoutRun(step func(*WriteBatch) error) error {
	run := b.run
	b.run = ""
	defer func() { b.run = run }()
	return step(b)
}

const LatestEventID = `(select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id')))`

type Queued struct {
	query *pgx.QueuedQuery
	what  string
}

func (b *WriteBatch) Queue(what, sql string, args ...any) Queued {
	queued := Queued{query: b.batch.Queue(sql, args...), what: what}
	b.builds = append(b.builds, nil)
	queued.Exec(nil)
	return queued
}

func (b *WriteBatch) QueueBuilt(what, sql string, build func() ([]any, error)) Queued {
	queued := Queued{query: b.batch.Queue(sql), what: what}
	b.builds = append(b.builds, func() ([]any, error) {
		arguments, err := build()
		return arguments, queued.failed(err)
	})
	queued.Exec(nil)
	return queued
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
	b.locks.sent(tx)
	last := b.last
	b.last = nil
	for _, statement := range last {
		what, sql, args := statement.build(statement.values)
		b.Queue(what, sql, args...)
	}
	queued, builds, rules, switches := b.batch.QueuedQueries, b.builds, b.ownerRules, b.switches
	b.batch, b.builds, b.ownerRules, b.switches = pgx.Batch{}, nil, nil, nil
	for _, rule := range rules {
		if err := checkOwnerRule(ctx, rule); err != nil {
			return err
		}
	}
	if len(queued) == 0 {
		return nil
	}
	if len(switches) > 0 && requestRoleOf(tx) == nil {
		queued, builds = withoutSwitches(queued, builds, switches)
		switches = nil
	}
	measured, bytes := -1, 0
	size := func(index int) (int, error) {
		if index == measured {
			return bytes, nil
		}
		if build := builds[index]; build != nil {
			arguments, err := build()
			if err != nil {
				return 0, err
			}
			queued[index].Arguments = arguments
			builds[index] = nil
		}
		bytes = argumentsBytes(queued[index].Arguments)
		measured = index
		return bytes, nil
	}
	lifted := false
	for start := 0; start < len(queued); {
		end, nextLifted, buildErr := partEnd(queued, start, sendBound, size, lifted)
		if end > start {
			batch := pgx.Batch{QueuedQueries: queued[start:end]}
			send := func() error { return tx.SendBatch(ctx, &batch).Close() }
			if report := OneByOne.Load(); report != nil {
				send = func() error { return sendOneByOne(ctx, tx, queued[start:end], *report) }
			}
			if err := send(); err != nil {
				if len(switches) > 0 {
					RollbackDetached(ctx, tx)
				}
				return err
			}
			for index := start; index < end; index++ {
				queued[index].Arguments, queued[index] = nil, nil
			}
		}
		if buildErr != nil {
			if leftAsOwner(switches, end) {
				RollbackDetached(ctx, tx)
			}
			return buildErr
		}
		start, lifted = end, nextLifted
	}
	return nil
}

const sendBound = 16 << 20

func partEnd(queued []*pgx.QueuedQuery, start, bound int, size func(index int) (int, error), lifted bool) (int, bool, error) {
	beganLifted := lifted
	total := 0
	for index := start; index < len(queued); index++ {
		bytes, err := size(index)
		if err != nil {
			return index, lifted, err
		}
		if index > start && total+bytes > bound {
			return index, lifted, nil
		}
		total += bytes
		switch queued[index].SQL {
		case LiftDefaultStatementTimeout:
			lifted = true
			if !beganLifted && index+1 < len(queued) && mayDependOnRelation(queued[index+1].SQL) {
				return index + 1, lifted, nil
			}
		case RestoreStatementTimeout:
			lifted = false
		}
	}
	return len(queued), lifted, nil
}

func argumentsBytes(arguments []any) int {
	bytes := 0
	for _, argument := range arguments {
		bytes += argumentBytes(argument)
	}
	return bytes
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

// OneByOne, when it is set, has every statement of a write batch sent alone and reported.
var OneByOne atomic.Pointer[func(sql string, arguments int, took time.Duration, logged int64)]

func sendOneByOne(ctx context.Context, tx pgx.Tx, queued []*pgx.QueuedQuery, report func(string, int, time.Duration, int64)) error {
	position := func() (at int64, err error) {
		err = tx.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0')::bigint`).Scan(&at)
		return at, err
	}
	for _, query := range queued {
		sql, arguments := query.SQL, argumentsBytes(query.Arguments)
		before, err := position()
		if err != nil {
			return err
		}
		start := time.Now()
		if err := tx.SendBatch(ctx, &pgx.Batch{QueuedQueries: []*pgx.QueuedQuery{query}}).Close(); err != nil {
			return err
		}
		took := time.Since(start)
		after, err := position()
		if err != nil {
			return err
		}
		report(sql, arguments, took, after-before)
	}
	return nil
}
