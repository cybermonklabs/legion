package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The bm25 read takes each candidate's text score from one ordered scan of the index over every
// kind (searchBM25Index), read from the index's postings, and computes none from a candidate's
// text where the scan reached it (searchBM25ReadSQL): computing a score from the text reads and
// parses all of it, and that was 485 ms of a 500 ms read on the load test's seed. In the read's
// analyzed plan the scan of searchBM25Index runs once and reads the candidates and the specs that
// hold the word too, and the read of a candidate's text by its ctid, for a candidate the scan did
// not reach, never runs. The body list still holds the candidates in the order of the score
// computed from each text, but where two such scores are within 1e-6 of each other, the index
// keeping its scores as float4: the issues are written best match first, so an order the scores
// did not set (the newest first) is the reverse of it.
//
// Control: with the read's coalesce taking the score computed from the text first and the scan's
// second, the read of each candidate's text ran once a candidate (loops 12) and this test failed.
func TestTheBM25ReadScoresItsCandidatesFromOneScanOfTheIndex(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	const issues = 12
	for at := range issues {
		repeats := issues - at
		spec := strings.Repeat("The orrery turns once a day. ", repeats) + strings.Repeat("Filler words of the survey. ", at+1)
		createInteractionIssue(t, handler, fmt.Sprintf("ORRERY%c", 'A'+at), fmt.Sprintf("Survey %d", at), spec)
	}
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << searchIssueKind),
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}

	plan := explainBM25Read(t, ctx, database, "explain (analyze, format json) ", bm25ReadOf(parameters), parameters)
	var scans, texts []explaintest.Node
	var reads []string
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "search_items" {
			reads = append(reads, fmt.Sprintf("%s alias %q loops %v rows %v", node, node.Alias, node.Loops, node.Rows))
		}
		switch {
		case node.Index == searchBM25Index:
			scans = append(scans, node)
		case node.Relation == "search_items" && node.Alias == "candidate_text":
			texts = append(texts, node)
		}
	}
	// The scan reads the issues and their specs, which hold the word too, in score order, and stops
	// once it has read every candidate.
	if len(scans) != 1 || scans[0].Type != "Index Scan" || scans[0].OrderBy == "" || scans[0].Loops != 1 ||
		scans[0].Rows < issues || scans[0].Rows > 2*issues {
		t.Fatalf("the read's scans of %s are %+v, want one ordered Index Scan that runs once and reads the %d candidates and at most "+
			"their %d specs; the read's reads of search_items are:\n%s", searchBM25Index, scans, issues, issues, strings.Join(reads, "\n"))
	}
	if len(texts) != 1 || texts[0].Loops != 0 {
		t.Fatalf("the read's reads of a candidate's text by its ctid are %v, want one that never runs; the read's reads of search_items are:\n%s",
			texts, strings.Join(reads, "\n"))
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read: %v", err)
	}
	var ids []string
	for at, list := range read.lists {
		if list == searchListKeyword {
			ids = append(ids, read.ids[at])
		}
	}
	if len(ids) != issues {
		t.Fatalf("the body list holds %v, want the %d issues", ids, issues)
	}
	score := func(id string) float64 {
		var computed float64
		if err := tx.QueryRow(ctx, `select bm25_text_bm25query_score(text, to_bm25query($1, `+store.QuoteLiteral(searchBM25Index)+`))
			from search_items where kind = 'issue' and id = $2`, read.engine.ranked, id).Scan(&computed); err != nil {
			t.Fatalf("score %s from its text: %v", id, err)
		}
		return computed
	}
	for at := 1; at < len(ids); at++ {
		// Scores are negative, the best match the lowest.
		if before, after := score(ids[at-1]), score(ids[at]); before > after+1e-6 {
			t.Errorf("the body list holds %s (%v) before %s (%v), want the better score first: %v", ids[at-1], before, ids[at], after, ids)
		}
	}
}
