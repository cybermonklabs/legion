package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

// censusTransaction is the transaction the census opens around a bare statement or a bare batch,
// so that what the statement holds is still held when it is sampled.
var censusTransaction = pgx.TxOptions{
	BeginQuery: txrecord.CensusComment + " begin", CommitQuery: txrecord.CensusComment + " commit",
}

// errControlQueried refuses a read of a self-contained batch's begin or commit through Query under
// the census, which runs neither as a statement of the batch (sampleBareBatch).
var errControlQueried = errors.New("store: under the class census a self-contained batch's begin and commit are the transaction the census runs its items in; read their results with Exec")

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
		return p.pool.SendBatch(ctx, batch)
	}
	contained := selfContainedBatch(batch)
	options := pgx.TxOptions{}
	if !contained {
		for _, item := range batch.QueuedQueries {
			if !runsAlikeInATransaction(item.SQL) && ClassOf(item.SQL) != Read {
				return p.pool.SendBatch(ctx, batch)
			}
		}
		options = censusTransaction
	}
	tx, err := p.pool.BeginTx(ctx, options)
	if err != nil {
		return errBatchResults{err: err}
	}
	return sampleBatch(ctx, census, batch, tx, contained, func(err error) error { return finishObservedTransaction(ctx, tx, err) })
}

// sampleBatch runs batch's items under the census one at a time in tx, and samples the backend
// before and after each item but a self-contained batch's begin and commit (contained) and a
// conflict the attempt's fault put in an item's place. In a pipeline the server can be running item
// i+1 when the client reads item i's result, so no sample taken from outside the pipeline could
// tell their locks apart; one item to a round trip, each sample falls between two items, while the
// server runs neither. The items run in the transaction the pipeline would have run them in, so the
// census changes no item's outcome. The batch answers as pgx's does: each result in order, and,
// from the first item that fails on, that item's error. Close runs the items not read yet, with the
// callback each was queued with, and then end, when not nil and not run by a self-contained
// batch's commit, ends tx with the batch's error, or commits it.
func sampleBatch(ctx context.Context, census *txrecord.Census, batch *pgx.Batch, tx pgx.Tx, contained bool, end func(error) error) pgx.BatchResults {
	sampled := make([]bool, batch.Len())
	for i, item := range batch.QueuedQueries {
		control := contained && (i == 0 || i == batch.Len()-1)
		sampled[i] = !control && !strings.HasPrefix(item.SQL, conflictComment)
	}
	return &sampledBatch{ctx: ctx, census: census, tx: tx, contained: contained, end: end, items: batch.QueuedQueries, sampled: sampled}
}

type sampledBatch struct {
	ctx       context.Context
	census    *txrecord.Census
	tx        pgx.Tx
	contained bool
	end       func(error) error
	items     []*pgx.QueuedQuery
	sampled   []bool
	next      int
	pending   pgx.Rows
	err       error
	closed    bool
}

func (b *sampledBatch) closeRows() {
	if b.pending != nil {
		b.pending.Close()
		if err := b.pending.Err(); b.err == nil {
			b.err = err
		}
		b.pending = nil
	}
}

// startItem takes the next item, and samples the backend before it when the item is sampled.
func (b *sampledBatch) startItem() (int, *statementObservation, error) {
	b.closeRows()
	if b.err != nil {
		return 0, nil, b.err
	}
	if b.closed || b.next == len(b.items) {
		return 0, nil, errors.New("no more results in batch")
	}
	i := b.next
	b.next++
	if !b.sampled[i] {
		return i, nil, nil
	}
	return i, observeStatement(b.census, b.ctx, b.tx, RanStatement{SQL: b.items[i].SQL}), nil
}

// isControl reports whether item i is a self-contained batch's begin or commit.
func (b *sampledBatch) isControl(i int) bool {
	return b.contained && (i == 0 || i == len(b.items)-1)
}

// endTransaction runs end once, with err, and answers what it answers.
func (b *sampledBatch) endTransaction(err error) error {
	end := b.end
	b.end = nil
	if end == nil {
		return err
	}
	return end(err)
}

func (b *sampledBatch) Exec() (pgconn.CommandTag, error) {
	i, obs, err := b.startItem()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	var tag pgconn.CommandTag
	switch {
	case b.isControl(i) && i == 0:
		tag = pgconn.NewCommandTag("BEGIN")
	case b.isControl(i):
		tag, err = pgconn.NewCommandTag("COMMIT"), b.endTransaction(nil)
	default:
		tag, err = b.tx.Exec(b.ctx, b.items[i].SQL, b.items[i].Arguments...)
	}
	b.err = obs.finish(tag, err)
	return tag, b.err
}

func (b *sampledBatch) Query() (pgx.Rows, error) {
	i, obs, err := b.startItem()
	if err != nil {
		return failedRows(err), err
	}
	if b.isControl(i) {
		b.err = errControlQueried
		return failedRows(b.err), b.err
	}
	rows, err := b.tx.Query(b.ctx, b.items[i].SQL, b.items[i].Arguments...)
	if err != nil {
		b.err = obs.finish(pgconn.CommandTag{}, err)
		return failedRows(b.err), b.err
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
			b.err = fn(b)
		} else {
			_, _ = b.Exec()
		}
		b.closeRows()
	}
	b.closed = true
	b.err = b.endTransaction(b.err)
	return b.err
}

// Tx is nil, as the store's other batch results answer: none of its callers begins a transaction
// with pgx.Batch.BeginTx.
func (b *sampledBatch) Tx() pgx.Tx { return nil }
