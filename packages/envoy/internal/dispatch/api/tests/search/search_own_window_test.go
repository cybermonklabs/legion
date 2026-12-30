//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"

	"github.com/jackc/pgx/v5"
)

func ownWindowItemPositions(hits, items []string) []int {
	positions := make([]int, len(items))
	for index, item := range items {
		positions[index] = slices.Index(hits, item)
	}
	return positions
}

func TestAKeywordDocumentAndCommentRankWhereMainRanksThemAboveMessagesNearInMeaning(t *testing.T) {
	t.Parallel()
	const project, query = "TIDES", "beacon tide table"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, project, "Harbour duty roster", "Who keeps the harbour watch.")
	document := testserver.CreateProjectDocument(t, handler, project, "harbour-notes.md",
		"# Harbour notes\n\nThe beacon tide table for the north harbour is out.\n")
	comment := apitest.SearchComment(t, handler, issue.Key, "alice", "The beacon tide table is posted at the quay.")
	const messages = core.SearchDefaultLimitForTest + 5
	for n := range messages {
		id := searchIssueMessage(t, handler, issue.Key, "alice", fmt.Sprintf("Harbour watch log, entry %d.", n))
		apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+id, apitest.AngledVector(0.85, 10+n))
	}
	testserver.WindowOwedOwners(t, deps)
	apitest.EmbedWindowsAs(t, database, embedder, "document_block", document.ID, apitest.AngledVector(0.9, 3))
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, apitest.AngledVector(0.88, 4))
	apitest.ProcessAllPending(t, database, embedder)

	items := []string{"document/" + document.ID, "comment/" + comment}
	response := apitest.SearchResponse(t, handler, "q="+url.QueryEscape(query))
	if response.Degraded != "" {
		t.Fatalf("the search answered degraded %q: its meaning statement did not answer", response.Degraded)
	}
	var hits []string
	for _, result := range response.Results {
		hits = append(hits, result.Kind+"/"+result.ID)
	}
	messageHits := slices.DeleteFunc(slices.Clone(hits), func(hit string) bool { return !strings.HasPrefix(hit, "message/") })
	if len(messageHits) < core.SearchDefaultLimitForTest-3 {
		t.Fatalf("the page %v holds %d messages, want the rest of the page but one, so the messages' meaning decides nothing", hits, len(messageHits))
	}
	if got := ownWindowItemPositions(hits, items); !slices.Equal(slices.Sorted(slices.Values(got)), []int{0, 1}) {
		t.Errorf("the document and the comment stand at %v of the page %v, want the first two places, above every message",
			got, hits)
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
// routes and /api/v2's, with a meaning slot free; with every slot held such a search answers by
// its keyword statement (TestASearchOfCommentsOrDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld).
func TestASearchOfThePresentNamingCommentsOrDocumentsAloneRanksThemByTheirOwnWindows(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"astrolabe": apitest.QueryVector()}}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "OWNW", "Survey kit", "The kit list.")
	first := apitest.SearchComment(t, handler, issue.Key, "alice", "Astrolabe note one.")
	second := apitest.SearchComment(t, handler, issue.Key, "alice", "Astrolabe note two.")
	lower, higher := min(first, second), max(first, second)
	older := testserver.CreateProjectDocument(t, handler, "OWNW", "notes-one.md", "# Notes\n\nAstrolabe sighting one.\n")
	newer := testserver.CreateProjectDocument(t, handler, "OWNW", "notes-two.md", "# Notes\n\nAstrolabe sighting two.\n")
	testserver.WindowOwedOwners(t, deps)
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+higher, apitest.AngledVector(0.9, 2))
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+lower, apitest.AngledVector(0.1, 3))
	apitest.EmbedWindowsAs(t, database, embedder, "document_block", older.ID, apitest.AngledVector(0.9, 4))
	apitest.EmbedWindowsAs(t, database, embedder, "document_block", newer.ID, apitest.AngledVector(0.1, 5))
	apitest.ProcessAllPending(t, database, embedder)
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
			api.ServerDetachedForTest(served).Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", answer.record)
			if record.Shape != core.SearchShapeMeaningEveryForTest || !slices.Contains(searchStepNames(record.Steps), core.SearchStepEmbedForTest) {
				t.Errorf("%s ran the shape %q with the steps %v, want %q with an embedding step",
					row.target, record.Shape, searchStepNames(record.Steps), core.SearchShapeMeaningEveryForTest)
			}
		})
	}
	documents := apitest.SearchResponseOn(t, handler, "/api/v1/search", "q=astrolabe&kind=document")
	for _, result := range documents.Results {
		if named := result.BlockID != nil; named != (result.ID == older.ID) {
			t.Errorf("the document %s names a block: %t, want a block for %s alone, whose window means the query", result.ID, named, older.ID)
		}
	}
}

