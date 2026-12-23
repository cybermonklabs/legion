package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

// censusTransaction is the transaction the census opens around a bare statement or a bare batch,
// so that what the statement holds is still held when it is sampled.
var censusTransaction = pgx.TxOptions{
	BeginQuery: txrecord.CensusComment + " begin", CommitQuery: txrecord.CensusComment + " commit",
}

// sampleBareBatch runs a bare batch under the census. A pipeline runs its items in one transaction:
// the implicit one its one Sync ends, or, in a self-contained batch, the one the batch's own begin
// and commit bound. The census runs the items in that same transaction, one at a time: in a census
// transaction around them, as around a bare statement (observeBare), or, for a self-contained
// batch, in a transaction that stands for the batch's own: the pool begins it as the batch's begin
// would ("begin"), the batch's begin answers BEGIN, and its commit commits it. A batch holding an
// item that is not a read and does not run in a transaction (runsAlikeInATransaction) is sent as it
// is, unobserved.
func (p *Pool) sampleBareBatch(ctx context.Context, census *txrecord.Census, batch *pgx.Batch) pgx.BatchResults {
	if batch.Len() == 0 {
		return p.pgxFor(ctx).SendBatch(ctx, batch)
	}
	contained := selfContainedBatch(batch)
	options := pgx.TxOptions{}
	if !contained {
		for _, item := range batch.QueuedQueries {
			if !runsAlikeInATransaction(item.SQL) && ClassOf(item.SQL) != Read {
				unobservedBatch(census, batch, txrecord.UnobservedBare)
				return p.pgxFor(ctx).SendBatch(ctx, batch)
			}
		}
		options = censusTransaction
	}
	tx, err := p.pgxFor(ctx).BeginTx(ctx, options)
	if err != nil {
		unobservedBatch(census, batch, txrecord.UnobservedFailed)
		return errBatchResults{err: err}
	}
	return sampleBatch(ctx, census, batch, tx, contained, func(err error) error { return finishObservedTransaction(ctx, tx, err) })
}

// unobservedBatch tells census it observed nothing of any item of batch, for cause.
func unobservedBatch(census *txrecord.Census, batch *pgx.Batch, cause txrecord.Unobserved) {
	for _, item := range batch.QueuedQueries {
		recordUnobserved(census, RanStatement{SQL: item.SQL}, cause)
	}
}

// sampleBatch runs batch's items under the census one at a time in tx, and samples the backend
// before and after each item but a self-contained batch's begin and commit (contained) and a
// conflict the attempt's fault put in an item's place. In a pipeline the server can be running item
// i+1 when the client reads item i's result, so no sample taken from outside the pipeline could
// tell their locks apart. With one item to a round trip, the server runs no item while a sample
// reads it.
//
// The items run in the transaction the pipeline would have run them in, and the batch answers as
// pgx's pipeline does. Each result comes in order. From the first error on, a read answers that
// error. That error can be an item's own, which the database refused, or a client's (a callback's,
// or a scan's). The two differ in what the server runs. After an item fails, the server skips the
// items after it and the transaction rolls back. After a client's error, the server runs every item
// and commits. So Close runs the items not read yet: with the callback each was queued with until
// the first error, and then, unless an item failed, the rest with no callback. end, when not nil
// and not already run by a self-contained batch's commit, then ends tx: it rolls back after an
// item's failure and commits otherwise.
func sampleBatch(ctx context.Context, census *txrecord.Census, batch *pgx.Batch, tx pgx.Tx, contained bool, end func(error) error) pgx.BatchResults {
	return &sampledBatch{ctx: ctx, census: census, tx: tx, contained: contained, end: end, items: batch.QueuedQueries}
}

type sampledBatch struct {
	ctx       context.Context
	census    *txrecord.Census
	tx        pgx.Tx
	contained bool
	end       func(error) error
	items     []*pgx.QueuedQuery
	next      int
	pending   pgx.Rows
	// err is the first error, which each later read answers.
	err error
	// failed is whether an item failed, so no later item runs and end rolls back.
	failed bool
	closed bool
}

func (b *sampledBatch) answer(err error) {
	if b.err == nil {
		b.err = err
	}
}

// itemFailed records err, an item's own failure, which ends the items after it.
func (b *sampledBatch) itemFailed(err error) {
	if err != nil {
		b.answer(err)
		b.failed = true
	}
}

// fromTheItem reports whether err, read from an item's rows, is the item's own failure rather than
// a client's: the database's refusal, or a connection that is gone. A scan's error is the client's.
func (b *sampledBatch) fromTheItem(err error) bool {
	var refusal *pgconn.PgError
	return errors.As(err, &refusal) || b.tx.Conn().IsClosed()
}

func (b *sampledBatch) closeRows() {
	if b.pending != nil {
		b.pending.Close()
		if err := b.pending.Err(); err != nil {
			if b.fromTheItem(err) {
				b.itemFailed(err)
			} else {
				b.answer(err)
			}
		}
		b.pending = nil
	}
}

