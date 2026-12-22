package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// WriteBatch is a transaction's write phase as its writers queue it: every write statement, in
// the order the transaction made its writes, sent to Postgres as one pipelined batch (Send), or,
// for a phase of thousands of rows, as a few in a row. The server runs the statements back to back
// and the client reads their results only once all of them have run, so no Go code of this
// process - no scheduling delay of the goroutine that sent them - comes between two of them while
// the transaction holds its transaction id, but for the round trip between two batches of such a
// phase.
//
// A statement's arguments are therefore known before the batch is sent. A value a later statement
// needs from an earlier one - an appended event's sequence or id, a row's timestamp - is derived in
// the later statement's SQL from what the earlier one left (the owner row's last_seq, the events
// id sequence's currval), never read back in Go between them. A value the caller needs once the
// batch has run - an event's id, a returned timestamp - is read by the statement's callback (Exec,
// QueryRow, Query), which runs as Send reads that statement's result, in statement order.
//
// A batch is built for the context its transaction serves (NewWriteBatch) and carries the run of
// the command bar that context names (Run), so a writer that queues on it reads the run off the
// batch rather than off a context of its own: every statement of one write phase is made for one
// run, or for none. The zero WriteBatch is made for no run.
type WriteBatch struct {
	batch pgx.Batch
	// builds holds, beside each statement queued, the function that builds its arguments when
	// Send reaches it (QueueBuilt), and nil for a statement queued with its arguments.
	builds []func() ([]any, error)
	// cuts are the statement counts after which Send ends a batch, two for each run of tries queued
	// one after another (QueueTry): the run's bound ends one and its restore the next, so the run's
	// statements are parsed and run under the bound.
	cuts []int
	// last holds the statements Send sends after every other statement (QueueLast), in the order
	// their keys were first queued.
	last []*lastStatement
	run  string
}

// lastStatement is one statement QueueLast names: its key, every value the batch's writers queued
// under it, in the order they queued them, and the build that makes the statement of them.
type lastStatement struct {
	key    string
	values []any
	build  func(values []any) (what, sql string, args []any)
}

// QueueLast adds value to the statement queued under key, which Send sends once, after every
// other statement of the batch, made by build from every value queued under key, in the order
// they were queued; a key queued again keeps the build it was first queued with. A statement that
// takes rows a transaction can hold while it waits on a row this batch takes - a counter that
// every writer of a list raises at its commit - is queued so. Placed by each writer among its own
// statements, it would take those rows between two of them, before the batch had taken every
// lock its other statements take, and the batch and a writer holding one of those later rows
// could each wait on the other. Sent last, it takes them after every other lock of the batch, in
// the one order its build gives. It is sent as a try: a writer that holds no lock this batch's
// transaction holds can hold such a row to its commit, so a row held ends Send with ErrRowsBusy,
// and the caller rolls back, waits for it outside (Pool.WaitForRefusedTry) and writes again. The
// try's bound and restore go in the batch with it, after the batch's writes, so the write phase
// stays one batch inside the transaction's xid window: on a connection that has not prepared the
// statements, pgx parses every statement of the batch before any of them runs, before the first
// write takes the transaction's id, and that parse can wait only behind a DDL-class table lock,
// which Dispatch's migration runner holds in tries of at most 500 ms. The row locks the try
// exists for are taken as it runs, under its bound.
func (b *WriteBatch) QueueLast(key string, value any, build func(values []any) (what, sql string, args []any)) {
	for _, last := range b.last {
		if last.key == key {
			last.values = append(last.values, value)
			return
		}
	}
	b.last = append(b.last, &lastStatement{key: key, values: []any{value}, build: build})
}

// runContextKey is the context key WithRun carries a run under.
type runContextKey struct{}

