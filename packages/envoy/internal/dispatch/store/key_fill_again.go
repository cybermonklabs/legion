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
// No pass of the fill may go on meanwhile: it could end a later step before the steps that this one reads from.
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

// KeyFillsLeft says what the key fill has still to do, a step that only another release knows and a repair mark included.
func KeyFillsLeft(ctx context.Context, q Queryer) ([]string, error) { return keyFillsLeft(ctx, q) }