// The second comment's near vector would otherwise place it above the first.
func TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"astrolabe": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "OWNB", "Survey kit", "The kit list.")
	apitest.SearchComment(t, handler, issue.Key, "alice", "Astrolabe note one.")
	apitest.SearchComment(t, handler, issue.Key, "alice", "Astrolabe note two.")
	apitest.DrainSearchItems(t, context.Background(), database)
	order := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
	if len(order) != 2 || order[0].BlockID != nil || order[1].BlockID != nil {
		t.Fatalf("before any window is embedded the page is %+v, want the two comments by their keyword places alone", order)
	}
	first, second := order[0].ID, order[1].ID
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+second, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, database, embedder)
	ctx := context.Background()
	if written, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select 'comment_block', 'comment/' || $1 || '#s' || n, 'A window of no text', md5(n::text), md5(n::text), $2, array['s' || n]
		from generate_series(1, $3::int) n
	`, first, embedder.Identity(), core.SearchOwnWindowCommentWindowsForTest-1); err != nil || written.RowsAffected() != core.SearchOwnWindowCommentWindowsForTest-1 {
		t.Fatalf("give the first comment %d more windows: %v", core.SearchOwnWindowCommentWindowsForTest-1, err)
	}
	var windows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = $1`,
		"comment/"+first).Scan(&windows); err != nil || windows != core.SearchOwnWindowCommentWindowsForTest {
		t.Fatalf("the first comment holds %d windows (%v), want the budget's %d", windows, err, core.SearchOwnWindowCommentWindowsForTest)
	}

	page := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
	if len(page) != 2 || page[0].ID != first || page[1].ID != second {
		t.Fatalf("the page is %+v, want the comment %s and then %s: the second's window does not fit in the budget", page, first, second)
	}
	if keywordOnly := 1.0 / float64(core.SearchFusionKForTest+2); math.Abs(page[1].Rank-keywordOnly) > 1e-12 || page[1].BlockID != nil {
		t.Errorf("the second comment scores %v and names the block %v, want its keyword place's score alone, %v, and no block",
			page[1].Rank, page[1].BlockID, keywordOnly)
	}
}

