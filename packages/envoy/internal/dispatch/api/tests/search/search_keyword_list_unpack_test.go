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

// TestTheStoredWordsOfARowAreUnpackedOnceForEveryWordOfASearch scores six texts of 1,500 words and
// three short comments in searches for two and for nineteen of their words, by the weights of the shared
// index and by those of each kind's own index. PostgreSQL keeps the stored word lists of a long text
// compressed beside the table, and each unpacking of a list reads its blocks, so the longer search may
// read no more. A short text has no stored words: to_tsvector takes the text itself apart, and the plan
// counts how often.
func TestTheStoredWordsOfARowAreUnpackedOnceForEveryWordOfASearch(t *testing.T) {
	t.Parallel()
	words := strings.Fields("aurora tidewater lantern sextant compass harbor granite meadow thunder velvet walnut zephyr cobalt ember falcon glacier juniper lagoon marble")
	own := []string{"document", "comment"}
	var rows []keywordRow
	for _, kind := range own {
		for at := range 3 {
			rows = append(rows, keywordRow{kind: kind, project: "HOME", text: fmt.Sprintf("%s %s %d", strings.Join(words, " "), differentWords(1500), at), at: keywordRowsEpoch})
		}
	}
	const long, short = 6, 3
	for at := range short {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: fmt.Sprintf("%s brief %d", strings.Join(words, " "), at), at: keywordRowsEpoch})
	}
	database := newKeywordListWorld(t, rows, "HOME")
	explain := func(exact, scored string, asked []string) (nodes []explaintest.Node, outline string) {
		t.Helper()
		var raw []byte
		if err := database.Pool.QueryRow(t.Context(), `explain (analyze, buffers, format json) with `+searchkit.SearchBM25ProbeForTest()+`, `+core.SearchKeywordListLengthStepsForTest()+`, `+searchkit.SearchKeywordListOwnProbesForTest(own)+`
			select c.id, `+exact+`
			  from (select s.kind, s.id, s.ctid as item from search_items s where s.search @@ to_tsquery('english', $2)) c`,
			strings.Join(asked, " "), scored).Scan(&raw); err != nil {
			t.Fatalf("explain the scores of %d words: %v", len(asked), err)
		}
		plan := explaintest.OnePlan(t, raw)
		return explaintest.Nodes(t, plan), explaintest.Outline(t, plan)
	}
	read := func(exact string, asked []string) (blocks float64) {
		t.Helper()
		nodes, outline := explain(exact, "aurora & !brief", asked)
		for at, node := range nodes {
			if node.Relation != "search_items_bm25_terms" || node.Loops == 0 {
				continue
			}
			for nodes[at].Type != "Aggregate" {
				at = nodes[at].Parent
			}
			if scored := nodes[at].Loops; scored != long {
				t.Fatalf("%.0f long texts are scored, want %d:\n%s", scored, long, outline)
			}
			return nodes[at].SharedHitBlocks + nodes[at].SharedReadBlocks
		}
		t.Fatalf("no row is scored from its stored words:\n%s", outline)
		return 0
	}
	takenApart := func(exact string, asked []string) (times float64) {
		t.Helper()
		nodes, outline := explain(exact, "aurora & brief", asked)
		for _, node := range nodes {
			if node.FunctionName == "unnest" && node.Alias == "u" {
				times += node.Loops
			}
		}
		if times < short {
			t.Fatalf("%.0f short texts are taken apart, want %d:\n%s", times, short, outline)
		}
		return times
	}
	for name, kinds := range map[string][]string{"the shared index": nil, "each kind's own index": own} {
		exact, _ := searchkit.SearchKeywordListExactForTest(kinds)
		two, nineteen := read(exact, words[:2]), read(exact, words)
		if two < 3*long {
			t.Fatalf("%s: the scores of two words read %.0f blocks for %d long texts, so the word lists are not kept beside the table", name, two, long)
		}
		if nineteen > two+long {
			t.Errorf("%s: the scores of nineteen words read %.0f blocks, and those of two words %.0f: the word lists are unpacked again for each word", name, nineteen, two)
		}
		if times := takenApart(exact, words); times != short {
			t.Errorf("%s: %d short texts are taken apart %.0f times for the scores of nineteen words, want once for each text", name, short, times)
		}
	}
}
