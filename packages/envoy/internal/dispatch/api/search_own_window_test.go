package api

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The meaning statements of the present give each document and comment their keyword arms keep
// the meaning of its own windows (searchOwnWindowLegs): the tests here hold what a search answers
// with it, the page's order and the block a document hit names.

// ownWindowItemPositions is where each of items ("kind/id") stands in the page order of hits, -1
// where the page lacks it.
func ownWindowItemPositions(hits, items []string) []int {
	positions := make([]int, len(items))
	for index, item := range items {
		positions[index] = slices.Index(hits, item)
	}
	return positions
}

// TestAKeywordDocumentAndCommentRankWhereMainRanksThemAboveMessagesNearInMeaning holds the page a
// search of the present answers for a document and a comment that hold every word of the query
// and mean it, beside more messages near the query in meaning than a page holds: each document
// and comment stands where main's meaning statement at 497581c7 (mainAt4975Statements), whose
// document and comment arms read every window of their kinds, stands it on the same corpus, and
// both are on page one, first and second. On the scale searchMeaningWeight describes, the
// document's and the comment's words score below a message's meaning, so they lead the page only
// with the meaning of their own windows. The messages share no word with the query and are found
// by meaning alone.
func TestAKeywordDocumentAndCommentRankWhereMainRanksThemAboveMessagesNearInMeaning(t *testing.T) {
	t.Parallel()
	const project, query = "TIDES", "beacon tide table"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, project, "Harbour duty roster", "Who keeps the harbour watch.")
	document := createProjectDocument(t, handler, project, "harbour-notes.md",
		"# Harbour notes\n\nThe beacon tide table for the north harbour is out.\n")
	comment := searchComment(t, handler, issue.Key, "alice", "The beacon tide table is posted at the quay.")
	const messages = searchDefaultLimit + 5
	for n := range messages {
		id := searchIssueMessage(t, handler, issue.Key, "alice", fmt.Sprintf("Harbour watch log, entry %d.", n))
		embedWindowsAs(t, database, embedder, "message_block", "message/"+id, angledVector(0.85, 10+n))
	}
	windowOwedOwners(t, deps)
	embedWindowsAs(t, database, embedder, "document_block", document.ID, angledVector(0.9, 3))
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, angledVector(0.88, 4))
	processAllPending(t, database, embedder)

	items := []string{"document/" + document.ID, "comment/" + comment}
	response := searchResponse(t, handler, "q="+url.QueryEscape(query))
	if response.Degraded != "" {
		t.Fatalf("the search answered degraded %q: its meaning statement did not answer", response.Degraded)
	}
	var hits []string
	for _, result := range response.Results {
		hits = append(hits, result.Kind+"/"+result.ID)
	}
	messageHits := slices.DeleteFunc(slices.Clone(hits), func(hit string) bool { return !strings.HasPrefix(hit, "message/") })
	if len(messageHits) < searchDefaultLimit-2 {
		t.Fatalf("the page %v holds %d messages, want the rest of the page, so the messages' meaning decides nothing", hits, len(messageHits))
	}

	parameters := searchParameters{text: query, limit: searchDefaultLimit}
	main := readStatementAnswer(t, context.Background(), database, mainAt4975Statements(0).meaningEvery,
		searchMeaningQueryArguments(parameters, queryVector(), embedder.Identity()),
		searchScanSettings(searchMeaningScan, searchStatementBound))
	got, want := ownWindowItemPositions(hits, items), ownWindowItemPositions(main.items, items)
	if !slices.Equal(got, want) {
		t.Errorf("the document and the comment stand at %v of the page %v, want %v, where main's statement stands them in %v",
			got, hits, want, main.items)
	}
	if !slices.Equal(got, []int{0, 1}) {
		t.Errorf("the document and the comment stand at %v of the page %v, want first and second, above every message", got, hits)
	}
}

