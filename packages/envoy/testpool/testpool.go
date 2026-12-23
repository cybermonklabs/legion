package testpool

import (
	"context"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const PoolConns = 4

const poolMaxConns = "pool_max_conns"

func Size(config *pgxpool.Config) error {
	settings, err := pgconn.ParseConfig(config.ConnString())
	if err != nil {
		return err
	}
	if _, named := settings.RuntimeParams[poolMaxConns]; !named {
		config.MaxConns = PoolConns
	}
	return nil
}

func ParseConfig(dsn string) (*pgxpool.Config, error) {
	return parseConfig(pgxpool.ParseConfig, dsn)
}

func parseConfig(parse func(string) (*pgxpool.Config, error), dsn string) (*pgxpool.Config, error) {
	config, err := parse(dsn)
	if err != nil {
		return nil, err
	}
	if err := Size(config); err != nil {
		return nil, err
	}
	return config, nil
}

func NewPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	config, err := ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	return pgxpool.NewWithConfig(ctx, config)
}
