package asof

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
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
		tx, err := pool.BeginSet(reading, pgx.TxOptions{AccessMode: pgx.ReadOnly}, store.StatementTimeoutSetting(d))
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

// ErrImportNeedsACut is what BeginImportAtOnce answers, having sent nothing, under a context that carries
// no cut.
var ErrImportNeedsACut = errors.New("asof: BeginImportAtOnce opens a transaction at a cut, and the context carries none (WithCut)")

// BeginImportAtOnce opens on pool, under ctx's cut, a read-only REPEATABLE READ transaction whose first
// statement imports snapshot, which another transaction exported (pg_export_snapshot), so that both
// connections of one search at a cut read the same rows. It takes only a connection that is free at once
// (store.Pool.ImportSnapshotAtOnce). Every statement the transaction sends after the import is bound to
// the cut, as in any transaction BeginTx opens at a cut (cutTx). Bind refuses a SET TRANSACTION, the
// import among them, and the decorator refuses an import at a cut: this function alone sends one, through
// the store's own import with no cut in the context.
//
// A context with no cut (ErrImportNeedsACut) and a snapshot that is not of pg_export_snapshot's form
// (store.ImportSnapshotError) are refused before a connection is taken.
func BeginImportAtOnce(ctx, acquireCtx context.Context, pool *store.Pool, snapshot string) (pgx.Tx, error) {
	cut, atCut := CutFrom(ctx)
	if !atCut {
		return nil, ErrImportNeedsACut
	}
	tx, err := pool.ImportSnapshotAtOnce(WithoutCut(ctx), acquireCtx, snapshot)
	if err != nil {
		return nil, err
	}
	return &cutTx{Tx: tx, cut: cut}, nil
}
