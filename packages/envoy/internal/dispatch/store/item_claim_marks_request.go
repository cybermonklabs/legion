package store

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	itemClaimRequestSettleBound = 2 * time.Second
	requestItemClaimMarksSQL    = `select public.request_pull_request_item_claim_marks()`
	itemClaimMarked             = "dispatch_item_claim_marks"
)

// notesItemClaimMarks has each connection of config remember the message that the trigger on the marks' table sends,
// so that a transaction that marked no item asks nothing more before it commits.
func notesItemClaimMarks(config *pgx.ConnConfig) {
	noted := config.OnNotice
	config.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Message == itemClaimMarked {
			conn.CustomData()[itemClaimMarked] = true
			return
		}
		if noted != nil {
			noted(conn, notice)
		}
	}
}

func takeItemClaimMarked(tx pgx.Tx) bool {
	held := tx.Conn().PgConn().CustomData()
	_, marked := held[itemClaimMarked]
	delete(held, itemClaimMarked)
	return marked
}

type itemClaimCommit struct {
	system *Pool
	writer *string
}

func (p *Pool) itemClaimCommit() *itemClaimCommit {
	if p.request == nil || !p.request.itemClaims {
		return nil
	}
	return &itemClaimCommit{system: p.request.system}
}

func (c *itemClaimCommit) capture(ctx context.Context, tx pgx.Tx) error {
	if !takeItemClaimMarked(tx) {
		return nil
	}
	return tx.QueryRow(ctx, requestItemClaimMarksSQL).Scan(&c.writer)
}

func (c *itemClaimCommit) committed(ctx context.Context) {
	settleCommittedItemClaimMarks(ctx, c.system, c.writer)
}

func logItemClaimSettlement(err error) {
	slog.Error("dispatch: committed pull request item marks remain for the immediate worker", "error", err)
}

type itemClaimBatchResults struct {
	pgx.BatchResults
	ctx    context.Context
	commit *itemClaimCommit
	closed bool
	err    error
}

func (b *itemClaimBatchResults) Close() error {
	if b.closed {
		return b.err
	}
	b.closed = true
	b.err = b.BatchResults.Close()
	if b.err == nil {
		b.commit.committed(b.ctx)
	}
	return b.err
}
