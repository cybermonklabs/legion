package api

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// fusionItem is one item of TestSearchFusesTheTwoListsByRank's fixture, as the test reads it on
// each list: "kind/id" as searchResultKeys writes it, and the cosine its vector has with the
// query's (angledVector), below searchMeaningFloor for an item the meaning list does not hold.
type fusionItem struct {
	key    string
	cosine float64
}

// TestSearchFusesTheTwoListsByRank holds RB4 of dispatch://INFRA-5537/spec (the check
// cb-fusion): a search of the present fuses its keyword list and its meaning list by reciprocal
// rank, each list one list across every kind and ranked by its own score, so an item scores
// searchRankFusionKeywordWeight / (searchRankFusionK + its keyword place) plus
// searchRankFusionMeaningWeight / (searchRankFusionK + its meaning place), a list that does not
// hold it adding nothing (searchRankFusedSQL).
//
// The fixture is four items of four kinds. Three hold the query's word: an issue in its title, a
// document three times in its body and a comment once in its body, so ts_rank_cd ranks the issue
// first, the document second and the comment third. The fourth, an ask, holds no word of it.
// Their vectors (angledVector) put the comment nearest the query, then the ask, the document and
// last the issue, each above searchMeaningFloor, and nothing else the fixture writes is near it.
// The document is its project's own, not an issue's, so the placement moves no issue
// (searchPlacement) and the page lists the items as the fusion scores them.
//
// The test reads each list's order where it can know it apart from the fusion: the keyword list's
// from the keystroke tier's answer (keywords_only=true), which is that one list alone, and the
// meaning list's from the cosines it gave the vectors. From them it computes the reciprocal rank
// fusion with the code's constants, and the full search's page must list the items in that
// order, each scoring what the fusion gives it. Main's weighted sum (searchFusedSQL: each item's
// ts_rank_cd times searchKeywordWeight plus its cosine times searchMeaningWeight, over
// searchFusionK + 1) orders the same items otherwise - the issue's title hit leads it, where the
// comment both lists hold near their heads leads the fusion - and the test computes that order too
// and fails unless the two differ, so it cannot pass on main's fusion.
func TestSearchFusesTheTwoListsByRank(t *testing.T) {
	t.Parallel()
	const query = "quillon"
	const issueTitle, issueSpec = "Quillon forging", "Routine upkeep."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		query: queryVector(),
		issueEmbeddingText(issueTitle, issueSpec): angledVector(0.3, 2),
	}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "FUSE", issueTitle, issueSpec)
	host := createSearchIssue(t, handler, "FUSE", "Harbour logbook", "Nothing of note.")
	document := createProjectDocument(t, handler, "FUSE", "notes.md", "# Notes\n\nThe quillon, the quillon and the quillon again.\n")
	comment := createThreadComment(t, handler, host, map[string]any{"body": "One quillon was chipped."}, "alice")
	ask := createSearchAsk(t, handler, host, "Which steel for the guard?", "Spring steel", "Mild steel")

	// The writes record their blocks; their windows are the tick's.
	windowOwedOwners(t, deps)
	embedWindowsAs(t, database, embedder, "document_block", document.ID, angledVector(0.6, 3))
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment.ID, angledVector(0.9, 4))
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, angledVector(0.8, 5))
	processAllPending(t, database, embedder)

	items := []fusionItem{
		{"issue " + issue.Key, 0.3},
		{"document " + document.ID, 0.6},
		{"comment " + comment.ID, 0.9},
		{"ask " + ask, 0.8},
	}

	// The keyword list: the keystroke tier ranks that one list alone, which no issue moves on, and
	// holds every item that shares the query's word and no other.
	keywordList := searchRowsOf(searchResponse(t, handler, "q="+query+"&keywords_only=true"))
	if want := []string{items[0].key, items[1].key, items[2].key}; !slices.Equal(slices.Sorted(slices.Values(keywordList)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("the keyword list holds %v, want the three items that hold %q, %v", keywordList, query, want)
	}
	// The meaning list: every item whose cosine clears the floor, nearest first.
	meaning := slices.Clone(items)
	slices.SortFunc(meaning, func(a, b fusionItem) int { return cmp.Compare(b.cosine, a.cosine) })
	var meaningList []string
	for _, item := range meaning {
		if item.cosine >= searchMeaningFloor {
			meaningList = append(meaningList, item.key)
		}
	}

	// place is an item's 1-based place on list, and 0 where the list does not hold it. Each
	// fusion adds a list's term for the items that list holds, and nothing for the rest.
	place := func(list []string, key string) int { return slices.Index(list, key) + 1 }
	rrf := map[string]float64{}
	weighted := map[string]float64{}
	for _, item := range items {
		if at := place(keywordList, item.key); at > 0 {
			rrf[item.key] += searchRankFusionKeywordWeight / float64(searchRankFusionK+at)
			weighted[item.key] += searchKeywordWeight * searchKeywordScore(t, database, query, item.key) / (searchFusionK + 1)
		}
		if at := place(meaningList, item.key); at > 0 {
			rrf[item.key] += searchRankFusionMeaningWeight / float64(searchRankFusionK+at)
			weighted[item.key] += searchMeaningWeight * item.cosine / (searchFusionK + 1)
		}
	}
	wantOrder, mainOrder := fusionOrder(t, "rank fusion", rrf), fusionOrder(t, "main's weighted sum", weighted)
	if slices.Equal(wantOrder, mainOrder) {
		t.Fatalf("rank fusion and main's weighted sum both order the fixture %v, so the page cannot tell them apart", wantOrder)
	}

	full := searchResponse(t, handler, "q="+query)
	if full.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", full.Degraded)
	}
	if got := searchRowsOf(full); !slices.Equal(got, wantOrder) {
		t.Fatalf("the page lists %v, want rank fusion's order %v (keyword list %v, meaning list %v; main's weighted sum orders %v)",
			got, wantOrder, keywordList, meaningList, mainOrder)
	}
	for _, result := range full.Results {
		key := result.Kind + " " + result.ID
		if math.Abs(result.Rank-rrf[key]) > 1e-12 {
			t.Errorf("%s scored %v, want %v, its places on the two lists fused", key, result.Rank, rrf[key])
		}
	}
}

