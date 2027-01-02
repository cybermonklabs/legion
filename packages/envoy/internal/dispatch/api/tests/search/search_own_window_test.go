//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	const messages = searchkit.SearchDefaultLimit + 5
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
	if len(messageHits) < searchkit.SearchDefaultLimit-3 {
		t.Fatalf("the page %v holds %d messages, want the rest of the page but one, so the messages' meaning decides nothing", hits, len(messageHits))
	}
	if got := ownWindowItemPositions(hits, items); !slices.Equal(slices.Sorted(slices.Values(got)), []int{0, 1}) {
		t.Errorf("the document and the comment stand at %v of the page %v, want the first two places, above every message",
			got, hits)
	}
}

// TestASearchOfThePresentNamingCommentsOrDocumentsAloneRanksThemByTheirOwnWindows holds a search
// of the present whose kinds are comments, documents or both to the meaning statement, which ranks
// each comment and document its keyword arm keeps with the meaning of its own windows: the comment
// and document vector arms (meaningVectorFormArms) find the windows they can, and the own-window
// legs (searchOwnWindowLegs) those they cannot, here the same windows once their text changed after
// they were embedded (hideOwnWindowsFromTheVectorArms). Either way, of two comments the word matches
// alike, the one whose window means the query leads, though the other leads by keywords alone (same
// rank, same updated_at, and the lower id); of two documents the word matches alike, the older one,
// whose window means the query, leads, though the newer leads by keywords alone; and the document
// leading names a block. Each search's record names the meaning-every shape of the vector arms
// (+vectors) and an embedding step. That holds through /api/v1's two routes and /api/v2's, with a
// meaning slot free; with every slot held such a search answers by its keyword statement
// (TestASearchOfCommentsOrDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld).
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
	for _, finder := range []string{"the vector arms", "the own-window legs"} {
		if finder == "the own-window legs" {
			hideOwnWindowsFromTheVectorArms(t, database, "comment/"+first, "comment/"+second, older.ID, newer.ID)
		}
		t.Run(finder, func(t *testing.T) {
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
					want := searchkit.SearchShapeMeaningEveryForTest + searchkit.SearchShapeVectorsForTest
					if record.Shape != want || !slices.Contains(searchStepNames(record.Steps), searchkit.SearchStepEmbedForTest) {
						t.Errorf("%s ran the shape %q with the steps %v, want %q with an embedding step",
							row.target, record.Shape, searchStepNames(record.Steps), want)
					}
				})
			}
			documents := apitest.SearchResponseOn(t, handler, "/api/v1/search", "q=astrolabe&kind=document")
			for _, result := range documents.Results {
				if named := result.BlockID != nil; named != (result.ID == older.ID) {
					t.Errorf("the document %s names a block: %t, want a block for %s alone, whose window means the query", result.ID, named, older.ID)
				}
			}
		})
	}
}

func hideOwnWindowsFromTheVectorArms(t *testing.T, database *store.Store, owners ...string) {
	t.Helper()
	apitest.SeedExec(t, database, "change the windows' text after they were embedded, so the vector arms cannot find them",
		`update embeddings set content_hash = content_hash || '-edited'
		  where kind in ('comment_block', 'document_block') and split_part(id, '#', 1) = any($1::text[])`, owners)
}

// TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore holds a keyword hit the vector arm cannot
// find, whose own windows the own-window leg ranks (searchOwnWindowLegs), to its keyword score
// alone once the windows of the hits above it fill the comment budget
// (SearchOwnWindowCommentWindows). The control is the same page before the first comment takes
// its extra windows, where the second comment's near window places it above the first.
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
	hideOwnWindowsFromTheVectorArms(t, database, "comment/"+first, "comment/"+second)
	if control := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results; len(control) != 2 || control[0].ID != second || control[0].BlockID == nil {
		t.Fatalf("control: within the budget the page is %+v, want the comment %s first, naming its own window's block", control, second)
	}
	ctx := context.Background()
	if written, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select 'comment_block', 'comment/' || $1 || '#s' || n, 'A window of no text', md5(n::text), md5(n::text), $2, array['s' || n]
		from generate_series(1, $3::int) n
	`, first, embedder.Identity(), searchkit.SearchOwnWindowCommentWindows-1); err != nil || written.RowsAffected() != searchkit.SearchOwnWindowCommentWindows-1 {
		t.Fatalf("give the first comment %d more windows: %v", searchkit.SearchOwnWindowCommentWindows-1, err)
	}
	var windows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = $1`,
		"comment/"+first).Scan(&windows); err != nil || windows != searchkit.SearchOwnWindowCommentWindows {
		t.Fatalf("the first comment holds %d windows (%v), want the budget's %d", windows, err, searchkit.SearchOwnWindowCommentWindows)
	}

	page := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
	if len(page) != 2 || page[0].ID != first || page[1].ID != second {
		t.Fatalf("the page is %+v, want the comment %s and then %s: the second's window does not fit in the budget", page, first, second)
	}
	if keywordOnly := 1.0 / float64(searchkit.SearchFusionKForTest+2); math.Abs(page[1].Rank-keywordOnly) > 1e-12 || page[1].BlockID != nil {
		t.Errorf("the second comment scores %v and names the block %v, want its keyword place's score alone, %v, and no block",
			page[1].Rank, page[1].BlockID, keywordOnly)
	}
}

