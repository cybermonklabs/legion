package issuelist

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

func TestRankOrderOrdersRowsByRankThenCreationThenKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rows, err := database.Pool.Query(context.Background(), `select i.key from (
		select rank collate "C" as rank, created_at, key from (values
			('N', timestamptz '2026-01-01 00:00:01+00', 'AA-1'),
			('M', timestamptz '2026-01-01 00:00:03+00', 'BB-1'),
			('M', timestamptz '2026-01-01 00:00:02+00', 'CC-2'),
			('M', timestamptz '2026-01-01 00:00:02+00', 'CC-10'),
			('a', timestamptz '2026-01-01 00:00:00+00', 'DD-1'),
			('Z', timestamptz '2026-01-01 00:00:04+00', 'EE-1')
		) as v(rank, created_at, key)) as i
		order by `+RankOrder)
	if err != nil {
		t.Fatalf("order the rows by %q: %v", RankOrder, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"CC-10", "CC-2", "BB-1", "AA-1", "EE-1", "DD-1"}
	if !slices.Equal(got, want) {
		t.Errorf("the order of rank reads %v, want %v", got, want)
	}
}

func TestIssueListQTrimsAndBoundsUnicode(t *testing.T) {
	t.Parallel()
	full := strings.Repeat("Σ", 200)
	for _, test := range []struct {
		text, want string
		fits       bool
	}{{"  \t", "", true}, {" " + full + " ", full, true}, {full + "Σ", full + "Σ", false}} {
		if got, fits := (BoardFilters{Q: test.text}).Text(); got != test.want || fits != test.fits {
			t.Errorf("Text() for %q returned %q, %t; want %q, %t", test.text, got, fits, test.want, test.fits)
		}
	}
}
