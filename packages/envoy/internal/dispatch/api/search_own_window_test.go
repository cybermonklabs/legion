package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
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
	if len(messageHits) < searchDefaultLimit-3 {
		t.Fatalf("the page %v holds %d messages, want the rest of the page but one, so the messages' meaning decides nothing", hits, len(messageHits))
	}
	if got := ownWindowItemPositions(hits, items); !slices.Equal(slices.Sorted(slices.Values(got)), []int{0, 1}) {
		t.Errorf("the document and the comment stand at %v of the page %v, want the first two places, above every message",
			got, hits)
	}
}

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
			served.detached.Wait()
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

func TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"astrolabe": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "OWNB", "Survey kit", "The kit list.")
	searchComment(t, handler, issue.Key, "alice", "Astrolabe note one.")
	searchComment(t, handler, issue.Key, "alice", "Astrolabe note two.")
	drainSearchItems(t, context.Background(), database)
	order := searchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
	if len(order) != 2 || order[0].BlockID != nil || order[1].BlockID != nil {
		t.Fatalf("before any window is embedded the page is %+v, want the two comments by their keyword places alone", order)
	}
	first, second := order[0].ID, order[1].ID
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+second, angledVector(0.9, 2))
	processAllPending(t, database, embedder)
	ctx := context.Background()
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
	if keywordOnly := 1.0 / float64(searchFusionK+2); math.Abs(page[1].Rank-keywordOnly) > 1e-12 || page[1].BlockID != nil {
		t.Errorf("the second comment scores %v and names the block %v, want its keyword place's score alone, %v, and no block",
			page[1].Rank, page[1].BlockID, keywordOnly)
	}

	growOwnWindows(t, database, embedder.Identity())
	snapshot, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the older snapshot: %v", err)
	}
	defer func() { _ = snapshot.Rollback(ctx) }()
	var held int
	if _, err := snapshot.Exec(ctx, "set transaction isolation level repeatable read"); err != nil {
		t.Fatalf("hold the older snapshot: %v", err)
	}
	if err := snapshot.QueryRow(ctx, "select count(*) from embeddings").Scan(&held); err != nil {
		t.Fatalf("hold the older snapshot: %v", err)
	}
	seedExec(t, database, "relabel the first comment's windows away", `update embeddings set model = 'another model'
		where kind = 'comment_block' and split_part(id, '#', 1) = $1`, "comment/"+first)
	seedExec(t, database, "relabel them back", `update embeddings set model = $2
		where kind = 'comment_block' and split_part(id, '#', 1) = $1`, "comment/"+first, embedder.Identity())
	set := searchNoKind &^ (1 << searchCommentKind)
	parameters := searchParameters{text: "astrolabe", kinds: set, limit: searchDefaultLimit, viewer: everyProjectViewer}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, set.statements().meaningEvery,
		searchScanSettings(searchMeaningScan, searchStatementBound),
		presentMeaningArguments(t, ctx, database, parameters, queryVector(), embedder.Identity())...)
	vectors, _ := ownWindowRowsRead(explaintest.Nodes(t, plan), refs.ItemComment.WindowKind())
	if vectors == 0 || vectors > searchOwnWindowCommentWindows {
		t.Errorf("the statement read %.0f comment vectors, want some and at most the budget's %d:\n%s",
			vectors, searchOwnWindowCommentWindows, explaintest.Outline(t, plan))
	}
}

func ownWindowRowsRead(nodes []explaintest.Node, windowKind string) (vectors, counted float64) {
	for _, node := range nodes {
		if !strings.Contains(node.IndexCond+" "+node.Filter+" "+node.RecheckCond, windowKind) {
			continue
		}
		relation := node.Relation
		for at := node.Parent; relation == "" && at >= 0; at = nodes[at].Parent {
			relation = nodes[at].Relation
		}
		if relation != "embeddings" || node.Type == "Bitmap Index Scan" {
			continue
		}
		live := (node.Rows + node.RowsRemovedByFilter) * node.Loops
		if strings.Contains(node.Filter, "model") {
			vectors += live
		} else {
			counted += live
		}
	}
	return vectors, counted
}

