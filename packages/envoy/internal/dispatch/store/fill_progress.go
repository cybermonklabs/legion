package store

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ProgressRowGone wraps err in sentinel where it is one of the absences of a fill's progress
// infrastructure, and hands back every other error as it stands. 42P01 is undefined_table, which
// is what Postgres answers for the whole statement when a table it names is not there; 42883 is
// undefined_function, which it answers when a function the statement calls, directly or in a
// function's body, is not there. Either is wrapped whichever object the error names. Since the boot
// migrates before it serves, either absence means a database repaired by hand, restored from a dump
// taken before the migration that creates the object, or in the middle of a move (api's
// progressRowGone). pgx.ErrNoRows is what a `select` of the one row answers when the table is there
// and the row is not. The fills answer through it, each with its own sentinel, docs' anchor
// artifact spelling fill among them.
func ProgressRowGone(sentinel, err error) error {
	var pgErr *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "42883")) {
		return fmt.Errorf("%w: %w", sentinel, err)
	}
	return err
}
