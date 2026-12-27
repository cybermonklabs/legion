package store

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

const itemClaimRequestSettleBound = 2 * time.Second
const requestItemClaimMarksSQL = `select public.request_pull_request_item_claim_marks()`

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
