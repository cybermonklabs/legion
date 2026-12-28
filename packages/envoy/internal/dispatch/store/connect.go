package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/pgdsn"
)

func Connect(ctx context.Context, databaseURL, applicationName string) (*pgx.Conn, error) {
	if err := pgdsn.Refusal(DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	applySessionSettings(config)
	config.RuntimeParams["application_name"] = applicationName
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	return conn, nil
}
