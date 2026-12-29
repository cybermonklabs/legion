package store

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

const (
	itemClaimRequestSettleBound = 2 * time.Second
	itemClaimMarked             = "dispatch_item_claim_marks"
)

// notesItemClaimMarks has each connection of config keep the writer that the trigger on the marks' table names in its
// notice. A transaction that marked no item gets no notice, so it asks nothing more. Every notice of one transaction
// names the same writer, its top-level transaction id.
func notesItemClaimMarks(config *pgx.ConnConfig) {
	noted := config.OnNotice
	config.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Message == itemClaimMarked {
			conn.CustomData()[itemClaimMarked] = notice.Detail
			return
		}
		if noted != nil {
			noted(conn, notice)
		}
	}
}

// takeItemClaimWriter also clears what it takes: the connection's next user must not settle for this one.
func takeItemClaimWriter(conn *pgx.Conn) string {
	held := conn.PgConn().CustomData()
	writer, _ := held[itemClaimMarked].(string)
	delete(held, itemClaimMarked)
	return writer
}

type itemClaimCommit struct {
	system *Pool
	writer string
}

func (p *Pool) itemClaimCommit() *itemClaimCommit {
	if p.request == nil || !p.request.itemClaims {
		return nil
	}
	return &itemClaimCommit{system: p.request.system}
}

func (c *itemClaimCommit) capture(conn *pgx.Conn) {
	c.writer = takeItemClaimWriter(conn)
}

func (c *itemClaimCommit) committed(ctx context.Context) {
	settleCommittedItemClaimMarks(ctx, c.system, c.writer)
}

// settleCommittedItemClaimMarks settles the marks of one committed writer while someone may not see everything. It asks
// that here, after the commit. With nothing hidden from anybody, the immediate worker settles them.
func settleCommittedItemClaimMarks(ctx context.Context, system *Pool, writer string) {
	if writer == "" {
		return
	}
	// The commit gave its connection back, but the guard counts it until the caller's statement has ended.
	free := poolguard.ForConcurrentWorker(WithoutBeforeCommit(context.WithoutCancel(ctx)))
	settle, cancel := context.WithTimeout(free, itemClaimRequestSettleBound)
	defer cancel()
	var hides bool
	err := system.QueryRow(settle, `select public.dispatch_privacy_active()
		or exists (select from public.people where member_kind = 'restricted')`).Scan(&hides)
	if err == nil && hides {
		err = (&Store{Pool: system}).SettleItemClaimMarks(settle, writer)
	}
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		slog.Error("dispatch: committed pull request item marks remain for the immediate worker", "error", err)
	}
}

// sendBatchThenSettle sends batch as the pool's SendBatch does, and settles the item marks that it committed.
func (p *Pool) sendBatchThenSettle(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	commit := p.itemClaimCommit()
	if commit == nil {
		return p.pool.SendBatch(ctx, batch)
	}
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return errBatchResults{err: err}
	}
	takeItemClaimWriter(conn.Conn())
	return &itemClaimBatchResults{BatchResults: conn.SendBatch(ctx, batch), ctx: ctx, conn: conn, commit: commit}
}

type itemClaimBatchResults struct {
	pgx.BatchResults
	ctx    context.Context
	conn   *pgxpool.Conn
	commit *itemClaimCommit
	closed bool
	err    error
}

// Close reads the writer before it gives the connection back, and gives it back before it settles, which takes a
// connection of its own.
func (b *itemClaimBatchResults) Close() error {
	if b.closed {
		return b.err
	}
	b.closed = true
	b.err = b.BatchResults.Close()
	b.commit.capture(b.conn.Conn())
	b.conn.Release()
	if b.err == nil {
		b.commit.committed(b.ctx)
	}
	return b.err
}