func TestTheOwnWindowCountStopsAtTheFirstCandidatePastTheBudget(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"astrolabe": queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "CNTW", "Survey kit", "The kit list.")
	bodies := []string{"Astrolabe astrolabe astrolabe note.", "Astrolabe astrolabe note two.", "Astrolabe note three."}
	var comments []string
	for _, body := range bodies {
		comments = append(comments, searchComment(t, handler, issue.Key, "alice", body))
	}
	windowOwedOwners(t, deps)
	for index, comment := range comments {
		embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, angledVector(0.9, 2+index))
	}
	processAllPending(t, database, embedder)
	seedExec(t, database, "give the first comment 5,000 windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select 'comment_block', 'comment/' || $1 || '#extra' || n, 'A window of no text', md5(n::text), md5(n::text), $2, array['extra' || n]
		from generate_series(1, 5000) n`, comments[0], embedder.Identity())
	growOwnWindows(t, database, embedder.Identity())

	page := searchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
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

	set := searchNoKind &^ (1 << searchCommentKind)
	parameters := searchParameters{text: "astrolabe", kinds: set, limit: searchDefaultLimit, viewer: everyProjectViewer}
	plan := explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, set.statements().meaningEvery,
		searchScanSettings(searchMeaningScan, searchStatementBound),
		presentMeaningArguments(t, t.Context(), database, parameters, queryVector(), embedder.Identity())...)
	vectors, counted := ownWindowRowsRead(explaintest.Nodes(t, plan), refs.ItemComment.WindowKind())
	if counted != searchOwnWindowCommentWindows+1 || vectors != 0 {
		t.Errorf("the statement counted %.0f comment windows and read %.0f vectors, want %d counted and none read:\n%s",
			counted, vectors, searchOwnWindowCommentWindows+1, explaintest.Outline(t, plan))
	}
}

func TestPagesOfOneQueryWalkOneOrderOfOwnWindowHits(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"quokka": queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "PAGES", "Survey kit", "The kit list.")
	weak, strong := map[string]bool{}, map[string]bool{}
	for n := range 20 {
		weak[searchComment(t, handler, issue.Key, "alice", fmt.Sprintf("Quokka quokka quokka note %d.", n))] = true
	}
	for n := range 10 {
		strong[searchComment(t, handler, issue.Key, "alice", fmt.Sprintf("A quokka sighting, entry %d.", n))] = true
	}
	windowOwedOwners(t, deps)
	axis := 2
	for comment := range weak {
		embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, angledVector(0.1, axis))
		axis++
	}
	for comment := range strong {
		embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, angledVector(0.9, axis))
		axis++
	}
	processAllPending(t, database, embedder)

	pages := func(limit int) []string {
		var walked []string
		for offset := 0; offset < 30; offset += limit {
			for _, result := range searchResponseOn(t, handler, "/api/v1/search/results",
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

func TestAWindowCoveringABlockTheReaderMayNotSeeGivesThemNoMeaning(t *testing.T) {
	t.Parallel()
	fixture := seedPrivateNode(t, true)
	seedExec(t, fixture.database, "make the private block's window cover it alone", `update embeddings set covers = array[$2::text]
		where kind = 'document_block' and split_part(id, '#', 1) = $1 and $2 = any(covers)`, fixture.specID, privateBlockID)
	reader, author := privateDocumentHit(t, fixture, "bob"), privateDocumentHit(t, fixture, "alice")
	seedExec(t, fixture.database, "remove the private block's window's vector", `update embeddings set embedding = null
		where kind = 'document_block' and split_part(id, '#', 1) = $1 and $2 = any(covers)`, fixture.specID, privateBlockID)
	readerWithout, authorWithout := privateDocumentHit(t, fixture, "bob"), privateDocumentHit(t, fixture, "alice")
	if author.Rank <= authorWithout.Rank {
		t.Fatalf("the author's document ranks %v with the private block's window and %v without it, want higher with it: the window gives no term at all",
			author.Rank, authorWithout.Rank)
	}
	if reader.Rank != readerWithout.Rank {
		t.Errorf("the second person's document ranks %v with the private block's window and %v without it, want the same: a block they may not see gave them meaning",
			reader.Rank, readerWithout.Rank)
	}
	if reader.BlockID != nil && *reader.BlockID == privateBlockID {
		t.Errorf("the second person's hit names the private block")
	}
}

func privateDocumentHit(t *testing.T, fixture privateNodeFixture, who string) displaymodel.SearchResult {
	t.Helper()
	target := "/api/v1/search/results?kind=document&q=" + url.QueryEscape(privateNodePhrase)
	response := dispatchRequest(t, fixture.handler, http.MethodGet, target, nil, who)
	if response.Code != http.StatusOK {
		t.Fatalf("%s's search answered %d %s", who, response.Code, response.Body.String())
	}
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != "" {
		t.Fatalf("%s's search answered degraded %q", who, answer.Degraded)
	}
	for _, result := range answer.Results {
		if result.ID == fixture.specID {
			return result
		}
	}
	t.Fatalf("%s's search misses the document %s: %+v", who, fixture.specID, answer.Results)
	return displaymodel.SearchResult{}
}

func TestWindowsTheReaderMayNotSeeSpendNoneOfTheirBudget(t *testing.T) {
	t.Parallel()
	fixture := seedPrivateNode(t, true)
	seedExec(t, fixture.database, "a window over the first block alone, near the query", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers, embedding)
		select kind, $1 || '#visible', 'The first passage.', md5('visible'), md5('visible'), model, array['first'], embedding
		from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 and embedding is not null
		limit 1`, fixture.specID)
	seedExec(t, fixture.database, "the budget's windows over the private block", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select 'document_block', $1 || '#hidden' || n, 'A window of the private block', md5('hidden' || n), md5('hidden' || n),
		       (select model from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 limit 1), array[$2::text]
		from generate_series(1, $3::int) n`, fixture.specID, privateBlockID, searchOwnWindowDocumentWindows)
	reader, author := privateDocumentHit(t, fixture, "bob"), privateDocumentHit(t, fixture, "alice")
	seedExec(t, fixture.database, "remove the hidden windows", `delete from embeddings
		where kind = 'document_block' and split_part(id, '#', 1) = $1 and split_part(id, '#', 2) like 'hidden%'`, fixture.specID)
	readerWithout, authorWithout := privateDocumentHit(t, fixture, "bob"), privateDocumentHit(t, fixture, "alice")
	if author.Rank >= authorWithout.Rank {
		t.Fatalf("the author's document ranks %v with the hidden windows and %v without them, want lower with them: the windows do not reach the budget",
			author.Rank, authorWithout.Rank)
	}
	if reader.Rank != readerWithout.Rank || deref(reader.BlockID) != deref(readerWithout.BlockID) || deref(reader.BlockID) != "first" {
		t.Errorf("the second person's document ranks %v and names the block %q with the hidden windows, and %v and %q without them, want the same, the first block: windows they may not see spent the budget",
			reader.Rank, deref(reader.BlockID), readerWithout.Rank, deref(readerWithout.BlockID))
	}
}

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
