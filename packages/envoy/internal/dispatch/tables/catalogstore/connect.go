package catalogstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ReadSchemaFromDSN reads a database that already has the Dispatch migrations applied.
func ReadSchemaFromDSN(ctx context.Context, dsn string) (Schema, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return Schema{}, fmt.Errorf("invalid DSN for the migrated database")
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return Schema{}, fmt.Errorf("connect to the migrated database: %w", err)
	}
	defer conn.Close(context.Background())
	return ReadSchema(ctx, conn)
}