// TestASearchOfThePresentNamingCommentsOrDocumentsAloneRanksThemByTheirOwnWindows holds a search
// of the present whose kinds are comments, documents or both to the meaning statement, which ranks
// each comment and document its keyword arm keeps with the meaning of its own windows
// (searchOwnWindowLegs): of two comments the word matches alike, the one whose window means the
// query leads, though the other leads by keywords alone (same rank, same updated_at, and the lower
// id); of two documents the word matches alike, the older one, whose window means the query, leads,
// though the newer leads by keywords alone; and the document leading names a block. Each search's
// record names the meaning-every shape and an embedding step. That holds through /api/v1's two
// routes and /api/v2's. TestASearchOfCommentsOrDocumentsAloneTakesNoMeaningSlot holds that such
// a search takes no meaning slot.
func TestASearchOfThePresentNamingCommentsOrDocumentsAloneRanksThemByTheirOwnWindows(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"astrolabe": queryVector()}}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "OWNW", "Survey kit", "The kit list.")
	first := searchComment(t, handler, issue.Key, "alice", "Astrolabe note one.")
	second := searchComment(t, handler, issue.Key, "alice", "Astrolabe note two.")
	lower, higher := min(first, second), max(first, second)
	older := createProjectDocument(t, handler, "OWNW", "notes-one.md", "# Notes\n\nAstrolabe sighting one.\n")
	newer := createProjectDocument(t, handler, "OWNW", "notes-two.md", "# Notes\n\nAstrolabe sighting two.\n")
	windowOwedOwners(t, deps)
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+higher, angledVector(0.9, 2))
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+lower, angledVector(0.1, 3))
	embedWindowsAs(t, database, embedder, "document_block", older.ID, angledVector(0.9, 4))
	embedWindowsAs(t, database, embedder, "document_block", newer.ID, angledVector(0.1, 5))
	processAllPending(t, database, embedder)
	for _, row := range []struct {
		name, target string
		want         map[string][]string
	}{
		{"comments alone", "/api/v1/search/results?q=astrolabe&kind=comment",
			map[string][]string{"comment": {higher, lower}}},
		{"documents alone", "/api/v1/search?q=astrolabe&kind=document",
			map[string][]string{"document": {older.ID, newer.ID}}},
		{"comments and documents through /api/v2", "/api/v2/search-results?q=astrolabe&kind=comment&kind=document",
			map[string][]string{"comment": {higher, lower}, "document": {older.ID, newer.ID}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := searchUnindexedKinds(t, handler, row.target)
			if answer.degraded != "" {
				t.Errorf("%s answered degraded %q, want no mark", row.target, answer.degraded)
			}
			if fmt.Sprint(answer.hits) != fmt.Sprint(row.want) {
				t.Errorf("%s answered %v, want %v: the item whose own window means the query leads its kind", row.target, answer.hits, row.want)
			}
			served.detached.wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", answer.record)
			if record.Shape != searchShapeMeaningEvery || !slices.Contains(searchStepNames(record.Steps), searchStepEmbed) {
				t.Errorf("%s ran the shape %q with the steps %v, want %q with an embedding step",
					row.target, record.Shape, searchStepNames(record.Steps), searchShapeMeaningEvery)
			}
		})
	}
	documents := searchResponseOn(t, handler, "/api/v1/search", "q=astrolabe&kind=document")
	for _, result := range documents.Results {
		if named := result.BlockID != nil; named != (result.ID == older.ID) {
			t.Errorf("the document %s names a block: %t, want a block for %s alone, whose window means the query", result.ID, named, older.ID)
		}
	}
}

// TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore holds the comment window budget
// (searchOwnWindowCommentWindows): of two comments the word matches alike, the first in keyword
// order (the lower id) holds exactly the budget's windows, so the second's one window does not fit
// in what is left, and the second keeps its keyword score, though its window means the query: it
// ranks after the first, at the first's score, and names no block. The plan of the statement the
// search runs reads no more of the comment windows' rows, through embeddings_window_owner, than
// the budget (EXPLAIN ANALYZE). The control is the budget removed, under which the second comment
// takes its meaning row and leads, and the plan reads one window more than the budget.
func TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"astrolabe": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "OWNB", "Survey kit", "The kit list.")
	one := searchComment(t, handler, issue.Key, "alice", "Astrolabe note one.")
	two := searchComment(t, handler, issue.Key, "alice", "Astrolabe note two.")
	first, second := min(one, two), max(one, two)
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+second, angledVector(0.9, 2))
	processAllPending(t, database, embedder)
	ctx := context.Background()
	// The first comment's own window, and as many more as fill the budget, settled at the
	// embedder's identity with no vector to read.
	if written, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select 'comment_block', 'comment/' || $1 || '#s' || n, 'A window of no text', md5(n::text), md5(n::text), $2, array['s' || n]
		from generate_series(1, $3::int) n
	`, first, embedder.Identity(), searchOwnWindowCommentWindows-1); err != nil || written.RowsAffected() != searchOwnWindowCommentWindows-1 {
		t.Fatalf("give the first comment %d more windows: %v", searchOwnWindowCommentWindows-1, err)
	}
	var windows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = $1`,
		"comment/"+first).Scan(&windows); err != nil || windows != searchOwnWindowCommentWindows {
		t.Fatalf("the first comment holds %d windows (%v), want the budget's %d", windows, err, searchOwnWindowCommentWindows)
	}

	page := searchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
	if len(page) != 2 || page[0].ID != first || page[1].ID != second {
		t.Fatalf("the page is %+v, want the comment %s and then %s: the second's window does not fit in the budget", page, first, second)
	}
	if page[1].Rank != page[0].Rank || page[1].BlockID != nil {
		t.Errorf("the second comment scores %v beside the first's %v and names the block %v, want the first's score and no block",
			page[1].Rank, page[0].Rank, page[1].BlockID)
	}

	// Production's embeddings hold millions of comment windows of other owners, which make a read
	// of every comment window cost its planner more than a read of one owner's; so does this.
	growOwnWindows(t, database, embedder.Identity())
	set := searchNoKind &^ (1 << searchCommentKind)
	parameters := searchParameters{text: "astrolabe", kinds: set, limit: searchDefaultLimit}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, set.statements().meaningEvery,
		searchScanSettings(searchMeaningScan, searchStatementBound),
		searchMeaningQueryArguments(parameters, queryVector(), embedder.Identity())...)
	// Each read of comment windows is an index scan, or a bitmap index scan under a heap scan, of
	// embeddings_window_owner keyed on the window kind; the read of their vectors is the one whose
	// own filter, or its heap scan's, tests the model (searchOwnWindowLeg), and the read that counts
	// them tests none. A read of comment windows by any other path is named.
	nodes := explaintest.Nodes(t, plan)
	read, through := 0.0, []string{}
	for _, node := range nodes {
		bounds := node.IndexCond + " " + node.Filter + " " + node.RecheckCond
		if !strings.Contains(bounds, "comment_block") {
			continue
		}
		if node.Type == "Bitmap Heap Scan" {
			continue
		}
		through = append(through, node.Index)
		filter := node.Filter
		if node.Type == "Bitmap Index Scan" && node.Parent >= 0 {
			filter = nodes[node.Parent].Filter
		}
		if strings.Contains(filter, "model") {
			read += node.Rows * node.Loops
		}
	}
	if read == 0 || read > searchOwnWindowCommentWindows || slices.ContainsFunc(through, func(index string) bool { return index != "embeddings_window_owner" }) {
		t.Errorf("the statement read %.0f comment windows' vector rows, through %v, want some and at most the budget's %d, through embeddings_window_owner alone:\n%s",
			read, through, searchOwnWindowCommentWindows, explaintest.Outline(t, plan))
	}
}

