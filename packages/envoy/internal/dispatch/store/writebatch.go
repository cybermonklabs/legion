package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type WriteBatch struct {
	batch  pgx.Batch
	builds []func() ([]any, error)
	last   []*lastStatement
	run    string
	locks  queuedLocks
	owners []Owner
	rows   []*pgx.QueuedQuery
	keys   advisorystore.Batch
	waits  []namedKeyWait

	ownerRules []ownerrule.Rule
	switches   []ownerSwitches
	asOwner    bool
}

type namedKeyWait struct {
	answer *advisorystore.KeyAnswer
	what   string
}

func (b *WriteBatch) queueOwnerWait(what string, owners []Owner) {
	keys := ownerKeys(owners)
	restore := queueAround(func(sql string) { b.Queue("lift a lock wait's default statement_timeout", sql) }, LiftDefaultStatementTimeout)
	answer := b.keys.QueueKeys(&b.batch, advisorystore.WaitKeys(keys, turnExclusive.each(len(keys))))
	b.builds = append(b.builds, nil)
	b.waits = append(b.waits, namedKeyWait{answer: answer, what: what})
	restore()
}

func nameFailedWait(waits []namedKeyWait, err error) error {
	for _, wait := range waits {
		if answered := wait.answer.Err(); answered != nil && errors.Is(err, answered) {
			return fmt.Errorf("%s: %w", wait.what, err)
		}
	}
	return err
}

type lastStatement struct {
	key     string
	values  []any
	build   func(values []any) (what, sql string, args []any)
	asOwner bool
}

// QueueLast groups values by key and execution role, then builds one statement per group after
// the batch's ordinary statements. An owner scope must survive deferral so private maintenance
// cannot run after its authorization's role switches have already closed.
func (b *WriteBatch) QueueLast(key string, value any, build func(values []any) (what, sql string, args []any)) {
	for _, last := range b.last {
		if last.key == key && last.asOwner == b.asOwner {
			last.values = append(last.values, value)
			return
		}
	}
	b.last = append(b.last, &lastStatement{key: key, values: []any{value}, build: build, asOwner: b.asOwner})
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

// QueueLockRows queues sql, a statement that ends with the clause of its row lock (for update, for
// share). Sent while BeginInTurn opens its transaction, the statement only tries, as LockRows does.
func (b *WriteBatch) QueueLockRows(what, sql string, args ...any) Queued {
	queued := b.Queue(what, sql, args...)
	b.rows = append(b.rows, queued.query)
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
	owners, rows := b.owners, b.rows
	b.owners, b.rows = nil, nil
	turn := openingTurn(tx)
	if turn == nil {
		return b.send(ctx, tx)
	}
	if err := LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	if len(rows) == 0 {
		return b.send(ctx, tx)
	}
	for _, row := range rows {
		row.SQL += onlyTried
	}
	return turn.tryRows(func() error { return b.send(ctx, tx) })
}

func (b *WriteBatch) send(ctx context.Context, tx pgx.Tx) error {
	b.locks.sent(tx)
	last := b.last
	b.last = nil
	for _, statement := range last {
		what, sql, args := statement.build(statement.values)
		if statement.asOwner {
			queueAsOwner(b, func(b *WriteBatch) { b.Queue(what, sql, args...) })
		} else {
			b.Queue(what, sql, args...)
		}
	}
	queued, builds, rules, switches, keys, waits := b.batch.QueuedQueries, b.builds, b.ownerRules, b.switches, b.keys, b.waits
	b.batch, b.builds, b.ownerRules, b.switches, b.keys, b.waits = pgx.Batch{}, nil, nil, nil, advisorystore.Batch{}, nil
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
			if err := keys.Send(ctx, tx, &batch).Close(); err != nil {
				if len(switches) > 0 {
					RollbackDetached(ctx, tx)
				}
				return nameFailedWait(waits, err)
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
