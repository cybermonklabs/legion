//go:build testhooks

package search_test

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

// TestASearchOfOneStatusScoresItsIndexOnce searches among 1,500 comments for the three whose issue is
// done. The index cannot test a status, so the scan passes every comment that holds the word. A scan
// without a limit takes 1,000 scored rows at first, and scores all rows again for each doubling.
func TestASearchOfOneStatusScoresItsIndexOnce(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(24, 24))
	rows := []keywordRow{{kind: "issue", project: "HOME", text: "Second thread", at: keywordRowsEpoch}}
	for range 1500 {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(1+draw.IntN(4), 0, 3+draw.IntN(40), draw), at: keywordRowsEpoch})
	}
	database := newKeywordListWorld(t, rows, "HOME")
	apitest.SeedExec(t, database, "the status of the second issue", `update issues set status = 'done' where key = 'HOME-1001'`)
	apitest.SeedExec(t, database, "its comments", `insert into comments (issue_key, author, body) select 'HOME-1001', '{"kind":"user","id":"alice"}', 'aurora pad ' || n from generate_series(1, 3) n`)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	search := keywordListSearch{kinds: []string{"comment"}, fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: "aurora", Status: "done"}}
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		passes := func(reset bool) (count int) {
			t.Helper()
			if err := tx.QueryRow(ctx, `select bm25_debug_scoring_passes($1)`, reset).Scan(&count); err != nil {
				t.Fatalf("read how often the indexes were scored: %v", err)
			}
			return count
		}
		var want []string
		if err := tx.QueryRow(ctx, `select array_agg('comment ' || id order by id) from comments where issue_key = 'HOME-1001'`).Scan(&want); err != nil {
			t.Fatal(err)
		}
		passes(true)
		got := bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, oneList)))
		if scored := passes(false); scored != 1 {
			t.Errorf("the search scores its index %d times, want once", scored)
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("the search lists %q, want the comments of the issue that is done: %q", got, want)
		}
	})
}