// fusionOrder is the keys of scores, highest score first. Two items scoring alike would be
// ordered by recency and id, which the page does not show, so it fails t on a tie: the fixture
// must give each item a score of its own under each fusion it is ordered by.
func fusionOrder(t *testing.T, fusion string, scores map[string]float64) []string {
	t.Helper()
	keys := make([]string, 0, len(scores))
	for key := range scores {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return cmp.Compare(scores[b], scores[a]) })
	for index := 1; index < len(keys); index++ {
		if scores[keys[index-1]] == scores[keys[index]] {
			t.Fatalf("%s scores %s and %s alike (%v), so the fixture does not decide their order",
				fusion, keys[index-1], keys[index], scores[keys[index]])
		}
	}
	return keys
}

// searchKeywordScore is what search's keyword list ranks the item of row ("kind id", as
// searchRowsOf writes it) at for query: ts_rank_cd with the length normalisation
// searchKeywordLegsSQL passes, over the search vector its kind's keyword arm reads - an issue's
// own row's, a document's document_search row's, and a comment's, an ask's or a message's own
// row's.
func searchKeywordScore(t *testing.T, database *store.Store, query, row string) float64 {
	t.Helper()
	kind, id, _ := strings.Cut(row, " ")
	from := map[string]string{
		"issue":    "issues where key = $2",
		"document": "document_search where artifact_id = $2::uuid",
		"comment":  "comments where id = $2::uuid",
		"ask":      "asks where id = $2::uuid",
		"message":  "messages where id = $2::uuid",
	}[kind]
	if from == "" {
		t.Fatalf("no keyword arm ranks an item of kind %q", kind)
	}
	var rank float32
	if err := database.Pool.QueryRow(context.Background(),
		"select ts_rank_cd(search, websearch_to_tsquery('english', $1), 32) from "+from, query, id).Scan(&rank); err != nil {
		t.Fatalf("read the keyword rank of %s: %v", row, err)
	}
	return float64(rank)
}
