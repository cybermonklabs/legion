package asof

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (d decorator) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	cut, ok := CutFrom(ctx)
	if !ok || batch.Len() == 0 {
		return d.inner.SendBatchInOneTrip(ctx, batch)
	}
	bound, err := bindOneTrip(batch, cut)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	tx, err := d.inner.BeginRead(ctx)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	return &ownReadResults{BatchResults: d.inner.SendTxBatchUnnamed(ctx, tx, bound), ctx: ctx, tx: tx}
}

func (d decorator) SendTxBatchInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	t, ok := tx.(*cutTx)
	if !ok {
		if cut, past := CutFrom(ctx); past {
			return pgx.FailedBatchResults(batch, &RefusedAtCutError{Method: "SendTxBatchInOneTrip on a transaction opened with no cut", Cut: cut})
		}
		return d.inner.SendTxBatchInOneTrip(ctx, tx, batch)
	}
	if t.readsThePresent(ctx) {
		return d.inner.SendTxBatchInOneTrip(ctx, t.Tx, batch)
	}
	bound, err := bindOneTrip(batch, t.cut)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	return d.inner.SendTxBatchUnnamed(ctx, t.Tx, bound)
}

func (d decorator) SendTxBatchUnnamed(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	return d.inner.SendTxBatchUnnamed(ctx, tx, batch)
}

func (d decorator) PlanTxStatement(ctx context.Context, tx pgx.Tx, bound time.Duration, sql string, args []any, open ...int) (*store.PlannedStatement, error) {
	t, ok := tx.(*cutTx)
	if !ok {
		if cut, past := CutFrom(ctx); past {
			return nil, &RefusedAtCutError{Method: "PlanTxStatement on a transaction opened with no cut", Cut: cut}
		}
		return d.inner.PlanTxStatement(ctx, tx, bound, sql, args, open...)
	}
	if t.readsThePresent(ctx) {
		return d.inner.PlanTxStatement(ctx, t.Tx, bound, sql, args, open...)
	}
	text, err := Bind(sql, t.cut)
	if err != nil {
		return nil, err
	}
	return d.inner.PlanTxStatement(ctx, t.Tx, bound, text, args, open...)
}

func bindOneTrip(batch *pgx.Batch, cut Cut) (*pgx.Batch, error) {
	bound := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, len(batch.QueuedQueries))}
	for index, queued := range batch.QueuedQueries {
		sql, err := Bind(queued.SQL, cut)
		if err != nil {
			return nil, err
		}
		bound.QueuedQueries[index] = &pgx.QueuedQuery{SQL: sql, Arguments: queued.Arguments, Fn: queued.Fn}
	}
	return bound, nil
}

type ownReadResults struct {
	pgx.BatchResults
	ctx   context.Context
	tx    pgx.Tx
	ended bool
}

func (r *ownReadResults) Close() error {
	err := r.BatchResults.Close()
	if !r.ended {
		r.ended = true
		store.RollbackDetached(r.ctx, r.tx)
	}
	return err
}