// TestAKeywordDocumentHitNamesItsNearestWindowsBlock holds a document that holds the query's
// words in two sections, each a window of its own (a heading starts one, itemblocks.Windows), to
// naming the block of its nearest window: the hit's block_id is the south section's paragraph,
// whose window means the query, and not the north section's, whose window means it less, and its
// href ends in that block's `#b-` anchor (searchHref). Both paragraphs hold every word of the
// query, so the block within a window is the paragraph either way (searchPageAndTailSQL), and only
// the window chosen decides which.
func TestAKeywordDocumentHitNamesItsNearestWindowsBlock(t *testing.T) {
	t.Parallel()
	const query = "beacon tide table"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "ANCH", "Harbour duty roster", "Who keeps the harbour watch.")
	document := createProjectDocument(t, handler, "ANCH", "harbour-notes.md",
		"# North\n\nThe beacon tide table for the north harbour.\n\n# South\n\nThe beacon tide table for the south harbour.\n")
	windowOwedOwners(t, deps)
	windows := windowTexts(t, database, "document_block", document.ID)
	if len(windows) != 2 {
		t.Fatalf("the document holds the windows %v, want two, one for each section", windows)
	}
	for _, window := range windows {
		switch {
		case strings.Contains(window, "south harbour"):
			embedder.vectors[window] = angledVector(0.9, 2)
		case strings.Contains(window, "north harbour"):
			embedder.vectors[window] = angledVector(0.5, 3)
		default:
			t.Fatalf("a window of the document holds neither section's paragraph: %q", window)
		}
	}
	processAllPending(t, database, embedder)
	var south string
	if err := database.Pool.QueryRow(context.Background(), `
		select block_id from document_block_texts
		 where artifact_id = $1::uuid and text like '%south harbour%'
		 order by version desc limit 1`, document.ID).Scan(&south); err != nil {
		t.Fatalf("read the block of the south section's paragraph: %v", err)
	}

	response := searchResponse(t, handler, "q="+url.QueryEscape(query))
	var hit *model.SearchResult
	for index, result := range response.Results {
		if result.Kind == "document" && result.ID == document.ID {
			hit = &response.Results[index]
		}
	}
	if hit == nil {
		t.Fatalf("the search misses the document %s: %+v", document.ID, response.Results)
	}
	if named := "none"; hit.BlockID == nil || *hit.BlockID != south {
		if hit.BlockID != nil {
			named = *hit.BlockID
		}
		t.Fatalf("the document's hit names the block %s, want %s, the south section's paragraph, whose window is nearest", named, south)
	}
	if anchor := "#b-" + text.EncodeBlockID(south); !strings.HasSuffix(hit.Href, anchor) {
		t.Fatalf("the document's href is %q, want it to end in %q", hit.Href, anchor)
	}
}
