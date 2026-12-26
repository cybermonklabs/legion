package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

func beginOn(ctx context.Context, pool *pgxpool.Pool, options pgxpool.TxOptions) error {
	return pool.BeginTx(ctx, options)
}

func (p *Pool) sendViewed(ctx context.Context, sql string, args []any) error {
	return p.pool.SendBatch(ctx, sql)
}

func (p *Pool) startViewed(ctx context.Context, sql string, args []any) error {
	if len(args) == 0 {
		return p.sendViewed(ctx, sql, args)
	}
	return beginOn(ctx, p.pool, pgxpool.TxOptions{})
}

func BeginUntracked(ctx context.Context) error {
	return beginOn(ctx, &pgxpool.Pool{}, pgxpool.TxOptions{})
}

func SendUntracked(ctx context.Context) error { return (&Pool{}).sendViewed(ctx, "", nil) }
