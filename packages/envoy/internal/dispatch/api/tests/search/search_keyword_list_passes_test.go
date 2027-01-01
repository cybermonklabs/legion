//go:build testhooks

package search_test

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestASearchThatPassesManyRowsScoresEachIndexOnce searches among 1,500 comments for the three rows of
// an issue that is done and the issue itself, for the three asks in the index over every kind, and for
// that issue by its kind and its status. An index tests neither a status nor a kind, so a scan passes
// every comment that holds the word. A scan without a limit takes 1,000 scored rows at first, and scores
// the whole index again for each doubling. A search for a word that no row holds scores each index once.
// The setting for this ends with the keyword read, and is larger where a search names both a status and
// a kind that is no comment.
func TestASearchThatPassesManyRowsScoresEachIndexOnce(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(24, 24))
	rows := []keywordRow{{kind: "issue", project: "HOME", text: "Second aurora thread", at: keywordRowsEpoch}}
	for range 1500 {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(1+draw.IntN(4), 0, 3+draw.IntN(40), draw), at: keywordRowsEpoch})
	}
	for range 3 {
		rows = append(rows, keywordRow{kind: "ask", project: "HOME", text: keywordText(1, 0, 20, draw), at: keywordRowsEpoch})
	}
	database := newKeywordListWorld(t, rows, "HOME")
	apitest.SeedExec(t, database, "the status of the second issue", `update issues set status = 'done' where key = 'HOME-1001'`)
	apitest.SeedExec(t, database, "its comments", `insert into comments (issue_key, author, body) select 'HOME-1001', '{"kind":"user","id":"alice"}', 'aurora pad ' || n from generate_series(1, 3) n`)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	sent := &storetest.SentStatements{}
	database = storetest.SentStore(t, database, sent)
	for _, search := range []struct {
		keywordListSearch
		rows, batch string
	}{
		{keywordListSearch{name: "one status", fields: searchkit.SearchParametersFieldsForTest{Status: "done"}, path: pathOneNarrow},
			`select array_agg('comment ' || id order by id) || array['issue HOME-1001'] from comments where issue_key = 'HOME-1001'`, "16000"},
		{keywordListSearch{name: "one kind in the index over every kind", fields: searchkit.SearchParametersFieldsForTest{WideRows: 1}, kinds: []string{"ask"}, path: pathOneWide},
			`select array_agg('ask ' || id order by id) from asks`, "16000"},
		{keywordListSearch{name: "one kind and one status", fields: searchkit.SearchParametersFieldsForTest{Status: "done"}, kinds: []string{"issue"}, path: pathOneNarrow},
			`select array['issue HOME-1001']`, "100000"},
	} {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			ask := func(sql string, into any) {
				t.Helper()
				if err := tx.QueryRow(ctx, sql).Scan(into); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			scored := func(word string) (passes int, list []string) {
				t.Helper()
				search.fields.Viewer, search.fields.Project, search.fields.Text = readerOf("HOME"), "HOME", word
				ask(`select bm25_debug_scoring_passes(true)`, &passes)
				read := readKeywordList(t, ctx, tx, search.parameters(t, oneList))
				ask(`select bm25_debug_scoring_passes()`, &passes)
				if path := searchkit.SearchBM25ReadPathForTest(&read); path != search.path {
					t.Fatalf("%s: the search reads by %s, want %s", search.name, path, search.path)
				}
				return passes, bm25BodyList(read)
			}
			var before, after string
			ask(`select current_setting('pg_textsearch.default_limit')`, &before)
			once, _ := scored("borealis")
			from := sent.StatementCount()
			passes, got := scored("aurora")
			if !slices.ContainsFunc(sent.StatementsSince(from), func(one storetest.SentStatement) bool {
				return one.SQL == "set local pg_textsearch.default_limit = "+search.batch
			}) {
				t.Errorf("%s: the search does not take %s rows at first", search.name, search.batch)
			}
			ask(`select current_setting('pg_textsearch.default_limit')`, &after)
			var want []string
			ask(search.rows, &want)
			if once == 0 || passes != once {
				t.Errorf("%s: the indexes are scored %d times, want %d as for a word that no row holds", search.name, passes, once)
			}
			if slices.Sort(got); !slices.Equal(got, want) {
				t.Errorf("%s: the list is %q, want %q", search.name, got, want)
			}
			if after != before {
				t.Errorf("%s: the first batch is still %s rows after the read, want %s", search.name, after, before)
			}
		})
	}
}
