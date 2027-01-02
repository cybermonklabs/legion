//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"
)

// TestEachRoundLeavesTheIndexOfWordPairsWithoutStatistics runs two rounds of the background index
// builds: one where a migration built the index, and one that builds the index again after a drop.
// PostgreSQL gives a new index statistics of each column that is an expression, and after each round
// the column of the pairs has none.
func TestEachRoundLeavesTheIndexOfWordPairsWithoutStatistics(t *testing.T) {
	t.Parallel()
	ctx, store := context.Background(), openTestStore(t)
	target := func() (target int) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select coalesce(attstattarget, -1) from pg_attribute
			where attrelid = 'search_items_word_pairs'::regclass and attnum = 3`).Scan(&target); err != nil {
			t.Fatal(err)
		}
		return target
	}
	round := func(what string, want []IndexName) {
		t.Helper()
		built, err := store.BuildOwedIndexes(ctx, nil, nil)
		if err != nil || !slices.Equal(built, want) {
			t.Fatalf("%s: the round built %v (%v), want %v", what, built, err, want)
		}
		if got := target(); got != 0 {
			t.Errorf("%s: the statistics target of the pairs is %d after the round, want 0", what, got)
		}
	}
	if target() == 0 {
		t.Fatal("the index has no statistics before the first round, so this test cannot see a round turn them off")
	}
	round("with the index of the migration", nil)
	if _, err := store.Pool.Exec(ctx, `drop index search_items_word_pairs`); err != nil {
		t.Fatal(err)
	}
	round("after a drop", publicIndexes(searchWordPairsIndex))
}