// WithRun is ctx carrying run, the uuid of a run of the command bar - its interaction node's id,
// in the lowercase form Postgres writes a uuid as text - for which every write made on that
// context is made: a batch built for it carries the run (NewWriteBatch), and the graph store's
// writers name each node such a write changes as changed by it. It is the one way a run reaches
// a write. Its caller has proved the run live and the caller's own (api's withinGoingRun); nothing
// here asks either again. The empty run is no run, so WithRun(ctx, "") takes a run off ctx.
func WithRun(ctx context.Context, run string) context.Context {
	return context.WithValue(ctx, runContextKey{}, run)
}

// RunOf is the run ctx carries (WithRun), and the empty string where it carries none.
func RunOf(ctx context.Context) string {
	run, _ := ctx.Value(runContextKey{}).(string)
	return run
}

// NewWriteBatch is an empty write phase built for ctx: its writes are made for the run ctx
// carries (RunOf), which the batch keeps for every statement queued on it (Run).
func NewWriteBatch(ctx context.Context) WriteBatch {
	return WriteBatch{run: RunOf(ctx)}
}

// Run is the run of the command bar the batch's writes are made for, the empty string for none.
func (b *WriteBatch) Run() string { return b.run }

// LatestEventID is the SQL expression for the id of the event this session appended last: the
// events id sequence's currval, which the event's insert set (events.Broker.QueueAppend). A
// statement of a write phase that records the id of the event appended just before it - the
// references a write stamps with its event, an ask.opened payload's own id - names it so, rather
// than reading the id back in Go between the two statements. Nothing between the two may append
// another event. Both functions are named in pg_catalog: a bare name resolves by the search path
// and by argument type, so a currval(text) of another schema, or a pg_get_serial_sequence of one
// placed before pg_catalog, would be called instead and could draw from the sequence.
//
// The currval is a scalar subquery so that a statement finding the event by it reads one row of
// events through its primary key. currval is volatile, and Postgres compares a column with a
// volatile expression row by row, so `events.id = currval(...)` read every row of events, the
// whole table on each review and each ask opened. An uncorrelated subquery runs at most once, when
// the statement first needs its value, and that value can be an index key: for
// `events.id = (select currval(...))` it runs as the index scan of events_pkey starts, and the
// scan reads the one row. It is the same value, since nothing in the statement draws from the
// sequence.
const LatestEventID = `(select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id')))`

// Queued is one statement of a WriteBatch. Unless one of its methods says otherwise, its result is
// read as an Exec's and dropped.
type Queued struct {
	query *pgx.QueuedQuery
	what  string
}

// Queue adds sql with args after every statement queued so far. A failure of the statement itself
// comes back from Send wrapped as what failed ("what: err"); an empty what returns it unchanged,
// as a statement run on its own would.
func (b *WriteBatch) Queue(what, sql string, args ...any) Queued {
	queued := Queued{query: b.batch.Queue(sql, args...), what: what}
	b.builds = append(b.builds, nil)
	queued.Exec(nil)
	return queued
}

// QueueBuilt is Queue for a statement whose arguments build returns when Send reaches it, rather
// than now: a write of thousands of rows queues its statements with the rows they read, and the
// rows are held as arguments only for the part Send is sending, and for the statement after it,
// which Send builds to measure, and are dropped once that part has run. build reads the rows as
// they stand then, so they must not change after this call. Its error, wrapped as what failed,
// ends Send as a statement's own failure would: after the statements queued before it, whose
// own failure comes first.
func (b *WriteBatch) QueueBuilt(what, sql string, build func() ([]any, error)) Queued {
	queued := Queued{query: b.batch.Queue(sql), what: what}
	b.builds = append(b.builds, func() ([]any, error) {
		arguments, err := build()
		return arguments, queued.failed(err)
	})
	queued.Exec(nil)
	return queued
}

