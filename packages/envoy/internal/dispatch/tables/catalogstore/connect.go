package catalogstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ReadSchemaFromDSN reads a database that already has the Dispatch migrations applied.
func ReadSchemaFromDSN(ctx context.Context, dsn string) (Schema, error) {
	return readFromDSN(ctx, dsn, ReadSchema)
}

// ReadBuiltinFunctionsFromDSN reads the installed catalog and extensions.
func ReadBuiltinFunctionsFromDSN(ctx context.Context, dsn string) ([]BuiltinFunction, error) {
	return readFromDSN(ctx, dsn, ReadBuiltinFunctions)
}

func readFromDSN[T any](ctx context.Context, dsn string, read func(context.Context, DB) (T, error)) (T, error) {
	var zero T
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return zero, fmt.Errorf("invalid DSN for the migrated database")
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return zero, fmt.Errorf("connect to the migrated database: %w", err)
	}
	defer conn.Close(context.Background())
	return read(ctx, conn)
}
