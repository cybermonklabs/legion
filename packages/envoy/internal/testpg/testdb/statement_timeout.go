package testdb

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

const migrateCalls = 3

// RepeatStatementTimeouts calls migrate, the call that applies migrations to a template or a test's
// database as it is built, and calls it again where a statement of a migration ended at its
// statement_timeout, at most three times in all. A migration can set itself a short bound, which a
// stall of the server's disk outlasts, and production's migrate Job starts again after it too. A
// file applies whole or not at all, so migrate must go on from the files the database records, or
// apply one file alone. Any other error is migrate's answer at once, and so is every error once ctx
// is done. So is an error that joins others, whatever they are: a timeout beside a cleanup's failure
// would hide that failure, and a cleanup that times out says nothing of the migration. So is the
// runner's own cancel of a lock wait, which has the same SQLSTATE: its error is of a type with a
// LockTimeout method (pgmigrate.LockTimeoutError). The message does not tell that cancel from a
// timeout: where one of several statements sent together passes its limit and ends before the server
// checks, PostgreSQL ends the next statement and says "due to user request". Each repeat logs the
// error that ended the call before it, which names the file.
func RepeatStatementTimeouts(ctx context.Context, migrate func(context.Context) error) error {
	for call := 1; ; call++ {
		err := migrate(ctx)
		if call == migrateCalls || ctx.Err() != nil || !isStatementTimeout(err) {
			return err
		}
		slog.WarnContext(ctx, "testdb: a migration ended at its statement_timeout, and the build calls migrate again",
			"call", call, "calls", migrateCalls, "error", err)
	}
}

func isStatementTimeout(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if _, ok := err.(interface{ LockTimeout() bool }); ok {
			return false
		}
		if pgErr, ok := err.(*pgconn.PgError); ok {
			return pgErr.Code == pgerrcode.QueryCanceled
		}
	}
	return false
}
