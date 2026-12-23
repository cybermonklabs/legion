package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// TestNoKindIsBothAMeaningArmAndAnOwnWindowLeg holds every meaning statement of the present
// (presentMeaningStatements) to running no kind's meaning arm beside its own-window leg
// (searchOwnWindowLegs), which would give a keyword-matched item of that kind two meaning rows and
// count its meaning twice. A statement runs an arm where its union reads meaning_<kind>, and a leg
// where its legs read own_window_<kind>. The test also requires that it saw arms and legs at all,
// so a text it cannot read does not pass it. The control is the legs choosing their kinds from
// their own table rather than from searchMeaningUnindexedKinds, with the comment kind dropped from
// that constant: the comment arm comes back and its leg still runs.
func TestNoKindIsBothAMeaningArmAndAnOwnWindowLeg(t *testing.T) {
	t.Parallel()
	statements := presentMeaningStatements(t)
	arms, legs := 0, 0
	for _, statement := range statements {
		for _, kind := range searchIndexedKinds {
			arm := holdsWholeWords(statement.text, "select * from meaning_"+kind)
			leg := holdsWholeWords(statement.text, "select * from own_window_"+kind)
			if arm {
				arms++
			}
			if leg {
				legs++
			}
			if arm && leg {
				t.Errorf("%s runs the %s meaning arm and the %s own-window leg both", statement.name, kind, kind)
			}
		}
	}
	if arms == 0 || legs == 0 {
		t.Fatalf("the %d statements read %d arms and %d legs, want some of each: the test read nothing", len(statements), arms, legs)
	}
}

// holdsWholeWords is whether text holds words with no word character, as regexp's \b reads one
// (syntax.IsWordChar), on either side: regexp.MustCompile(`\b` + regexp.QuoteMeta(words) +
// `\b`).MatchString(text) for words that start and end with a word character. It finds each place
// of words with strings.Index and reads the byte on either side, since that regexp starts with no
// literal to search for and its machine steps through every byte of each statement, tens of
// kilobytes, which under the race detector takes most of a minute over presentMeaningStatements.
func holdsWholeWords(text, words string) bool {
	for from := 0; ; {
		at := strings.Index(text[from:], words)
		if at < 0 {
			return false
		}
		at += from
		end := at + len(words)
		if (at == 0 || !syntax.IsWordChar(rune(text[at-1]))) && (end == len(text) || !syntax.IsWordChar(rune(text[end]))) {
			return true
		}
		from = at + 1
	}
}