// QueueTry is Queue for a write whose row another process can hold: the statement runs under a
// lock_timeout of 1 ms, the transaction's own set back after it (rowTrySet, rowTryRestore), and a
// lock it was refused ends Send with ErrRowsBusy carrying the statement and its arguments. The
// caller rolls its transaction back, waits for the lock outside any transaction
// (Pool.WaitForRefusedTry) and runs the write again. Tries queued one after another are a run that
// shares one bound and one restore, so a run adds two statements to its transaction, not two for
// each try. Send sends the run's bound in a batch that ends with it, and the run's statements with
// its restore in a batch of their own: pgx describes a statement it has not prepared in a round
// trip before its batch runs, and that parse takes the statement's table locks, so the bound must
// be in force before the batch that holds the statements is sent.
func (b *WriteBatch) QueueTry(what, sql string, args ...any) {
	if count := len(b.cuts); count > 0 && b.cuts[count-1] == b.batch.Len() {
		// The batch ends with the restore of the try before this one, which this one joins: the
		// restore moves after it.
		last := b.batch.Len() - 1
		b.batch.QueuedQueries, b.builds, b.cuts = b.batch.QueuedQueries[:last], b.builds[:last], b.cuts[:count-1]
	} else {
		b.Queue("", rowTrySet)
		b.cuts = append(b.cuts, b.batch.Len())
	}
	b.queueTried(what, sql, args...)
	b.Queue("", rowTryRestore)
	b.cuts = append(b.cuts, b.batch.Len())
}

// queueTried queues sql as a try's statement: a lock it is refused ends Send with ErrRowsBusy
// carrying the statement and its arguments, for Pool.WaitForRefusedTry.
func (b *WriteBatch) queueTried(what, sql string, args ...any) {
	queued := b.Queue(what, sql, args...)
	queued.query.Fn = func(results pgx.BatchResults) error {
		_, err := results.Exec()
		if IsLockNotAvailable(err) {
			return &busyInsert{tries: []heldTry{{statement: sql, args: args}}, cause: queued.failed(err)}
		}
		return queued.failed(err)
	}
}

// failed is err, the statement's own failure, wrapped as what failed.
func (q Queued) failed(err error) error {
	if err == nil || q.what == "" {
		return err
	}
	return fmt.Errorf("%s: %w", q.what, err)
}

// Exec hands the statement's command tag to fn once it has run; nil drops it. fn's error stops the
// batch's reading and is what Send returns, unchanged.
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

// Query hands the statement's rows to read once it has run. read's error stops the batch's reading
// and is what Send returns, unchanged; a failure the rows report once read returned is wrapped as
// what failed.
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

