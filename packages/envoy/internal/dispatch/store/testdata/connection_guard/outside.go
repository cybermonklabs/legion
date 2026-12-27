package outside

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openSessions(*pgx.ConnConfig) {}

func separatePool(ctx context.Context, url string) (*pgxpool.Pool, error) {
	return pgxpool.New(ctx, url)
}

func unmarked(ctx context.Context, url string) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, config)
}

func dropsTheHook(ctx context.Context, shared *pgxpool.Pool) (*pgxpool.Pool, error) {
	config := shared.Config()
	config.ConnConfig.AfterConnect = nil
	return pgxpool.NewWithConfig(ctx, config)
}

func bare(ctx context.Context, url string) (*pgconn.PgConn, error) {
	return pgconn.Connect(ctx, url)
}

func marked(url string) (*pgx.ConnConfig, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	openSessions(config)
	return config, nil
}
