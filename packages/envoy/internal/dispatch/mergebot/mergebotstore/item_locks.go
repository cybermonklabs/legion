package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockItemsOfStaging(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, commits ...string) error {
	var members []memberRow
	var sha *string
	err := tx.QueryRow(ctx, `select members, sha from merge_bot_stagings where repo=$1 and id=$2`, repo, id).Scan(&members, &sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if sha != nil {
		commits = append(commits, *sha)
	}
	return store.LockItemsOfRows(ctx, tx, store.PullRequestsOf(repo, numbersOf(members)...), commits...)
}

func numbersOf(members []memberRow) []int {
	numbers := make([]int, 0, len(members))
	for _, m := range members {
		numbers = append(numbers, m.Number)
		if m.Lower > 0 {
			numbers = append(numbers, m.Lower)
		}
	}
	return numbers
}

func lockItemsOfMerge(ctx context.Context, tx pgx.Tx, id int64) error {
	var repo string
	var layers []mergebot.MergeLayer
	err := tx.QueryRow(ctx, `select repo, layers from merge_bot_merges where id=$1`, id).Scan(&repo, &layers)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	numbers := make([]int, len(layers))
	for i, l := range layers {
		numbers[i] = l.Number
	}
	return store.LockItemsOfRows(ctx, tx, store.PullRequestsOf(repo, numbers...))
}
