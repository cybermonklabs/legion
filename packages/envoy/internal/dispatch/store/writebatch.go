package store

import (
	"context"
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
// run, or for none. It carries too whether the viewer of that context reads every row
// (ReadsEveryRow), which a writer reads off the batch in the same way. The zero WriteBatch is made
// for no run and for no viewer that reads every row.
type WriteBatch struct {
	batch pgx.Batch
	// builds holds, beside each statement queued, the function that builds its arguments when
	// Send reaches it (QueueBuilt), and nil for a statement queued with its arguments.
	builds []func() ([]any, error)
	// sections is where each owner section (QueueAsOwner) starts and ends: the index of its switch
	// to the owner and of its switch back, in the order queued.
	sections []ownerSection
	// owning is true while QueueAsOwner queues a section, so a section queued inside it is part of
	// it.
	owning    bool
	switching bool
	run       string
	everyRow  bool
}

// ownerSection is one owner section of a write phase (QueueAsOwner): the indexes of its two
// switches among the batch's statements.
type ownerSection struct {
	to, back int
	forced   bool
}

// QueueAsOwner queues the statements queue puts on b to run as the table owner, inside the write
// phase's own transaction and in its order: a switch to the owner before them,
// `set_config('role', 'none', true)`, and the switch back to RequestRole after them, which reads
// current_user again, both in the same pipelined batch. Send decides, as AsOwner does, whether the
// transaction it is given needs the switch (switchesToOwner): only one of RequestRole whose
// policies do not pass every row does, and on any other - the system pool's, one whose viewer
// reads every row, one inside AsOwner's rule - Send sends neither switch, and the statements run as
// the transaction runs. A section queued inside another is part of it.
//
// It is for the rows a request's own write derives from what the caller wrote, whose far end the
// request role may not see or no row holds: the reference rows of a source the caller writes, the
// tuples of its blocks' links, and the facts it states of the party it is made in the name of
// (graphstore.UncausedTuple.ToActor) - the person node and answered_by and decided_by tuples of an
// answer it settles, given in the name of a person the caller may not see (the approval carry's
// approver), the node of the session its route accepted as its actor, with that session's
// authored_by, alias_of and followed_by, which no viewer but the session's own sees while a project
// is private when a shared-token request names it in its body, and the node of the session a
// delivery attempt's stored row names, written once a settle reached it or its answer flips the
// attempt to sent, with that answer's delivered_to, since a session nothing ties to a project is
// seen by no viewer but its own while a project is private. No statement of those sections
// returns a row the request reads: what it writes is the hidden end's record of the caller's own
// write, and nothing of that end comes back. One section reads: an issue write's read of its own
// issue as the owner (api's ownerIssueRead), which goes into the write's event record alone and
// never into its answer, sent in the round trip of the write's own read of that issue under its
// viewer, so the two reads hold the write's transaction id for one round trip, not six statements.
//
// A statement that fails aborts the transaction, so nothing after it runs, as the owner or
// otherwise. A switch back that does not leave the transaction as RequestRole fails Send, and so
// does any failure Send meets between a switch to the owner it sent and the switch back it has
// read: Send then rolls the transaction back (rollbackBounded), as AsOwner does, so no later
// statement of the caller's runs as the owner.
func QueueAsOwner(b *WriteBatch, queue func(*WriteBatch)) {
	if b.owning {
		queue(b)
		return
	}
	b.owning = true
	section := ownerSection{to: b.batch.Len()}
	b.Queue("run a write's derived rows as the owner", `select set_config('role', 'none', true)`)
	queue(b)
	b.owning = false
	if b.batch.Len() == section.to+1 {
		// The section holds no statement: neither switch is queued.
		b.batch.QueuedQueries, b.builds = b.batch.QueuedQueries[:section.to], b.builds[:section.to]
		return
	}
	section.back = b.batch.Len()
	b.Queue("", `select set_config('role', $1, true), current_user::text`, RequestRole).QueryRow(func(row pgx.Row) error {
		var back string
		if err := row.Scan(nil, &back); err != nil {
			return fmt.Errorf("store: put %s back after a write's derived rows run as the owner: %w", RequestRole, err)
		}
		if back != RequestRole {
			return fmt.Errorf("store: after a write's derived rows run as the owner the transaction runs as %q, not %s; it is rolled back", back, RequestRole)
		}
		return nil
	})
	b.sections = append(b.sections, section)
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
// carries (RunOf), which the batch keeps for every statement queued on it (Run), and it keeps
// whether the viewer ctx carries reads every row (ReadsEveryRow).
func NewWriteBatch(ctx context.Context) WriteBatch {
	batch := WriteBatch{run: RunOf(ctx)}
	if viewed, ok := ctx.Value(viewerKey{}).(*viewerContext); ok {
		// Every form of a viewer's settings carries the same answer (newViewerContext), and a
		// viewer whose settings cannot be sent carries none, so it answers false.
		batch.everyRow = viewed.settings[asRequestRole].readsEveryRow()
	}
	return batch
}

// Run is the run of the command bar the batch's writes are made for, the empty string for none.
func (b *WriteBatch) Run() string { return b.run }

// ReadsEveryRow is whether the batch is built for a context whose viewer reads every row
// (model.Viewer.ReadsEveryRow): an open viewer while no project is private, to whom every policy
// passes every row by its fast path. It is what viewerSettings.readsEveryRow answers for that
// viewer, which is also what switchesToOwner reads off a transaction the request pool began under
// that context. Where it is true, Send sends no switch of an owner section (QueueAsOwner) on such a
// transaction, or on one the system pool began, which runs as the owner: each section runs as the
// statements around it run. So a writer that puts rows in an owner section only so that no policy
// filters them can queue those rows in its other statements on such a batch (graphstore's
// QueueNodes and QueueCaused). The zero WriteBatch answers false, and so does a batch built for a
// context with no viewer or with a viewer whose settings cannot be sent: on such a batch a writer
// keeps those rows in their owner sections.
func (b *WriteBatch) ReadsEveryRow() bool { return b.everyRow }

// LatestEventID is the SQL expression for the id of the event this session appended last: the
// events id sequence's currval, which the event's insert set (events.Broker.QueueAppend). A
// statement of a write phase that records the id of the event appended just before it - the
// references a write stamps with its event, an ask.opened payload's own id - names it so, rather
// than reading the id back in Go between the two statements. Nothing between the two may append
// another event.
//
// The currval is a scalar subquery so that a statement finding the event by it reads one row of
// events through its primary key. currval is volatile, and Postgres compares a column with a
// volatile expression row by row, so `events.id = currval(...)` read every row of events, the
// whole table on each review and each ask opened. An uncorrelated subquery runs at most once, when
// the statement first needs its value, and that value can be an index key: for
// `events.id = (select currval(...))` it runs as the index scan of events_pkey starts, and the
// scan reads the one row. It is the same value, since nothing in the statement draws from the
// sequence.
const LatestEventID = `(select currval(pg_get_serial_sequence('events', 'id')))`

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
// statement's callback as it reads its result. It returns the first failure: the first statement
// that failed (the server runs none after it) or the first callback that returned an error (whose
// later statements ran or were never sent, and are rolled back with the transaction the caller now
// abandons), whichever comes first in the batch. The batch is empty again afterwards. An empty
// batch sends nothing.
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
//
// A batch that holds an owner section (QueueAsOwner) asks first whether tx needs the switch
// (switchesToOwner): where it does not, the switches are dropped and nothing extra is sent; where
// it does, a failure between a switch to the owner it sent and the switch back it read rolls tx
// back before Send returns it.
func (b *WriteBatch) Send(ctx context.Context, tx pgx.Tx) error {
	if b.batch.Len() == 0 {
		return nil
	}
	queued, builds, sections := b.batch.QueuedQueries, b.builds, b.sections
	b.batch, b.builds, b.sections = pgx.Batch{}, nil, nil
	var owned *ownedSections
	if len(sections) > 0 {
		conditional := false
		for _, section := range sections {
			conditional = conditional || !section.forced
		}
		if conditional {
			switches, err := switchesToOwner(ctx, tx)
			if err != nil {
				return err
			}
			if !switches {
				queued, builds, sections = withoutSwitches(queued, builds, sections)
			}
		}
		owned = watchSections(queued, sections)
	}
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
		end, buildErr := partEnd(start, len(queued), sendBound, size)
		if end > start {
			batch := pgx.Batch{QueuedQueries: queued[start:end]}
			if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
				owned.abandon(ctx, tx, end)
				return err
			}
			for index := start; index < end; index++ {
				queued[index].Arguments, queued[index] = nil, nil
			}
		}
		if buildErr != nil {
			owned.abandon(ctx, tx, end)
			return buildErr
		}
		start = end
	}
	return nil
}

