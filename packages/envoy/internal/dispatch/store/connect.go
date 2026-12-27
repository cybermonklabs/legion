package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func Connect(ctx context.Context, databaseURL, applicationName string) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(databaseURL) //nolint:forbidigo // openSessions marks its sessions.
	if err != nil {
		return nil, fmt.Errorf("parse Postgres URL: %w", err)
	}
	openSessions(config)
	config.RuntimeParams["application_name"] = applicationName
	advisorystore.TraceConn(config)
	advisorystore.RefreshLiftedPrepares(config)
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return conn, nil
}
