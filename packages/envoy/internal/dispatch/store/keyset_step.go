package store

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// KeysetStep answers the last key of the next rows of a walk over a table's key, and whether more
// can follow it. A walk that looks for few rows among many reads up to that key and goes on from
// it, so that each of its statements is bounded by the rows it passes: a limit on the rows it finds
// bounds nothing where it finds none. keys selects the keys that follow the walk's place, as the
// column key and in ascending order. An empty key is the walk's end.
func KeysetStep(ctx context.Context, q Queryer, rows int, keys string, args ...any) (last string, more bool, err error) {
	var passed int
	err = q.QueryRow(ctx, `
		select step.key::text, count(*) over ()
		from (`+keys+` limit `+strconv.Itoa(rows)+`) step
		order by step.key desc limit 1`, args...).Scan(&last, &passed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return last, passed == rows, err
}
