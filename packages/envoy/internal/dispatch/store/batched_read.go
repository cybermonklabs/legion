package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

const takesBatchedRead = "TakeBatchedRead"

// OwnerQueue queues sql, run as the owner under rule, beside a batched read's begin.
type OwnerQueue func(rule OwnerRule, sql string, args ...any) (*pgx.QueuedQuery, error)

// BatchedViewerSource queues the read that shows whether the viewer of an ordinary statement
// (ViewerSource) is also the viewer in a batched read's snapshot. The function it returns runs once the
// round trip is back and refuses a viewer that is not; its context carries the caller state of the snapshot.
type BatchedViewerSource func(ctx context.Context, queue OwnerQueue) (func() (context.Context, error), error)

type batchedViewerSourceKey struct{}

// WithBatchedViewerSource installs the source that every batched read of a request runs.
func WithBatchedViewerSource(ctx context.Context, source BatchedViewerSource) context.Context {
	return context.WithValue(ctx, batchedViewerSourceKey{}, source)
}

// BatchedRead is a repeatable-read, read-only transaction whose begin travels with its first statements
// and whose commit with its last. It holds its connection from TakeBatchedRead to Release and gives the
// caller only the transaction. On the request pool the viewer and the role are set in the first round
// trip, ahead of the caller's statements, so no statement of the caller runs without them.
type BatchedRead struct {
	conn     *pgxpool.Conn
	settings *viewerSettings
	source   BatchedViewerSource
	tx       pgx.Tx
	ended    bool
	unmark   func()
}

// TakeBatchedRead takes the connection of a batched read. The context it returns marks the caller as
// holding one, until Release.
func (p *Pool) TakeBatchedRead(ctx context.Context) (context.Context, *BatchedRead, error) {
	if err := p.guard(ctx); err != nil {
		return ctx, nil, err
	}
	if err := p.conn.CheckContext(ctx, takesBatchedRead); err != nil {
		return ctx, nil, err
	}
	target, settings, err := p.route(ctx)
	if err != nil {
		return ctx, nil, err
	}
	source, _ := ctx.Value(batchedViewerSourceKey{}).(BatchedViewerSource)
	if carried, _ := ctx.Value(scopeKey{}).(*scope); settings != nil && source == nil && !carried.fixed {
		return ctx, nil, ErrNoTransactionViewer
	}
	conn, err := target.pgxFor(ctx).Acquire(ctx)
	if err != nil {
		return ctx, nil, err
	}
	ctx, unmark := poolguard.HoldsConnection(ctx)
	return ctx, &BatchedRead{conn: conn, settings: settings, source: source, unmark: unmark}, nil
}

// Begin opens the transaction and sends what queue adds in the same round trip. The caller reads what
// those statements returned only where Begin returns no error.
func (r *BatchedRead) Begin(ctx context.Context, queue func(batch *pgx.Batch)) error {
	batch := &pgx.Batch{}
	batch.BeginTx(pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	check, err := r.queueViewer(ctx, batch)
	if err != nil {
		return err
	}
	added := batch.Len()
	queue(batch)
	if r.settings != nil {
		if err := requireBatchRules(ctx, &pgx.Batch{QueuedQueries: batch.QueuedQueries[added:]}); err != nil {
			return err
		}
	}
	results := r.conn.SendBatch(ctx, batch)
	err = results.Close()
	r.tx = results.Tx()
	if err != nil || r.settings == nil {
		return err
	}
	request := &requestTx{Tx: r.tx}
	if r.settings.form == asRequestRole {
		request.role = &txRole{}
	}
	r.tx = request
	if check != nil {
		request.viewerContext, err = check()
	}
	return err
}

func (r *BatchedRead) queueViewer(ctx context.Context, batch *pgx.Batch) (check func() (context.Context, error), err error) {
	if r.settings == nil {
		return nil, nil
	}
	batch.QueuedQueries = append(batch.QueuedQueries, r.settings.statement())
	if r.source != nil {
		check, err = r.source(ctx, func(rule OwnerRule, sql string, args ...any) (*pgx.QueuedQuery, error) {
			if err := checkOwnerRule(ctx, rule); err != nil {
				return nil, err
			}
			if r.settings.form != asRequestRole {
				return batch.Queue(sql, args...), nil
			}
			batch.Queue(switchToOwnerSQL)
			read := batch.Queue(sql, args...)
			batch.Queue(switchBackSQL)
			return read, nil
		})
		if err == nil && check == nil {
			err = errors.New("store: the batched viewer source returned no check")
		}
	}
	if observe := requestViewerObserverOf(ctx); observe != nil {
		batch.Queue(requestViewerStateSQL).QueryRow(func(row pgx.Row) error {
			state, err := scanRequestViewerState(row, batch.QueuedQueries[0].SQL)
			if err == nil {
				observe(ctx, state)
			}
			return err
		})
	}
	return check, err
}

// Tx is the transaction that Begin opened.
func (r *BatchedRead) Tx() pgx.Tx { return r.tx }

// Send sends batch in one round trip, and with it the commit where it is the last.
func (r *BatchedRead) Send(ctx context.Context, batch *pgx.Batch, last bool) error {
	if last {
		QueueExec(batch, "end a batched read", "commit")
	}
	if err := r.tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	r.ended = last
	return nil
}

// Release rolls back a transaction that no Send ended and gives the connection back.
func (r *BatchedRead) Release(ctx context.Context) {
	if r.tx != nil && !r.ended {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), statementCommitTimeout)
		defer cancel()
		_ = r.tx.Rollback(rollback)
	}
	r.conn.Release()
	r.unmark()
}
