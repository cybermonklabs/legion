package refs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (r *recordingQueryer) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := r.inner.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return recordingTx{Tx: tx, recorder: r}, nil
}

type recordingTx struct {
	pgx.Tx
	recorder *recordingQueryer
}

func (r recordingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.recorder.statements = append(r.recorder.statements, sql)
	return r.Tx.Query(ctx, sql, args...)
}

func (r recordingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.recorder.statements = append(r.recorder.statements, sql)
	return r.Tx.QueryRow(ctx, sql, args...)
}

func (r recordingTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		r.recorder.statements = append(r.recorder.statements, queued.SQL)
	}
	return r.Tx.SendBatch(ctx, batch)
}

func (r recordingTx) WithOwnerReads(ctx context.Context, rule store.OwnerRule, fn func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, r.Tx, rule, func(q store.Queryer) error {
		return fn(recordingOwnerReads{Queryer: q, recorder: r.recorder})
	})
}