// TestAKeywordDocumentAndCommentRankWhereMainRanksThemAboveMessagesNearInMeaning holds the page a
// search of the present answers for a document and a comment that hold every word of the query
// and mean it, beside more moved posts near the query in meaning than a page holds: the document
// and the comment take the page's first two places, the two places main's meaning statement at
// 497581c7 (mainAt4975Statements), whose document and comment arms read every window of their
// kinds and whose message arm reads the moved posts' message_block windows, gives them on the same
// corpus. Which of the two leads is reciprocal rank fusion's (searchBM25FusedSQL) and is not held
// to main's scale. The moved posts, written as the base writes them (baseIssueMessage), share no
// word with the query and are found by meaning alone (searchMovedCommentArm), so the top one holds
// the meaning list's first place without the own-window term: the document and the comment, at
// the keyword list's first two places, both stand above it only with the meaning of their own
// windows.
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
	moved := make([]string, 0, messages)
	for n := range messages {
		id := baseIssueMessage(t, database, issue.Key, "alice", fmt.Sprintf("Harbour watch log, entry %d.", n))
		moved = append(moved, id)
		embedWindowsAs(t, database, embedder, "message_block", "message/"+id, angledVector(0.85, 10+n))
	}
	windowOwedOwners(t, deps)
	embedWindowsAs(t, database, embedder, "document_block", document.ID, angledVector(0.9, 3))
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment, angledVector(0.88, 4))
	processAllPending(t, database, embedder)
	requireMovedPostCopied(t, database, moved...)

	items := []string{"document/" + document.ID, "comment/" + comment}
	response := searchResponse(t, handler, "q="+url.QueryEscape(query))
	if response.Degraded != "" {
		t.Fatalf("the search answered degraded %q: its meaning statement did not answer", response.Degraded)
	}
	var hits []string
	for _, result := range response.Results {
		hits = append(hits, result.Kind+"/"+result.ID)
	}
	// The meaning list can place the issue among the moved posts; every other place is a moved
	// post's.
	messageHits := slices.DeleteFunc(slices.Clone(hits), func(hit string) bool {
		kind, id, _ := strings.Cut(hit, "/")
		return kind != "comment" || !slices.Contains(moved, id)
	})
	if len(messageHits) < searchDefaultLimit-3 {
		t.Fatalf("the page %v holds %d moved posts, want the rest of the page but one, so the posts' meaning decides nothing", hits, len(messageHits))
	}

	parameters := searchParameters{text: query, limit: searchDefaultLimit}
	main := readStatementAnswer(t, context.Background(), database, mainAt4975Statements(0).meaningEvery,
		mainAt4975Arguments(searchMeaningQueryArguments(t.Context(), parameters, queryVector(), embedder.Identity()), true),
		searchScanSettings(searchMeaningScan, searchStatementBound))
	got, want := ownWindowItemPositions(hits, items), ownWindowItemPositions(main.items, items)
	if !slices.Equal(slices.Sorted(slices.Values(want)), []int{0, 1}) {
		t.Fatalf("main's statement stands the document and the comment at %v of %v, want its first two places: the corpus does not test what it means to", want, main.items)
	}
	if !slices.Equal(slices.Sorted(slices.Values(got)), []int{0, 1}) {
		t.Errorf("the document and the comment stand at %v of the page %v, want the first two places, above every message, where main's statement stands them in %v",
			got, hits, main.items)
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
// routes and /api/v2's, with a meaning slot free; with every slot held a search of documents alone
// answers by its keyword statement, and one whose kinds hold comments waits for a slot
// (TestASearchOfDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld).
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

// TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore holds the comment window budget
// (searchOwnWindowCommentWindows): of two comments the word matches alike, the first in keyword
// order holds exactly the budget's windows, so the second's one window does not fit in what is
// left, and the second keeps its keyword score, though its window means the query: it
// ranks after the first, at its keyword place's fused score alone, 1/(searchFusionK + 2), with no
// meaning place's term, which would lift it above the first, and names no block. The plan of the
// statement the search runs reads no more comment vectors, through embeddings_window_owner alone,
// than the budget (EXPLAIN ANALYZE, ownWindowRowsRead), with dead versions of the first comment's
// windows in the index, which an older snapshot still holds: a bitmap read of the index hands
// those up, and only its heap scan's live rows are rows read. The control is the budget removed,
// under which the second comment takes its meaning row and leads, and the plan reads one vector
// more than the budget.
func TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"astrolabe": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "OWNB", "Survey kit", "The kit list.")
	searchComment(t, handler, issue.Key, "alice", "Astrolabe note one.")
	searchComment(t, handler, issue.Key, "alice", "Astrolabe note two.")
	// The keyword order is the BM25 read's, and two texts alike need not score alike there, so
	// neither the id nor the order of writing decides which comment leads: it is read from a search
	// before any window is embedded, when each comment ranks by its keyword place alone.
	drainSearchItems(t, context.Background(), database)
	order := searchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment").Results
	if len(order) != 2 || order[0].BlockID != nil || order[1].BlockID != nil {
		t.Fatalf("before any window is embedded the page is %+v, want the two comments by their keyword places alone", order)
	}
	first, second := order[0].ID, order[1].ID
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
	if keywordOnly := 1.0 / float64(searchFusionK+2); math.Abs(page[1].Rank-keywordOnly) > 1e-12 || page[1].BlockID != nil {
		t.Errorf("the second comment scores %v and names the block %v, want its keyword place's score alone, %v, and no block",
			page[1].Rank, page[1].BlockID, keywordOnly)
	}

	// Production's embeddings hold millions of comment windows of other owners, which make a read
	// of every comment window cost its planner more than a read of one owner's; so does this.
	growOwnWindows(t, database, embedder.Identity())
	// A snapshot taken now still sees the first comment's windows as they stand, so the two
	// updates below leave two dead versions of each in the table and in the index.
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
	vectors, _, through := ownWindowRowsRead(explaintest.Nodes(t, plan), refs.ItemComment.WindowKind())
	if vectors == 0 || vectors > searchOwnWindowCommentWindows || slices.ContainsFunc(through, func(index string) bool { return index != "embeddings_window_owner" }) {
		t.Errorf("the statement read %.0f comment vectors, through %v, want some and at most the budget's %d, through embeddings_window_owner alone:\n%s",
			vectors, through, searchOwnWindowCommentWindows, explaintest.Outline(t, plan))
	}
}

