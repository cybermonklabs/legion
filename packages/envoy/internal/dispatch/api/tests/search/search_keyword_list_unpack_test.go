//go:build testhooks

package search_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheStoredWordsOfARowAreUnpackedOnceForEveryWordOfASearch scores six texts of 1,500 words, whose
// stored word lists PostgreSQL keeps compressed beside the table, in searches for two and for twelve
// of their words, by the weights of the shared index and by those of each kind's own index. Each
// unpacking of a list reads its blocks, so the longer search may read no more.
func TestTheStoredWordsOfARowAreUnpackedOnceForEveryWordOfASearch(t *testing.T) {
	t.Parallel()
	words := strings.Fields("aurora tidewater lantern sextant compass harbor granite meadow thunder velvet walnut zephyr")
	var rows []keywordRow
	for _, kind := range []string{"document", "comment"} {
		for at := range 3 {
			rows = append(rows, keywordRow{kind: kind, project: "HOME", text: fmt.Sprintf("%s %s %d", strings.Join(words, " "), differentWords(1500), at), at: keywordRowsEpoch})
		}
	}
	database := newKeywordListWorld(t, rows, "HOME")
	own := []string{"document", "comment"}
	read := func(exact string, asked []string) (blocks float64) {
		t.Helper()
		var raw []byte
		if err := database.Pool.QueryRow(t.Context(), `explain (analyze, buffers, format json) with `+searchkit.SearchBM25ProbeForTest()+`, `+core.SearchKeywordListLengthStepsForTest()+`, `+searchkit.SearchKeywordListOwnProbesForTest(own)+`
			select c.id, `+exact+`
			  from (select s.kind, s.id, s.ctid as item from search_items s where s.search @@ 'aurora'::tsquery) c`,
			strings.Join(asked, " ")).Scan(&raw); err != nil {
			t.Fatalf("explain the scores of %d words: %v", len(asked), err)
		}
		plan := explaintest.OnePlan(t, raw)
		nodes := explaintest.Nodes(t, plan)
		for at, node := range nodes {
			if node.Relation != "search_items_bm25_terms" || node.Loops == 0 {
				continue
			}
			for nodes[at].Type != "Aggregate" {
				at = nodes[at].Parent
			}
			if scored := nodes[at].Loops; scored != float64(len(rows)) {
				t.Fatalf("%.0f rows are scored, want %d:\n%s", scored, len(rows), explaintest.Outline(t, plan))
			}
			return nodes[at].SharedHitBlocks + nodes[at].SharedReadBlocks
		}
		t.Fatalf("no row is scored from its stored words:\n%s", explaintest.Outline(t, plan))
		return 0
	}
	for name, kinds := range map[string][]string{"the shared index": nil, "each kind's own index": own} {
		exact, _ := searchkit.SearchKeywordListExactForTest(kinds)
		two, twelve := read(exact, words[:2]), read(exact, words)
		if two < float64(3*len(rows)) {
			t.Fatalf("%s: the scores of two words read %.0f blocks for %d rows, so the word lists are not kept beside the table", name, two, len(rows))
		}
		if twelve > two+float64(len(rows)) {
			t.Errorf("%s: the scores of twelve words read %.0f blocks, and those of two words %.0f: the word lists are unpacked again for each word", name, twelve, two)
		}
	}
}
