package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const beginKeyFillsAgain = `update key_fills set next_block = 0, stale = 0, done_at = null where table_name = any($1) returning table_name`

// BeginKeyFillsAgain makes the fill walk each of KeyFillStepsToBeginAgain again, and returns those steps. started_at stays,
// because the triggers read from it that the fill has begun.
func BeginKeyFillsAgain(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, beginKeyFillsAgain, KeyFillStepsToBeginAgain())
	if err != nil {
		return nil, fmt.Errorf("begin the steps of the key fill again: %w", err)
	}
	begun, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("begin the steps of the key fill again: %w", err)
	}
	missing := slices.DeleteFunc(KeyFillStepsToBeginAgain(), func(step string) bool { return slices.Contains(begun, step) })
	if len(missing) != 0 {
		return nil, fmt.Errorf("key_fills does not name %s, so no step begins again", strings.Join(missing, ", "))
	}
	return begun, nil
}

// KeyFillStepsLeft names the steps of the key fill that have not ended, in their order.
func KeyFillStepsLeft(ctx context.Context, q Queryer) ([]string, error) {
	var left []string
	if err := q.QueryRow(ctx, `select array(select step `+fromKeyFillStepsLeft+` order by place)`, keyFillSteps()).Scan(&left); err != nil {
		return nil, fmt.Errorf("read which steps of the key fill have not ended: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	return left, nil
}
