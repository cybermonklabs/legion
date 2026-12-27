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
	last   []*lastStatement
	run    string
	graph  graphRegistration
	spec   *specWrites
}

type specWrites struct {
	issues []string
	finish func(context.Context, pgx.Tx, []string) error
}

// SpecWriter collects the issue keys returned by this batch's head locks.
// The transaction computes each issue's digest once, after its last batch.
func (b *WriteBatch) SpecWriter(finish func(context.Context, pgx.Tx, []string) error) func(string) {
	if b.spec == nil {
		b.spec = &specWrites{finish: finish}
	}
	work := b.spec
	return func(issue string) { work.issues = append(work.issues, issue) }
}

// RegisterGraphNode registers on the batch one node its statements write a row of, or the
// from-end of a tuple they append. A node of a document - an artifact, a block - takes its
// document's gate shared unless the batch registers that document exclusively.
func (b *WriteBatch) RegisterGraphNode(kind, id string) {
	node := GraphNode{Kind: kind, ID: id}
	if nodes := b.graph.nodes; len(nodes) == 0 || nodes[len(nodes)-1] != node {
		b.graph.nodes = append(nodes, node)
	}
}

// RegisterGraphDocument registers on the batch the gate of one document, by its document id (an
// artifact's ref_key), exclusively where exclusive says so: an exclusive gate is what lets a
// later batch of the same transaction lock a node of that document it did not declare.
func (b *WriteBatch) RegisterGraphDocument(id string, exclusive bool) {
	b.graph.documents = append(b.graph.documents, graphDocument{id: id, exclusive: exclusive})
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
	return b.send(ctx, tx, false)
}

// SendLast is Send for the last write batch of tx before its commit, in which nothing is written
// after it: in a graph transaction that is open, or that this batch opens, it sends the commit
// tail after the batch's own statements (lastBatchTail) - the head update of every node the
// transaction holds, the flush of its deferred constraint groups and the seal - so the commit
// that follows sends COMMIT alone, and the write phase holds its transaction id for this one
// batch and the COMMIT. Any later batch of tx is refused (ErrGraphTransactionSealed). A
// transaction that takes a BeforeCommit step gets its tail at the commit, after the step, as does
// one whose last batch is empty: SendLast is then Send.
func (b *WriteBatch) SendLast(ctx context.Context, tx pgx.Tx) error {
	return b.send(ctx, tx, true)
}

// send is Send, with the commit tail after the batch's statements where last says so (SendLast).
func (b *WriteBatch) send(ctx context.Context, tx pgx.Tx, last bool) error {
	registration := b.graph
	b.graph = graphRegistration{}
	lastStatements := b.last
	b.last = nil
	for _, statement := range lastStatements {
		what, sql, args := statement.build(statement.values)
		b.Queue(what, sql, args...)
	}
	if b.batch.Len() == 0 {
		return nil
	}
	queued, builds := b.batch.QueuedQueries, b.builds
	b.batch, b.builds = pgx.Batch{}, nil
	if b.spec != nil {
		tracked, place := graphPlaceOf(tx)
		if place == graphSavepoint {
			return ErrGraphWriteInSavepoint
		}
		if place != graphTop {
			return ErrGraphForeignTransaction
		}
		work := b.spec
		b.spec = nil
		if tracked.spec == nil {
			tracked.spec = &specWrites{finish: work.finish}
		}
		defer func() { tracked.spec.issues = append(tracked.spec.issues, work.issues...) }()
	}
	var tail []*pgx.QueuedQuery
	if last {
		tail = lastBatchTail(tx, registration)
	}
	prefix, err := graphPrefix(tx, registration)
	if err != nil {
		return err
	}
	if prefix != nil {
		queued = append([]*pgx.QueuedQuery{prefix}, queued...)
		builds = append([]func() ([]any, error){nil}, builds...)
	}
	if len(tail) > 0 {
		queued = append(queued, tail...)
		builds = append(builds, make([]func() ([]any, error), len(tail))...)
	}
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
			if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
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

// RunLastWrite is RunWrite for the last write batch of tx before its commit (SendLast): an opened
// graph transaction's commit tail goes at the end of the batch.
func RunLastWrite(ctx context.Context, tx pgx.Tx, write func(*WriteBatch) error) error {
	batch := NewWriteBatch(ctx)
	if err := write(&batch); err != nil {
		return batch.SendFailed(ctx, tx, err)
	}
	return batch.SendLast(ctx, tx)
}

func (b *WriteBatch) SendFailed(ctx context.Context, tx pgx.Tx, err error) error {
	b.last = nil
	if sendErr := b.Send(ctx, tx); sendErr != nil {
		return sendErr
	}
	return err
}