func TestACommentPastTheOwnWindowBudgetLeavesThePageInKeywordOrderWithNoBlock(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"astrolabe": apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "CNTW", "Survey kit", "The kit list.")
	bodies := []string{"Astrolabe astrolabe astrolabe note.", "Astrolabe astrolabe note two.", "Astrolabe note three."}
	var comments []string
	for _, body := range bodies {
		comments = append(comments, apitest.SearchComment(t, handler, issue.Key, "alice", body))
	}
	testserver.WindowOwedOwners(t, deps)
	for index, comment := range comments {
		apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, apitest.AngledVector(0.9, 2+index))
	}
	apitest.ProcessAllPending(t, database, embedder)
	apitest.SeedExec(t, database, "give the first comment 5,000 windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select 'comment_block', 'comment/' || $1 || '#extra' || n, 'A window of no text', md5(n::text), md5(n::text), $2, array['extra' || n]
		from generate_series(1, 5000) n`, comments[0], embedder.Identity())

	page := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
	var order []string
	for _, result := range page {
		order = append(order, result.ID)
		if result.BlockID != nil {
			t.Errorf("the comment %s names the block %s, want none: the first comment does not fit, and ends the term", result.ID, *result.BlockID)
		}
	}
	if !slices.Equal(order, comments) {
		t.Fatalf("the page answers %v, want the comments in keyword order %v", order, comments)
	}
}

// TestPagesOfOneQueryWalkOneOrderOfOwnWindowHits holds the pages of one query over an unchanged
// corpus to one order: which keyword candidates take the meaning of their own windows depends on
// the corpus and the query alone, not on offset or limit (searchOwnWindowLegs), so one page of 30
// comments, thirty pages of one and three pages of ten answer the same comments in the same order,
// each once. Twenty comments hold the query's word three times and have windows below the meaning
// floor (searchMeaningFloor), so they take no meaning place; ten hold it once and have windows that
// mean it much, so the own-window term gives each of the ten a meaning place beside its keyword
// place, which fuses above the first keyword place alone, and puts the ten first, above the twenty
// the keyword rank alone puts first. The control is the term read only for each kind's first
// offset + limit candidates, under which the first page of one answers one of the twenty.
func TestPagesOfOneQueryWalkOneOrderOfOwnWindowHits(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"quokka": apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "PAGES", "Survey kit", "The kit list.")
	weak, strong := map[string]bool{}, map[string]bool{}
	for n := range 20 {
		weak[apitest.SearchComment(t, handler, issue.Key, "alice", fmt.Sprintf("Quokka quokka quokka note %d.", n))] = true
	}
	for n := range 10 {
		strong[apitest.SearchComment(t, handler, issue.Key, "alice", fmt.Sprintf("A quokka sighting, entry %d.", n))] = true
	}
	testserver.WindowOwedOwners(t, deps)
	axis := 2
	for comment := range weak {
		apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, apitest.AngledVector(0.1, axis))
		axis++
	}
	for comment := range strong {
		apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, apitest.AngledVector(0.9, axis))
		axis++
	}
	apitest.ProcessAllPending(t, database, embedder)

	pages := func(limit int) []string {
		var walked []string
		for offset := 0; offset < 30; offset += limit {
			for _, result := range apitest.SearchResponseOn(t, handler, "/api/v1/search/results",
				fmt.Sprintf("q=quokka&limit=%d&offset=%d", limit, offset)).Results {
				walked = append(walked, result.ID)
			}
		}
		return walked
	}
	whole := pages(30)
	if len(whole) != 30 {
		t.Fatalf("one page of 30 answers %d comments, want 30", len(whole))
	}
	for _, id := range whole[:10] {
		if !strong[id] {
			t.Fatalf("one page of 30 answers %v, want the ten comments whose windows mean the query first", whole)
		}
	}
	for _, limit := range []int{1, 10} {
		if walked := pages(limit); !slices.Equal(walked, whole) {
			t.Errorf("pages of %d answer %v, want the one page's order %v", limit, walked, whole)
		}
	}
}

// TestAWindowCoveringABlockTheReaderMayNotSeeGivesThemNoMeaning holds the own-window term to the
// blocks the reader may see (searchOwnWindowLegs): in the private-node fixture (seedPrivateNode),
// a public document's nearest window is made to cover only the block its author keeps to herself.
// For the second person, who may not see that block, the document ranks as it does with that
// window's vector removed, and names no block of it; for the author it ranks higher with the
// window than without it, so the window does give the term to a reader who may read it. The
// control is the predicate removed, under which the second person's rank falls when the vector
// goes.
func TestAWindowCoveringABlockTheReaderMayNotSeeGivesThemNoMeaning(t *testing.T) {
	t.Parallel()
	fixture := testserver.SeedPrivateNode(t, true)
	apitest.SeedExec(t, fixture.Database, "make the private block's window cover it alone", `update embeddings set covers = array[$2::text]
		where kind = 'document_block' and split_part(id, '#', 1) = $1 and $2 = any(covers)`, fixture.SpecID, apitest.PrivateBlockID)
	reader, author := privateDocumentHit(t, fixture, "bob"), privateDocumentHit(t, fixture, "alice")
	apitest.SeedExec(t, fixture.Database, "remove the private block's window's vector", `update embeddings set embedding = null
		where kind = 'document_block' and split_part(id, '#', 1) = $1 and $2 = any(covers)`, fixture.SpecID, apitest.PrivateBlockID)
	readerWithout, authorWithout := privateDocumentHit(t, fixture, "bob"), privateDocumentHit(t, fixture, "alice")
	if author.Rank <= authorWithout.Rank {
		t.Fatalf("the author's document ranks %v with the private block's window and %v without it, want higher with it: the window gives no term at all",
			author.Rank, authorWithout.Rank)
	}
	if reader.Rank != readerWithout.Rank {
		t.Errorf("the second person's document ranks %v with the private block's window and %v without it, want the same: a block they may not see gave them meaning",
			reader.Rank, readerWithout.Rank)
	}
	if reader.BlockID != nil && *reader.BlockID == apitest.PrivateBlockID {
		t.Errorf("the second person's hit names the private block")
	}
}

func privateDocumentHit(t *testing.T, fixture apitest.PrivateNodeFixture, who string) displaymodel.SearchResult {
	t.Helper()
	target := "/api/v1/search/results?kind=document&q=" + url.QueryEscape(apitest.PrivateNodePhrase)
	response := apitest.DispatchRequest(t, fixture.Handler, http.MethodGet, target, nil, who)
	if response.Code != http.StatusOK {
		t.Fatalf("%s's search answered %d %s", who, response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != "" {
		t.Fatalf("%s's search answered degraded %q", who, answer.Degraded)
	}
	for _, result := range answer.Results {
		if result.ID == fixture.SpecID {
			return result
		}
	}
	t.Fatalf("%s's search misses the document %s: %+v", who, fixture.SpecID, answer.Results)
	return displaymodel.SearchResult{}
}

// TestWindowsTheReaderMayNotSeeSpendNoneOfTheirBudget holds the own-window budget to the windows
// the reader may see (searchOwnWindowLeg's walk): in the private-node fixture, the public document
// gets one more window, over its first block alone and near the query, and as many windows over
// the block its author keeps to herself as the document budget (searchOwnWindowDocumentWindows),
// so all its windows pass the budget and its visible ones do not. For the second person the
// document ranks and names its block exactly as it does with those hidden windows removed, so a
// hidden block's size changes nothing that reader's search answers. For the author, who may see
// them, the windows pass the budget and the document loses its term, and gets it back without
// them, so the fixture does reach the budget. The control is the count reading every window, under
// which the second person's rank falls with the hidden windows there.
func TestWindowsTheReaderMayNotSeeSpendNoneOfTheirBudget(t *testing.T) {
	t.Parallel()
	fixture := testserver.SeedPrivateNode(t, true)
	apitest.SeedExec(t, fixture.Database, "a window over the first block alone, near the query", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers, embedding)
		select kind, $1 || '#visible', 'The first passage.', md5('visible'), md5('visible'), model, array['first'], embedding
		from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 and embedding is not null
		limit 1`, fixture.SpecID)
	apitest.SeedExec(t, fixture.Database, "the budget's windows over the private block", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select 'document_block', $1 || '#hidden' || n, 'A window of the private block', md5('hidden' || n), md5('hidden' || n),
		       (select model from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 limit 1), array[$2::text]
		from generate_series(1, $3::int) n`, fixture.SpecID, apitest.PrivateBlockID, core.SearchOwnWindowDocumentWindowsForTest)
	reader, author := privateDocumentHit(t, fixture, "bob"), privateDocumentHit(t, fixture, "alice")
	apitest.SeedExec(t, fixture.Database, "remove the hidden windows", `delete from embeddings
		where kind = 'document_block' and split_part(id, '#', 1) = $1 and split_part(id, '#', 2) like 'hidden%'`, fixture.SpecID)
	readerWithout, authorWithout := privateDocumentHit(t, fixture, "bob"), privateDocumentHit(t, fixture, "alice")
	if author.Rank >= authorWithout.Rank {
		t.Fatalf("the author's document ranks %v with the hidden windows and %v without them, want lower with them: the windows do not reach the budget",
			author.Rank, authorWithout.Rank)
	}
	if reader.Rank != readerWithout.Rank || core.DerefForTest(reader.BlockID) != core.DerefForTest(readerWithout.BlockID) || core.DerefForTest(reader.BlockID) != "first" {
		t.Errorf("the second person's document ranks %v and names the block %q with the hidden windows, and %v and %q without them, want the same, the first block: windows they may not see spent the budget",
			reader.Rank, core.DerefForTest(reader.BlockID), readerWithout.Rank, core.DerefForTest(readerWithout.BlockID))
	}
}

// TestAKeywordDocumentHitNamesItsNearestWindowsBlock holds a document that holds the query's
// words in two sections, each a window of its own (a heading starts one, itemblocks.Windows), to
// naming the block of its nearest window: the hit's block_id is the south section's paragraph,
// whose window means the query, and not the north section's, whose window means it less, and its
// href ends in that block's `#b-` anchor (searchHref). Both paragraphs hold every word of the
// query, so the block within a window is the paragraph either way (searchPageAndTailReading), and only
// the window chosen decides which.
func TestAKeywordDocumentHitNamesItsNearestWindowsBlock(t *testing.T) {
	t.Parallel()
	const query = "beacon tide table"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	apitest.CreateInteractionIssue(t, handler, "ANCH", "Harbour duty roster", "Who keeps the harbour watch.")
	document := testserver.CreateProjectDocument(t, handler, "ANCH", "harbour-notes.md",
		"# North\n\nThe beacon tide table for the north harbour.\n\n# South\n\nThe beacon tide table for the south harbour.\n")
	testserver.WindowOwedOwners(t, deps)
	windows := apitest.WindowTexts(t, database, "document_block", document.ID)
	if len(windows) != 2 {
		t.Fatalf("the document holds the windows %v, want two, one for each section", windows)
	}
	for _, window := range windows {
		switch {
		case strings.Contains(window, "south harbour"):
			embedder.Vectors[window] = apitest.AngledVector(0.9, 2)
		case strings.Contains(window, "north harbour"):
			embedder.Vectors[window] = apitest.AngledVector(0.5, 3)
		default:
			t.Fatalf("a window of the document holds neither section's paragraph: %q", window)
		}
	}
	apitest.ProcessAllPending(t, database, embedder)
	var south string
	if err := database.Pool.QueryRow(context.Background(), `
		select block_id from document_block_texts
		 where artifact_id = $1::uuid and text like '%south harbour%'
		 order by version desc limit 1`, document.ID).Scan(&south); err != nil {
		t.Fatalf("read the block of the south section's paragraph: %v", err)
	}

	response := apitest.SearchResponse(t, handler, "q="+url.QueryEscape(query))
	var hit *displaymodel.SearchResult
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

type ownWindowPages struct {
	mu   sync.Mutex
	sent []explaintest.Statement
}

func (p *ownWindowPages) record(sql string, args []any) {
	if !strings.Contains(sql, "own_window_") {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, explaintest.Statement{SQL: sql, Args: slices.Clone(args)})
}

func (p *ownWindowPages) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.record(data.SQL, data.Args)
	return ctx
}

func (p *ownWindowPages) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *ownWindowPages) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *ownWindowPages) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.record(data.SQL, data.Args)
}