// ownedSections is the owner sections of a batch Send switches, and which of them Send has read
// back as RequestRole.
type ownedSections struct {
	sections []ownerSection
	back     []bool
}

// watchSections has each section's switch back record, once Send has read it as RequestRole, that
// the section is closed.
func watchSections(queued []*pgx.QueuedQuery, sections []ownerSection) *ownedSections {
	owned := &ownedSections{sections: sections, back: make([]bool, len(sections))}
	for index, section := range sections {
		read := queued[section.back].Fn
		queued[section.back].Fn = func(results pgx.BatchResults) error {
			if err := read(results); err != nil {
				return err
			}
			owned.back[index] = true
			return nil
		}
	}
	return owned
}

// abandon rolls tx back where Send fails, having sent the first sent statements of its batch, with
// a switch to the owner among them whose switch back it has not read: tx may run as the owner, and
// no later statement of the caller's may.
func (o *ownedSections) abandon(ctx context.Context, tx pgx.Tx, sent int) {
	if o == nil {
		return
	}
	for index, section := range o.sections {
		if section.to < sent && !o.back[index] {
			rollbackBounded(ctx, tx)
			return
		}
	}
}

func withoutSwitches(queued []*pgx.QueuedQuery, builds []func() ([]any, error), sections []ownerSection) ([]*pgx.QueuedQuery, []func() ([]any, error), []ownerSection) {
	forced := false
	for _, section := range sections {
		forced = forced || section.forced
	}
	if !forced {
		kept, keptBuilds := queued[:0], builds[:0]
		next, back := 0, false
		for index, query := range queued {
			if next < len(sections) {
				at := sections[next].to
				if back {
					at = sections[next].back
				}
				if index == at {
					if back {
						next++
					}
					back = !back
					continue
				}
			}
			kept, keptBuilds = append(kept, query), append(keptBuilds, builds[index])
		}
		return kept, keptBuilds, nil
	}
	dropped := make(map[int]bool, 2*len(sections))
	for _, section := range sections {
		if !section.forced {
			dropped[section.to], dropped[section.back] = true, true
		}
	}
	positions := make([]int, len(queued))
	kept, keptBuilds := queued[:0], builds[:0]
	for index, query := range queued {
		if dropped[index] {
			continue
		}
		positions[index] = len(kept)
		kept, keptBuilds = append(kept, query), append(keptBuilds, builds[index])
	}
	keptSections := sections[:0]
	for _, section := range sections {
		if section.forced {
			section.to, section.back = positions[section.to], positions[section.back]
			keptSections = append(keptSections, section)
		}
	}
	return kept, keptBuilds, keptSections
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
// is the first failure of the write phase, which the caller answers as it always has.
func (b *WriteBatch) SendFailed(ctx context.Context, tx pgx.Tx, err error) error {
	if sendErr := b.Send(ctx, tx); sendErr != nil {
		return sendErr
	}
	return err
}