func (b *sampledBatch) take() (int, error) {
	b.closeRows()
	if b.err != nil {
		return 0, b.err
	}
	if b.closed || b.next == len(b.items) {
		return 0, errors.New("no more results in batch")
	}
	b.next++
	return b.next - 1, nil
}

func (b *sampledBatch) observe(i int) *statementObservation {
	if strings.HasPrefix(b.items[i].SQL, conflictComment) {
		return nil
	}
	return observeStatement(b.census, b.ctx, b.tx, RanStatement{SQL: b.items[i].SQL})
}

// control answers item i when it is a self-contained batch's begin or commit, which the census's
// transaction stands for: the begin sends nothing, and the commit ends that transaction.
func (b *sampledBatch) control(i int) (pgconn.CommandTag, error, bool) {
	switch {
	case !b.contained || 0 < i && i < len(b.items)-1:
		return pgconn.CommandTag{}, nil, false
	case i == 0:
		recordUnobserved(b.census, RanStatement{SQL: b.items[i].SQL}, txrecord.UnobservedTransactionControl)
		return pgconn.NewCommandTag("BEGIN"), nil, true
	default:
		recordUnobserved(b.census, RanStatement{SQL: b.items[i].SQL}, txrecord.UnobservedTransactionControl)
		return pgconn.NewCommandTag("COMMIT"), b.endTransaction(nil), true
	}
}

func (b *sampledBatch) endTransaction(err error) error {
	end := b.end
	b.end = nil
	if end == nil {
		return err
	}
	return end(err)
}

func (b *sampledBatch) exec(i int) (pgconn.CommandTag, error) {
	if tag, err, ok := b.control(i); ok {
		b.itemFailed(err)
		return tag, err
	}
	obs := b.observe(i)
	tag, err := b.tx.Exec(b.ctx, b.items[i].SQL, b.items[i].Arguments...)
	err = obs.finish(tag, err)
	b.itemFailed(err)
	return tag, err
}

func (b *sampledBatch) Exec() (pgconn.CommandTag, error) {
	i, err := b.take()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return b.exec(i)
}

func (b *sampledBatch) Query() (pgx.Rows, error) {
	i, err := b.take()
	if err != nil {
		return failedRows(err), err
	}
	if tag, err, ok := b.control(i); ok {
		b.itemFailed(err)
		return &controlRows{tag: tag, err: err, typeMap: b.tx.Conn().TypeMap()}, nil
	}
	obs := b.observe(i)
	rows, err := b.tx.Query(b.ctx, b.items[i].SQL, b.items[i].Arguments...)
	if err != nil {
		err = obs.finish(pgconn.CommandTag{}, err)
		b.itemFailed(err)
		return failedRows(err), err
	}
	b.pending = protectRows(rows, nil, nil, obs)
	return b.pending, nil
}

func (b *sampledBatch) QueryRow() pgx.Row {
	rows, _ := b.Query()
	return batchRow{rows: rows}
}

func (b *sampledBatch) Close() error {
	if b.closed {
		return b.err
	}
	b.closeRows()
	for b.err == nil && b.next < len(b.items) {
		if fn := b.items[b.next].Fn; fn != nil {
			if err := fn(b); err != nil {
				b.answer(err)
			}
		} else {
			_, _ = b.Exec()
		}
		b.closeRows()
	}
	// A client's error ends the reads and the callbacks, not the items: the server runs each one.
	for !b.failed && b.next < len(b.items) {
		b.next++
		_, _ = b.exec(b.next - 1)
	}
	if b.failed {
		for _, item := range b.items[b.next:] {
			recordUnobserved(b.census, RanStatement{SQL: item.SQL}, txrecord.UnobservedFailed)
		}
	}
	b.closed = true
	var failure error
	if b.failed {
		failure = b.err
	}
	b.answer(b.endTransaction(failure))
	return b.err
}

// Tx is nil, as the store's other batch results answer: none of its callers begins a transaction
// with pgx.Batch.BeginTx.
func (b *sampledBatch) Tx() pgx.Tx { return nil }

// controlRows is the result of a self-contained batch's begin or commit read through Query, which
// pgx answers with no row and the statement's command tag.
type controlRows struct {
	tag     pgconn.CommandTag
	typeMap *pgtype.Map
	err     error
}

func (r *controlRows) Close()                                       {}
func (r *controlRows) Err() error                                   { return r.err }
func (r *controlRows) CommandTag() pgconn.CommandTag                { return r.tag }
func (r *controlRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *controlRows) Next() bool                                   { return false }
func (r *controlRows) Scan(...any) error                            { return errControlRow }
func (r *controlRows) Values() ([]any, error)                       { return nil, errControlRow }
func (r *controlRows) RawValues() [][]byte                          { return nil }
func (r *controlRows) Conn() *pgx.Conn                              { return nil }
func (r *controlRows) TypeMap() *pgtype.Map                         { return r.typeMap }

var errControlRow = errors.New("store: a begin or a commit has no row to read")