func (p *ownWindowPages) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (p *ownWindowPages) take() []explaintest.Statement {
	p.mu.Lock()
	defer p.mu.Unlock()
	sent := p.sent
	p.sent = nil
	return sent
}

// TestTheOwnWindowLegsPlanNoPartitionOfAProjectTheReaderMayNotRead holds the own-window legs to
// what they may read for a candidate that the list by meaning holds, in the plan PostgreSQL makes
// for the page statement under the meaning scan's settings, as the search runs it: no partition of
// meaning_vectors, of any project, and the candidate's windows only to count them against the
// limit, never by their vectors. OWNR, which bob may read, and OWNH, private to alice, each hold a
// comment that holds "varnish" and a document that holds "almanac", their windows embedded and
// copied into their project's partition of meaning_vectors, each slice small enough that the arms
// read it exactly (store.MeaningReachExact). bob's search of comments for "varnish" and of
// documents for "almanac" each answer OWNR's item alone, which the arm ranks.
func TestTheOwnWindowLegsPlanNoPartitionOfAProjectTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	const readable, hidden = "OWNR", "OWNH"
	pages := &ownWindowPages{}
	w := newVectorArmWorldWith(t, readable, testserver.TestServerOptions{Tracer: pages})
	ctx := context.Background()
	w.embedder.Vectors["varnish"], w.embedder.Vectors["almanac"] = apitest.QueryVector(), apitest.QueryVector()
	other := apitest.CreateInteractionIssue(t, w.handler, hidden, "Rig the cutter", "Its plan.").Key
	hiddenComment := apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+other+"/comments",
		map[string]any{"body": "The mast needs fresh varnish."}, "alice")).ID
	hiddenDocument := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+other, "log.md", "# Log\n\nThe almanac names the moons.\n").ID
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	w.embedPost(t, "comment", hiddenComment, apitest.AngledVector(0.95, 5))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "document_block", hiddenDocument, apitest.AngledVector(0.95, 6))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	testserver.MakeProjectPrivate(t, w.database, (*api.ServerDepsForTest(w.served)), hidden)
	testserver.SeedMember(t, w.database, (*api.ServerDepsForTest(w.served)), "bob", "full", "")
	graphs(t, w.database)
	var copied int
	if err := w.database.Pool.QueryRow(ctx, `select count(distinct owner_id) from meaning_vectors where project_key = $1 and owner_id = any($2)`,
		hidden, []string{hiddenComment, hiddenDocument}).Scan(&copied); err != nil || copied != 2 {
		t.Fatalf("%s's partition holds copies of %d of its comment and document (error %v), want both", hidden, copied, err)
	}
	for _, row := range []struct{ kind, word, item string }{
		{"comment", "varnish", w.comment},
		{"document", "almanac", w.document},
	} {
		pages.take()
		target := "/api/v1/search/results?" + url.Values{"q": {row.word}, "kind": {row.kind}}.Encode()
		response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "bob")
		if response.Code != http.StatusOK {
			t.Fatalf("bob's GET %s answered %d %s", target, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		var hits []string
		for _, result := range answer.Results {
			hits = append(hits, result.ID)
		}
		if answer.Degraded != "" || !slices.Equal(hits, []string{row.item}) {
			t.Fatalf("bob's GET %s answered %v marked %q, want %s's %s %s alone, not degraded", target, hits, answer.Degraded, readable, row.kind, row.item)
		}
		marker := "own_window_" + row.kind + "_fit as ("
		var page []explaintest.Statement
		for _, statement := range pages.take() {
			if strings.Contains(statement.SQL, marker) {
				page = append(page, statement)
			}
		}
		if len(page) != 1 {
			t.Fatalf("bob's GET %s sent %d statements holding %q, want one page statement", target, len(page), marker)
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, w.database.Pool, page[0].SQL, core.SearchScanSettingsForTest(*core.SearchMeaningScanForTest, core.SearchStatementBoundForAPI), page[0].Args...)
		counts, comparisons := 0, 0
		for _, node := range explaintest.Nodes(t, plan) {
			if strings.HasPrefix(node.Relation, "meaning_vectors") || strings.HasPrefix(node.Index, "meaning_vectors") {
				t.Errorf("the plan of bob's %s page statement reads a partition of meaning_vectors: %s, cond %s", row.kind, node, node.IndexCond)
			}
			if node.Relation != "embeddings" {
				continue
			}
			if strings.HasPrefix(node.Alias, "c") {
				counts++
				continue
			}
			comparisons++
			if node.Loops != 0 {
				t.Errorf("bob's %s page statement ran %s, want no window of %s compared, which the arm ranks", row.kind, node, row.item)
			}
		}
		if counts == 0 || comparisons == 0 {
			t.Errorf("the plan of bob's %s page statement holds %d scans that count windows and %d that compare them, so it shows nothing about the own-window legs:\n%s",
				row.kind, counts, comparisons, explaintest.Outline(t, plan))
		}
	}
}

