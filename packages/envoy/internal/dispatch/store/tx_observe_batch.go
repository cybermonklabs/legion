package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

var censusTransaction = pgx.TxOptions{
	BeginQuery: txrecord.CensusComment + " begin", CommitQuery: txrecord.CensusComment + " commit",
}

func (p *Pool) sampleBareBatch(ctx context.Context, census *txrecord.Census, batch *pgx.Batch) pgx.BatchResults {
	if batch.Len() == 0 {
		return p.pgxFor(ctx).SendBatch(ctx, batch)
	}
	for _, item := range batch.QueuedQueries {
		if !runsAlikeInATransaction(item.SQL) && ClassOf(item.SQL) != Read {
			unobservedBatch(census, batch, txrecord.UnobservedBare)
			return p.pgxFor(ctx).SendBatch(ctx, batch)
		}
	}
	tx, err := p.pgxFor(ctx).BeginTx(ctx, censusTransaction)
	if err != nil {
		unobservedBatch(census, batch, txrecord.UnobservedFailed)
		return errBatchResults{err: err}
	}
	return sampleBatch(ctx, census, batch, tx, func(err error) error { return finishObservedTransaction(ctx, tx, err) })
}

func unobservedBatch(census *txrecord.Census, batch *pgx.Batch, cause txrecord.Unobserved) {
	for _, item := range batch.QueuedQueries {
		recordUnobserved(census, RanStatement{SQL: item.SQL}, cause)
	}
}

func sampleBatch(ctx context.Context, census *txrecord.Census, batch *pgx.Batch, tx pgx.Tx, end func(error) error) pgx.BatchResults {
	return &sampledBatch{ctx: ctx, census: census, tx: tx, end: end, items: batch.QueuedQueries}
}

func sampleDeclaredBatch(ctx context.Context, census *txrecord.Census, batch *pgx.Batch, tx pgx.Tx, end func(error) error, declarations []statementDeclaration) pgx.BatchResults {
	return &sampledBatch{ctx: ctx, census: census, tx: tx, end: end, items: batch.QueuedQueries, declarations: declarations}
}

type sampledBatch struct {
	ctx          context.Context
	census       *txrecord.Census
	tx           pgx.Tx
	end          func(error) error
	items        []*pgx.QueuedQuery
	next         int
	pending      pgx.Rows
	err          error
	failed       bool
	closed       bool
	declarations []statementDeclaration
}

func (b *sampledBatch) answer(err error) {
	if b.err == nil {
		b.err = err
	}
}

func (b *sampledBatch) itemFailed(err error) {
	if err != nil {
		b.answer(err)
		b.failed = true
	}
}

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

func (b *sampledBatch) statement(i int) RanStatement {
	statement := RanStatement{SQL: b.items[i].SQL, Class: ClassOf(b.items[i].SQL)}
	if b.declarations != nil && b.declarations[i].declared {
		statement.Name = b.declarations[i].statement.name
	}
	return statement
}

func (b *sampledBatch) observe(i int) *statementObservation {
	if strings.HasPrefix(b.items[i].SQL, conflictComment) {
		return nil
	}
	return observeStatement(b.census, b.ctx, b.tx, b.statement(i))
}

func (b *sampledBatch) exec(i int) (pgconn.CommandTag, error) {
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
	for !b.failed && b.next < len(b.items) {
		b.next++
		_, _ = b.exec(b.next - 1)
	}
	if b.failed {
		for i := b.next; i < len(b.items); i++ {
			recordUnobserved(b.census, b.statement(i), txrecord.UnobservedFailed)
		}
	}
	b.closed = true
	var failure error
	if b.failed {
		failure = b.err
	}
	if b.end != nil {
		b.answer(b.end(failure))
	}
	return b.err
}

func (b *sampledBatch) Tx() pgx.Tx { return nil }
