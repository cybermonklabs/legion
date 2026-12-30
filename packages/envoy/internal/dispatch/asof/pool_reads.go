package asof

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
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

var snapshotID = regexp.MustCompile(`^[0-9A-F]+-[0-9A-F]+-[0-9]+$`)

// ErrImportNeedsACut is what BeginImport answers, having sent nothing, under a context that carries
// no cut.
var ErrImportNeedsACut = errors.New("asof: BeginImport opens a transaction at a cut, and the context carries none (WithCut)")

// BeginImport opens on pool, under ctx's cut, a read-only REPEATABLE READ transaction whose first
// statement imports snapshot, which another transaction exported (pg_export_snapshot), so that each
// connection that reads for one search at a cut reads the same rows. Every statement the
// transaction sends after the import is bound to the cut, as in any transaction BeginTx opens at a
// cut (cutTx). Bind refuses a SET TRANSACTION, the import among them, and the decorator refuses a
// begin query at a cut, since such a query could set its own access mode: this function alone sends
// the import, beside the begin and its read-only mode that it writes itself.
//
// It waits at most wait for a connection of pool; the begin runs under ctx alone, since pgx closes a
// connection whose context ends in the middle of a statement. It sends the begin, the import and
// settings in one round trip. Each setting is one `set` statement that Bind passes unchanged, and
// Bind refuses one that sets the transaction's modes or its read-only flag. A context with no cut
// (ErrImportNeedsACut), a snapshot that is not of pg_export_snapshot's form and a setting that is not
// such a statement are refused before a connection is taken.
func BeginImport(ctx context.Context, pool *store.Pool, wait time.Duration, snapshot string, settings ...string) (pgx.Tx, error) {
	cut, atCut := CutFrom(ctx)
	if !atCut {
		return nil, ErrImportNeedsACut
	}
	if !snapshotID.MatchString(snapshot) {
		return nil, fmt.Errorf("asof: %q is not a snapshot pg_export_snapshot names", snapshot)
	}
	begin := "begin isolation level repeatable read read only; set transaction snapshot '" + snapshot + "'"
	for _, setting := range settings {
		if words := strings.Fields(setting); len(words) == 0 || !strings.EqualFold(words[0], "set") {
			return nil, fmt.Errorf("asof: %q is not a set statement", setting)
		}
		if _, err := Bind(setting, cut); err != nil {
			return nil, err
		}
		begin += "; " + setting
	}
	ctx = WithoutCut(ctx)
	acquiring, stopAcquiring := context.WithTimeout(ctx, wait)
	defer stopAcquiring()
	if pool.IsRequest() {
		tx, err := pool.BeginTxWithAcquireBound(ctx, acquiring, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, BeginQuery: begin})
		if err != nil {
			return nil, err
		}
		return &cutTx{Tx: tx, cut: cut}, nil
	}
	conn, err := pool.Acquire(acquiring)
	if err != nil {
		return nil, err
	}
	hold := poolguard.Hold(ctx)
	release := func() {
		conn.Release()
		hold()
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{BeginQuery: begin})
	if err != nil {
		release()
		return nil, err
	}
	return &cutTx{Tx: &importedTx{Tx: tx, release: release}, cut: cut}, nil
}

type importedTx struct {
	pgx.Tx
	release func()
}

func (t *importedTx) Commit(ctx context.Context) error {
	defer t.release()
	return t.Tx.Commit(ctx)
}

func (t *importedTx) Rollback(ctx context.Context) error {
	defer t.release()
	return t.Tx.Rollback(ctx)
}