// ownWindowRowsRead is the live rows the plan's reads of windowKind's windows hand up, summed over
// their loops: vectors, the reads that test the model (searchOwnWindowLeg's vector read), and
// counted, the reads that do not (its walk's counts), with the index each such read goes through,
// "" for a read through none. A read of windows is a read of embeddings that tests windowKind; a
// read of another table that names the same string, as the visibility predicate's read of
// graph_nodes names a comment's block kind, is none. A plain or index-only scan's live rows are the
// rows it returns and those its filter removed. A bitmap read's are its heap scan's, which drops
// the dead versions the bitmap index scan under it hands up, so the bitmap index scan is named in
// through and not counted.
func ownWindowRowsRead(nodes []explaintest.Node, windowKind string) (vectors, counted float64, through []string) {
	for _, node := range nodes {
		if !strings.Contains(node.IndexCond+" "+node.Filter+" "+node.RecheckCond, windowKind) {
			continue
		}
		relation := node.Relation
		for at := node.Parent; relation == "" && at >= 0; at = nodes[at].Parent {
			relation = nodes[at].Relation
		}
		if relation != "embeddings" {
			continue
		}
		switch node.Type {
		case "Bitmap Index Scan":
			through = append(through, node.Index)
			continue
		case "Bitmap Heap Scan":
		default:
			through = append(through, node.Index)
		}
		live := (node.Rows + node.RowsRemovedByFilter) * node.Loops
		if strings.Contains(node.Filter, "model") {
			vectors += live
		} else {
			counted += live
		}
	}
	return vectors, counted, through
}

// TestTheOwnWindowCountStopsAtTheFirstCandidatePastTheBudget holds the walk that decides which
// comments take the meaning of their own windows (searchOwnWindowLeg) to counting at most one
// window row more than the comment budget: of three comments in keyword order, the first holds
// 5,000 windows, so its count stops at the budget's 50 and one more, and the walk stops there
// without counting the second's and the third's, and reads no vector, since no comment fits
// (EXPLAIN ANALYZE, ownWindowRowsRead). None of the three names a block. The controls are each
// count unbounded, which counts the first comment's 5,000, and the walk going on past the first
// comment that does not fit, which counts the second's and the third's too.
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
	vectors, counted, through := ownWindowRowsRead(explaintest.Nodes(t, plan), refs.ItemComment.WindowKind())
	if counted != searchOwnWindowCommentWindows+1 || vectors != 0 || slices.ContainsFunc(through, func(index string) bool { return index != "embeddings_window_owner" }) {
		t.Errorf("the statement counted %.0f comment windows and read %.0f vectors, through %v, want %d counted and none read, through embeddings_window_owner alone:\n%s",
			counted, vectors, through, searchOwnWindowCommentWindows+1, explaintest.Outline(t, plan))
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

// privateDocumentHit is the private-node fixture's document as who's search of documents for the
// fixture's phrase answers it, a search with its meaning half.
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
