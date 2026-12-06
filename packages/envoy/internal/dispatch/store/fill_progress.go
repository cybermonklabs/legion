package store

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// progressRowGone wraps err in sentinel where it is one of the two absences of a fill's progress
// row, and hands back every other error as it stands. 42P01 is undefined_table, which is what
// Postgres answers for the whole statement when the table is not there; pgx.ErrNoRows is what a
// `select` of the one row answers when the table is there and the row is not. The four fills
// answer through it, each with its own sentinel (ErrSearchItemsFillGone,
// ErrPriorityMembersProgressGone, ErrPriorityMembersFieldsProgressGone,
// ErrIssueResolvedProgressGone).
func progressRowGone(sentinel, err error) error {
	var pgErr *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgErr) && pgErr.Code == "42P01") {
		return fmt.Errorf("%w: %w", sentinel, err)
	}
	return err
}
