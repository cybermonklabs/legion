package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

func (p *Pool) query(ctx context.Context, owner bool, statement string, args []any) error {
	if owner {
		return p.sendViewed(ctx)
	}
	return p.pool.Query(ctx, statement, args...)
}

func beginOn(ctx context.Context, pool *pgxpool.Pool) error {
	return pool.BeginTx(ctx, pgxpool.TxOptions{})
}

func (p *Pool) sendViewed(ctx context.Context) error {
	return p.pool.SendBatch(ctx, nil)
}

func BeginUntracked(ctx context.Context) error { return beginOn(ctx, &pgxpool.Pool{}) }

func SendUntracked(ctx context.Context) error { return (&Pool{}).sendViewed(ctx) }