const oneListProject = "OWNL"

type oneListItem struct {
	key        string
	similarity int
}

type oneListKind struct {
	name, windowKind, ownerPrefix string
	windows, nearest              int
}

var oneListKinds = []oneListKind{
	{"comment", "comment_block", "comment/", core.SearchOwnWindowCommentWindowsForTest, 950},
	{"document", "document_block", "", core.SearchOwnWindowDocumentWindowsForTest, 949},
}

type oneListWorld struct {
	*vectorArmWorld
	host   string
	rows   int
	listed []oneListItem
}

func (w *oneListWorld) marker(similarity int) string {
	w.rows++
	return filteredMarker(w.rows, similarity)
}

func (w *oneListWorld) write(t *testing.T, kind oneListKind, text string, similarity int) oneListItem {
	t.Helper()
	marker := w.marker(similarity)
	id := ""
	if kind.name == "comment" {
		id = apitest.SearchComment(t, w.handler, w.host, "alice", text+" "+marker+".")
	} else {
		id = testserver.CreateProjectDocument(t, w.handler, w.project, "note-"+marker+".md", text+" "+marker+".\n").ID
	}
	return oneListItem{kind.name + "/" + id, similarity}
}

func (w *oneListWorld) fillWindows(t *testing.T, kind oneListKind, item oneListItem) {
	t.Helper()
	owner := kind.ownerPrefix + strings.TrimPrefix(item.key, kind.name+"/")
	apitest.SeedExec(t, w.database, "fill the window limit with "+item.key, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select $1, $2 || '#s' || n, 'A window of no text', md5(n::text), md5(n::text), $3, array['s' || n]
		  from generate_series(1, $4::int) n`, kind.windowKind, owner, w.embedder.Identity(), kind.windows-1)
	var windows int
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from embeddings where kind = $1 and split_part(id, '#', 1) = $2`,
		kind.windowKind, owner).Scan(&windows); err != nil || windows != kind.windows {
		t.Fatalf("%s holds %d windows (%v), want the limit's %d", item.key, windows, err, kind.windows)
	}
}