// Send sends every queued statement to tx and reads their results in order, running each
// statement's callback as it reads its result, and sends the statements queued with QueueLast
// after all of them, in the order their keys were first queued, as one run of tries under one
// bound and one restore in the same batch (QueueLast says why). It returns the first failure: the
// first statement that failed (the server runs none after it) or the first callback that returned
// an error (whose later statements ran or were never sent, and are rolled back with the
// transaction the caller now abandons), whichever comes first in the batch. The batch is empty
// again afterwards. An empty batch sends nothing.
//
// The statements go as one pipelined batch while their arguments come to sendBound or less, which
// is every write phase but the few that carry thousands of rows. A larger one goes as several
// batches in a row, each read before the next is sent (partEnd): pgx encodes the whole of a batch
// into one buffer before it sends any of it, beside each statement's own encoding of its
// arguments, so a version of 150,000 blocks held some 740 MB of encoded statements at once as one
// batch. In parts it holds one part's. A statement queued with QueueBuilt has its arguments built
// as its part is cut, and every statement's arguments are dropped once its part has run, so a
// write's rows are held as arguments only for the part that sends them and for the statement
// after it, which partEnd builds to measure. A build that fails sends the statements before it
// first, so their own failure, where one fails, is the one Send returns. The round trip between
// two parts is the one gap the order above allows, and it is taken only by a write phase whose
// statements run for seconds on their own.
func (b *WriteBatch) Send(ctx context.Context, tx pgx.Tx) error {
	last := b.last
	b.last = nil
	if len(last) > 0 {
		b.Queue("", rowTrySet)
		for _, statement := range last {
			what, sql, args := statement.build(statement.values)
			b.queueTried(what, sql, args...)
		}
		b.Queue("", rowTryRestore)
	}
	if b.batch.Len() == 0 {
		return nil
	}
	queued, builds, cuts := b.batch.QueuedQueries, b.builds, b.cuts
	b.batch, b.builds, b.cuts = pgx.Batch{}, nil, nil
	// measured is each statement's argument bytes once its arguments are built, -1 before: partEnd
	// asks the size of the statement that starts the next part as well.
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
		limit := len(queued)
		for _, cut := range cuts {
			if cut > start {
				limit = cut
				break
			}
		}
		end, buildErr := partEnd(start, limit, sendBound, size)
		if end > start {
			batch := pgx.Batch{QueuedQueries: queued[start:end]}
			if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
				if refused := refusedAtParse(queued, cuts, start, end, err); refused != nil {
					return refused
				}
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

// refusedAtParse is the refusal, as a *busyInsert carrying its tries in order, of a part of Send's,
// queued[start:end], that holds tries of a run (QueueTry, cuts) and ended with err, a lock it was
// refused that no try's own reader answered: a refusal at a statement's parse, which ends the
// batch before any of its readers runs and names no statement, so the probe waits on each try the
// part held (probeHeldInsert). It is nil for any other part or error.
func refusedAtParse(queued []*pgx.QueuedQuery, cuts []int, start, end int, err error) error {
	var busy *busyInsert
	if !IsLockNotAvailable(err) || errors.As(err, &busy) {
		return nil
	}
	for index := 0; index+1 < len(cuts); index += 2 {
		first, restore := cuts[index], cuts[index+1]-1
		if start < first || start >= restore {
			continue
		}
		tries := make([]heldTry, 0, min(end, restore)-start)
		for at := start; at < min(end, restore); at++ {
			tries = append(tries, heldTry{statement: queued[at].SQL, args: queued[at].Arguments})
		}
		return &busyInsert{tries: tries, cause: err}
	}
	return nil
}

// sendBound is the most argument bytes (argumentBytes) one batch of a write phase carries, past
// which Send sends the rest as another batch. A statement whose own arguments pass it is a batch
// of its own.
const sendBound = 16 << 20

// partEnd is the end of the batch Send sends from statement start of count: as many statements
// as fit in bound together, and a statement past bound on its own. size gives a statement's
// argument bytes, and is asked once for each statement in order, the one past the batch included,
// which is the next batch's first. Where size fails, the end is that statement, so the batch is
// the statements before it, and the failure comes back beside it.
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

// argumentBytes is about how many bytes pgx sends for argument: a string's or a byte slice's
// length, an array's elements with the four bytes of length the wire puts before each, and eight
// for any other value. It reads the arrays of text and bytes the store's large writes bind, which
// is where a write phase's size is; a value pgx encodes as JSON from a map or a struct counts as
// one scalar, so a phase of many of those can pass sendBound before Send cuts it.
func argumentBytes(argument any) int {
	if bytes, known := knownArgumentBytes(argument, elementLengthBytes); known {
		return bytes
	}
	return valueBytes(reflect.ValueOf(argument))
}

// elementLengthBytes is the length the wire carries before each element of an array.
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

// RunWrite runs write's statements in tx at once, as a batch of their own (Send) built for ctx
// (NewWriteBatch): what a write step does in a transaction that queues no write phase.
func RunWrite(ctx context.Context, tx pgx.Tx, write func(*WriteBatch) error) error {
	batch := NewWriteBatch(ctx)
	if err := write(&batch); err != nil {
		return batch.SendFailed(ctx, tx, err)
	}
	return batch.Send(ctx, tx)
}

// SendFailed ends a batch whose building failed with err partway: it sends what was queued before
// the failure and returns the first failure among those statements, else err. Run one at a time,
// those statements would have run before the write that failed was reached, so one of them failing
// is the first failure of the write phase, which the caller answers as it always has. The
// statements queued with QueueLast are dropped: they belong after the whole write phase, which
// never ran, and one of them failing would stand in for err.
func (b *WriteBatch) SendFailed(ctx context.Context, tx pgx.Tx, err error) error {
	b.last = nil
	if sendErr := b.Send(ctx, tx); sendErr != nil {
		return sendErr
	}
	return err
}
