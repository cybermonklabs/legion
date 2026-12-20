package issuelist

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// Rows that Terms of the order rank orders come by rank, then by creation time where ranks tie,
// then by key as bytes where both tie, and its descending terms read the same rows exactly
// backwards. Every other order has no terms of its own: the listing writes it.
func TestTermsOrderRowsByRankThenCreationThenKey(t *testing.T) {
	t.Parallel()
	for _, keys := range []Keys{{}, {Sort: SortStatus}, {Sort: SortStatus, Descending: true}} {
		if got := Terms(keys); got != "" || keys.Rank() {
			t.Errorf("Terms(%+v) = %q, Rank %t; want no terms of its own", keys, got, keys.Rank())
		}
	}
	database := storetest.Open(t)
	read := func(keys Keys) []string {
		t.Helper()
		// The rows as the issues table holds them: rank in the C collation its column carries.
		rows, err := database.Pool.Query(context.Background(), `select i.key from (
			select rank collate "C" as rank, created_at, key from (values
				('N', timestamptz '2026-01-01 00:00:01+00', 'AA-1'),
				('M', timestamptz '2026-01-01 00:00:03+00', 'BB-1'),
				('M', timestamptz '2026-01-01 00:00:02+00', 'CC-2'),
				('M', timestamptz '2026-01-01 00:00:02+00', 'CC-10'),
				('a', timestamptz '2026-01-01 00:00:00+00', 'DD-1'),
				('Z', timestamptz '2026-01-01 00:00:04+00', 'EE-1')
			) as v(rank, created_at, key)) as i
			order by `+Terms(keys))
		if err != nil {
			t.Fatalf("order the rows by %q: %v", Terms(keys), err)
		}
		defer rows.Close()
		var order []string
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				t.Fatal(err)
			}
			order = append(order, key)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return order
	}
	want := []string{"CC-10", "CC-2", "BB-1", "AA-1", "EE-1", "DD-1"}
	if got := read(Keys{Sort: SortRank}); !slices.Equal(got, want) {
		t.Errorf("the order rank reads %v, want %v", got, want)
	}
	slices.Reverse(want)
	if got := read(Keys{Sort: SortRank, Descending: true}); !slices.Equal(got, want) {
		t.Errorf("the order rank read backwards reads %v, want %v", got, want)
	}
}