func (w *oneListWorld) hits(t *testing.T, query string) map[string]displaymodel.SearchResult {
	t.Helper()
	const limit = 50
	hits := map[string]displaymodel.SearchResult{}
	for offset := 0; ; offset += limit {
		page := apitest.SearchResponseOn(t, w.handler, "/api/v1/search/results", url.Values{"q": {query}, "project": {w.project},
			"limit": {fmt.Sprint(limit)}, "offset": {fmt.Sprint(offset)}}.Encode())
		if page.Degraded != "" {
			t.Fatalf("the search for %q answered degraded %q", query, page.Degraded)
		}
		for _, result := range page.Results {
			key := result.Kind + "/" + result.ID
			if _, twice := hits[key]; twice {
				t.Errorf("the search for %q answers %s twice", query, key)
			}
			hits[key] = result
		}
		if len(page.Results) < limit {
			return hits
		}
	}
}

func (w *oneListWorld) ranks(keyword, found []oneListItem) map[string]float64 {
	meaning := slices.SortedFunc(slices.Values(slices.Concat(w.listed, found)), func(a, b oneListItem) int {
		return cmp.Compare(b.similarity, a.similarity)
	})
	ranks := map[string]float64{}
	for _, list := range [][]oneListItem{keyword, meaning} {
		for at, item := range list {
			ranks[item.key] += 1 / float64(core.SearchFusionKForTest+at+1)
		}
	}
	return ranks
}

