package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// KeyFillLease is held by a pass of the key fill from its first step to its end, while it rests between two batches too.
const KeyFillLease = "key-fill"

// ErrKeyFillRuns is BeginKeyFillsAgain finding a pass of the key fill.
var ErrKeyFillRuns = errors.New("a server makes a pass of the key fill, which holds the lease " + KeyFillLease + " until its last batch and its rests are over")

const beginKeyFillsAgain = `update key_fills set next_block = 0, stale = 0, done_at = null where table_name = any($1) returning table_name`

// BeginKeyFillsAgain makes the fill walk each of KeyFillStepsToBeginAgain again, and returns those steps. started_at stays,
// because the triggers read from it that the fill has begun.
// It takes the fill's lease for tx's transaction, because a pass that goes on could end a later step before the steps that it
// reads from.
func BeginKeyFillsAgain(ctx context.Context, tx pgx.Tx) ([]string, error) {
	if free, err := duty.TryTransactionLease(ctx, tx, KeyFillLease); err != nil {
		return nil, err
	} else if !free {
		return nil, ErrKeyFillRuns
	}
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

// KeyFillStepsToBeginAgain names the steps of the key fill that begin again once a server has run that records no session's
// use: they add an agent's project to its words in somebody else's item.
func KeyFillStepsToBeginAgain() []string {
	return []string{
		"agent_sessions", "agent_sessions_projects", "agent_sessions_keys", "session_titles_writer",
		"comment_deliveries_error_author", "comment_deliveries_error_receipts",
		"message_deliveries_error_author", "message_deliveries_error_receipts",
		"definitions_answer_author",
	}
}