// TestACommentPastTheOwnWindowBudgetLeavesThePageInKeywordOrderWithNoBlock holds the own-window
// leg's walk (searchOwnWindowLegs) to ending at the first keyword hit whose windows pass the comment
// budget: three comments the vector arm cannot find each hold a window near the query, and the
// first, which leads by keywords, holds 5,000 more, so none takes a meaning place. The control is
// the same page before those 5,000, where each comment names its own window's block.
func TestACommentPastTheOwnWindowBudgetLeavesThePageInKeywordOrderWithNoBlock(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"astrolabe": apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "CNTW", "Survey kit", "The kit list.")
	bodies := []string{"Astrolabe astrolabe astrolabe note.", "Astrolabe astrolabe note two.", "Astrolabe note three."}
	var comments, owners []string
	for _, body := range bodies {
		comments = append(comments, apitest.SearchComment(t, handler, issue.Key, "alice", body))
	}
	testserver.WindowOwedOwners(t, deps)
	for index, comment := range comments {
		apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, apitest.AngledVector(0.9, 2+index))
		owners = append(owners, "comment/"+comment)
	}
	apitest.ProcessAllPending(t, database, embedder)
	hideOwnWindowsFromTheVectorArms(t, database, owners...)
	control := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
	if len(control) != len(comments) {
		t.Fatalf("control: before the first comment's extra windows the page is %+v, want the %d comments", control, len(comments))
	}
	for _, result := range control {
		if result.BlockID == nil {
			t.Fatalf("control: before the first comment's extra windows the comment %s names no block, want its own window's", result.ID)
		}
	}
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
// the corpus and the query alone, not on offset or limit (searchOwnWindowLegs), so one page of 25
// comments, the first five pages of one and five pages of five answer the same comments in the same
// order. Twenty comments hold the query's word three times and have windows below the meaning
// floor (searchMeaningFloor), so they take no meaning place; five hold it once and have windows that
// mean it much, so the own-window term gives each of the five a meaning place beside its keyword
// place, which fuses above the first keyword place alone, and puts the five first, above the twenty
// the keyword rank alone puts first. Twenty is a page's default limit, so a term that reads only
// that many keyword candidates reaches none of the five. The control is the term read only for each
// kind's first offset + limit candidates, under which the first page of one answers one of the twenty.
func TestPagesOfOneQueryWalkOneOrderOfOwnWindowHits(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"quokka": apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "PAGES", "Survey kit", "The kit list.")
	weak, strong := map[string]bool{}, map[string]bool{}
	for n := range 20 {
		weak[apitest.SearchComment(t, handler, issue.Key, "alice", fmt.Sprintf("Quokka quokka quokka note %d.", n))] = true
	}
	for n := range 5 {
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

	pages := func(limit, until int) []string {
		var walked []string
		for offset := 0; offset < until; offset += limit {
			for _, result := range apitest.SearchResponseOn(t, handler, "/api/v1/search/results",
				fmt.Sprintf("q=quokka&limit=%d&offset=%d", limit, offset)).Results {
				walked = append(walked, result.ID)
			}
		}
		return walked
	}
	whole := pages(25, 25)
	if len(whole) != 25 {
		t.Fatalf("one page of 25 answers %d comments, want 25", len(whole))
	}
	for _, id := range whole[:5] {
		if !strong[id] {
			t.Fatalf("one page of 25 answers %v, want the five comments whose windows mean the query first", whole)
		}
	}
	if walked := pages(1, 5); !slices.Equal(walked, whole[:5]) {
		t.Errorf("the first five pages of one answer %v, want the one page's order %v", walked, whole[:5])
	}
	if walked := pages(5, 25); !slices.Equal(walked, whole) {
		t.Errorf("pages of five answer %v, want the one page's order %v", walked, whole)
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
// the block its author keeps to herself as the document budget (SearchOwnWindowDocumentWindows),
// so all its windows pass the budget and its visible ones do not. The text of its windows then
// changes after they were embedded, so the vector arm cannot find the document and the own-window
// leg ranks it. For the second person the document ranks and names its block exactly as it does
// with those hidden windows removed, so a hidden block's size changes nothing that reader's search
// answers. For the author, who may see them, the windows pass the budget and the document loses its
// term, and gets it back without them, so the fixture does reach the budget. The control is the
// count reading every window, under which the second person's rank falls with the hidden windows
// there.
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
		from generate_series(1, $3::int) n`, fixture.SpecID, apitest.PrivateBlockID, searchkit.SearchOwnWindowDocumentWindows)
	hideOwnWindowsFromTheVectorArms(t, fixture.Database, fixture.SpecID)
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

// TestTheOwnWindowLegsPlanNoPartitionOfAProjectTheReaderMayNotRead holds the own-window legs' read
// of the vector arm's copies (meaningVectorArmFinds) to the projects the arm reaches, in the plan
// PostgreSQL makes for the page statement under the meaning scan's settings, as the search runs
// it. OWNR, which bob may read, and OWNH, private to alice, each hold a comment that holds
// "varnish" and a document that holds "almanac", their windows embedded and copied into their
// project's partition of meaning_vectors, each slice small enough that the arms read it exactly
// (store.MeaningReachExact). bob's search of comments for "varnish" and of documents for "almanac"
// each answer OWNR's item alone, and the plan of each one's page statement names OWNR's partition,
// which the read keeps to, and no node of OWNH's.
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
	testserver.SeedMember(t, w.database, (*api.ServerDepsForTest(w.served)), "bob", "full", "")
	graphs(t, w.database)
	testserver.MakeProjectPrivate(t, w.database, (*api.ServerDepsForTest(w.served)), hidden)
	var copied int
	if err := w.database.Pool.QueryRow(ctx, `select count(distinct owner_id) from meaning_vectors_p_ownh where project_key = $1 and owner_id = any($2)`,
		hidden, []string{hiddenComment, hiddenDocument}).Scan(&copied); err != nil || copied != 2 {
		t.Fatalf("%s's partition holds copies of %d of its comment and document (error %v), want both", hidden, copied, err)
	}
	hiddenPartition, readablePartition := "meaning_vectors_p_"+strings.ToLower(hidden), "meaning_vectors_p_"+strings.ToLower(readable)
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
		plan := explaintest.AnalyzedPlanUnder(t, ctx, w.database.Pool, page[0].SQL, searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, searchkit.SearchStatementBoundForAPI), page[0].Args...)
		readsReadable := false
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == hiddenPartition || strings.HasPrefix(node.Index, hiddenPartition+"_") {
				t.Errorf("the plan of bob's %s page statement names %s's partition: %s, cond %s", row.kind, hidden, node, node.IndexCond)
			}
			readsReadable = readsReadable || node.Relation == readablePartition
		}
		if !readsReadable {
			t.Errorf("the plan of bob's %s page statement names no node of %s's partition, so it holds no read of the arm's copies to keep to %s:\n%s",
				row.kind, readable, readable, explaintest.Outline(t, plan))
		}
	}
}