// TestAnItemThatWordsFindTakesItsPlaceInTheOneListByMeaning holds the answer of a search to the sum
// over two lists: the places by keyword, and the places in one list by meaning over all kinds. That
// list holds the best contracts.SearchKindDepth of each kind. A comment or document that words find
// and that is not in it goes in by the similarity of its nearest window, and each item below moves
// down one place. The items of a kind that words find spend the kind's limit of windows in keyword
// order, each with all its windows. Each kind has two more near items than its depth, and a word of
// its own for each case:
//   - "beyond the list": the item is farther than each near one.
//   - "in the list": the first item is a near one. It has one row by meaning, and the second item
//     goes in.
//   - "in the list with a full limit": the first item is a near one, and its windows fill the limit,
//     so the second item gets no place by meaning and names no block.
//   - "past the limit": the same with a first item that is not in the list and goes in.
//   - "below the floor": the same with a first item too far from the query for any place by meaning.
func TestAnItemThatWordsFindTakesItsPlaceInTheOneListByMeaning(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: filteredEmbedder{}, MeaningVectorArms: true})
	w := &oneListWorld{vectorArmWorld: &vectorArmWorld{project: oneListProject,
		searchAtCutWorld: &searchAtCutWorld{handler: handler, database: database, served: served, embedder: &apitest.FakeEmbedder{}}}}
	w.host = apitest.CreateInteractionIssue(t, handler, oneListProject, "Keep the ledger", "").Key
	issue := apitest.CreateSearchIssue(t, handler, oneListProject, "Rig the cutter "+w.marker(700), "")
	message := searchIssueMessage(t, handler, w.host, "alice", "A log entry "+w.marker(500)+".")
	w.listed = []oneListItem{{"issue/" + issue, 700}, {"message/" + message, 500}}

	items := map[string][]oneListItem{}
	for _, kind := range oneListKinds {
		first := func(word string) string { return strings.Repeat(kind.name+word+" ", 3) }
		near := map[int]string{contracts.SearchKindDepth / 2: "listed", contracts.SearchKindDepth/2 + 1: "full"}
		for n := range contracts.SearchKindDepth + 2 {
			text, word := "A near note", near[n]
			if word != "" {
				text = first(word)
			}
			item := w.write(t, kind, text, kind.nearest-2*n)
			if word != "" {
				items[kind.name+word] = []oneListItem{item}
			}
			if n < contracts.SearchKindDepth {
				w.listed = append(w.listed, item)
			}
		}
		for _, far := range []struct {
			word       string
			similarity int
		}{{"beyond", 600}, {"past", 560}, {"floor", 200}} {
			items[kind.name+far.word] = []oneListItem{w.write(t, kind, first(far.word), far.similarity)}
		}
		for n, word := range []string{"listed", "full", "past", "floor"} {
			items[kind.name+word] = append(items[kind.name+word], w.write(t, kind, "A far note of "+kind.name+word, 620+n))
		}
	}
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, filteredEmbedder{})
	for _, kind := range oneListKinds {
		for _, word := range []string{"full", "past", "floor"} {
			w.fillWindows(t, kind, items[kind.name+word][0])
		}
	}
	apitest.DrainSearchItems(t, t.Context(), database)
	buildWalkTwinGraphs(t, database, oneListProject)

	for _, kind := range oneListKinds {
		for _, row := range []struct {
			name, word                        string
			listed, firstGoesIn, secondGoesIn bool
		}{
			{name: "beyond the list", word: "beyond", firstGoesIn: true},
			{name: "in the list", word: "listed", listed: true, secondGoesIn: true},
			{name: "in the list with a full limit", word: "full", listed: true},
			{name: "past the limit", word: "past", firstGoesIn: true},
			{name: "below the floor", word: "floor"},
		} {
			t.Run(kind.name+" "+row.name, func(t *testing.T) {
				t.Parallel()
				query := kind.name + row.word
				var keyword, listed, found, unplaced []oneListItem
				for at, item := range items[query] {
					keyword = append(keyword, item)
					switch {
					case at == 0 && row.listed:
						listed = append(listed, item)
					case at == 0 && row.firstGoesIn, at == 1 && row.secondGoesIn:
						found = append(found, item)
					default:
						unplaced = append(unplaced, item)
					}
				}
				hits, want := w.hits(t, query), w.ranks(keyword, found)
				for _, key := range slices.Sorted(maps.Keys(hits)) {
					if _, wanted := want[key]; !wanted {
						t.Errorf("the search answers %s, want it in neither list", key)
					}
				}
				wrong := 0
				for _, item := range slices.Concat(keyword, w.listed) {
					hit, answered := hits[item.key]
					if answered && math.Abs(hit.Rank-want[item.key]) <= 1e-12 {
						continue
					}
					if wrong++; wrong <= 5 {
						t.Errorf("%s, of similarity %d, is answered %t with the rank %v, want %v", item.key, item.similarity, answered, hit.Rank, want[item.key])
					}
				}
				if wrong > 5 {
					t.Errorf("%d items in all hold another rank than their places give", wrong)
				}
				for _, item := range slices.Concat(listed, found) {
					if hits[item.key].BlockID == nil {
						t.Errorf("%s names no block, want the block of its nearest window", item.key)
					}
				}
				for _, item := range unplaced {
					if block := hits[item.key].BlockID; block != nil {
						t.Errorf("%s names the block %s, want none: it has no place by meaning", item.key, *block)
					}
				}
				keys := func(items []oneListItem) []string {
					var keys []string
					for _, item := range items {
						keys = append(keys, item.key)
					}
					return slices.Sorted(slices.Values(keys))
				}
				wantMeaning, wantOwn := keys(slices.Concat(listed, found)), keys(found)
				if meaning, own := w.ownWindowMeaningRows(t, query, w.project, keys(keyword)); !slices.Equal(meaning, wantMeaning) || !slices.Equal(own, wantOwn) {
					t.Errorf("the rows by meaning of what %q finds are %v, %v of them from their own windows, want one each of %v, %v from their own windows",
						query, meaning, own, wantMeaning, wantOwn)
				}
			})
		}
	}
}
