package asof

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const boundedReadSettings = `select set_config('transaction_read_only', 'on', true), set_config('statement_timeout', $1, true)`

// SendBoundedRead sends the read sql on pool in a read-only transaction of its own under a
// statement_timeout of d, and hands back its results, which the caller closes. Under ctx's cut it
// binds sql to the cut (Bind), as the decorator does. It takes no round trip more than the read takes
// bare: at the present both settings go in the read's own pipeline, in one statement that binds d,
// since a text that held d would be prepared anew for each d, and under a cut, whose statements each
// take a round trip, the transaction's begin carries the bound.
//
// It is refused where ctx's caller holds a pooled connection (poolguard.ErrNestedAcquire), and it
// marks none held while its results are open, at a cut as at the present, so a caller can send its
// next read before it closes this one.
func SendBoundedRead(ctx context.Context, pool *store.Pool, d time.Duration, sql string, args ...any) (pgx.BatchResults, error) {
	if cut, atCut := CutFrom(ctx); atCut {
		bound, err := Bind(sql, cut)
		if err != nil {
			return nil, err
		}
		reading, err := poolguard.ForConcurrentRead(WithoutCut(ctx))
		if err != nil {
			return nil, err
		}
		tx, err := pool.BeginTx(reading, pgx.TxOptions{BeginQuery: "begin read only; " + store.StatementTimeoutSetting(d)})
		if err != nil {
			return nil, err
		}
		read := cutStatement{sql: bound, args: boundArgs(sql, bound, args)}
		return &cutBatchResults{ctx: ctx, tx: tx, statements: []cutStatement{read}, own: true}, nil
	}
	batch := &pgx.Batch{}
	batch.Queue(boundedReadSettings, strconv.FormatInt(store.StatementTimeout(d).Milliseconds(), 10))
	batch.Queue(sql, args...)
	results := pool.SendBatch(ctx, batch)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, err
	}
	return results, nil
}
