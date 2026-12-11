package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The meaning statements of the present leave out the document and comment arms
// (searchMeaningUnindexedKinds), and a search of the present naming no other kind runs its keyword
// statement (searchKinds.readsMeaning). A search at a cut keeps both arms.

// unindexedKindsAnswer is a search's answer as these tests read it: the id of each hit by its
// kind, the degraded mark, and the id of the search's record.
type unindexedKindsAnswer struct {
	hits     map[string][]string
	degraded string
	record   string
}

// searchUnindexedKinds reads target, a GET of /api/v1's or /api/v2's search, as alice, and fails
// t unless it answers 200.
func searchUnindexedKinds(t *testing.T, handler http.Handler, target string) unindexedKindsAnswer {
	t.Helper()
	response := serveSearch(handler, searchAs(target, "alice", ""))
	answer := unindexedKindsAnswer{hits: map[string][]string{}, record: searchIDOf(t, target, response)}
	kinds, ids := answeredResults(t, target, response)
	for index, kind := range kinds {
		answer.hits[kind] = append(answer.hits[kind], ids[index])
	}
	answer.degraded = decodeBody[struct {
		Degraded string `json:"degraded"`
	}](t, response).Degraded
	return answer
}

// TestAMeaningSearchOfThePresentFindsNoCommentOrDocumentByMeaning holds every shape of the
// present's meaning statement to reading no comment or document window: over a corpus whose
// comment and document windows are the nearest to the query of any, each search of the present
// answers the issue, the ask and the message by meaning, and no comment and no document. The
// query is searchAtCutQuery, which no text of the test holds, so every hit is a meaning hit. The
// shapes are a search of every project, of one project once the embeddings project_key fill is
// done, of one project narrowed by an author (the joined statement), and through
// GET /api/v2/search-results of several projects, of several narrowed by an author, and of one and
// of several to a date window's end; each search's record names the shape it ran.
//
// The control is the same search at a cut taken after every window was embedded: a search at a
// cut keeps the document and comment arms (searchAsOfMeaningBody), and it answers the comment and
// the document by meaning, so their windows are near enough to the query to be found, and their
// absence at the present is the present's statement's. A search of the present naming comments,
// documents or both and no other kind runs its keyword statement and finds nothing, since none of
// them holds the query's word, and the same search at the cut finds those kinds by meaning.
func TestAMeaningSearchOfThePresentFindsNoCommentOrDocumentByMeaning(t *testing.T) {
	t.Parallel()
	const project, title, spec = "UNIX", "Rig the schooner", "The rigging plan."
	w := newSearchAtCutWorld(t, project, title, spec)
	// Each vector is near the query on an axis of its own (angledVector), the comment's and the
	// document's nearest of all.
	w.embedder.vectors[issueEmbeddingText(title, spec)] = angledVector(0.8, 2)
	comment := w.comment(t, "The keel needs fresh varnish.")
	w.embedPost(t, "comment", comment, angledVector(0.95, 3))
	notes := asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides.\n")
	windowOwedOwners(t, w.served.deps)
	embedWindowsAs(t, w.database, w.embedder, "document_block", notes.ID, angledVector(0.95, 4))
	ask := createSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass")
	embedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask, angledVector(0.8, 5))
	message := w.message(t, "The mast needs new rope.")
	w.embedPost(t, "message", message, angledVector(0.8, 6))
	processAllPending(t, w.database, w.embedder)
	recordEmbeddingProjectKeyFill(t, w.database, true)
	cut := w.cut(t)

	want := map[string][]string{"issue": {w.issue}, "ask": {ask}, "message": {message}}
	end := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	v1 := func(query url.Values) string { return "/api/v1/search/results?" + query.Encode() }
	v2 := func(query url.Values) string { return "/api/v2/search-results?" + query.Encode() }
	several := []string{project, "OTHER"}
	for _, row := range []struct {
		name, target, shape string
	}{
		{"every project", v1(url.Values{"q": {searchAtCutQuery}}), searchShapeMeaningEvery},
		{"one project, the fill done", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}}), searchShapeMeaningScoped},
		{"one project, narrowed by an author", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}, "author": {"alice"}}), searchShapeMeaningJoined},
		{"several projects", v2(url.Values{"q": {searchAtCutQuery}, "project": several}), searchShapeMeaningScoped},
		{"several projects, narrowed by an author", v2(url.Values{"q": {searchAtCutQuery}, "project": several, "author": {"alice"}}), searchShapeMeaningJoined},
		{"one project to a date window's end", v2(url.Values{"q": {searchAtCutQuery}, "project": {project}, "to": {end}}), searchShapeMeaningJoined},
		{"several projects to a date window's end", v2(url.Values{"q": {searchAtCutQuery}, "project": several, "to": {end}}), searchShapeMeaningJoined},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := searchUnindexedKinds(t, w.handler, row.target)
			if answer.degraded != "" {
				t.Fatalf("%s answered degraded %q: its meaning statement did not answer", row.target, answer.degraded)
			}
			for kind, ids := range want {
				if !slices.Equal(answer.hits[kind], ids) {
					t.Errorf("%s answered the %ss %v by meaning, want %v", row.target, kind, answer.hits[kind], ids)
				}
			}
			for _, kind := range []string{"comment", "document"} {
				if hits := answer.hits[kind]; len(hits) != 0 {
					t.Errorf("%s answered the %ss %v by meaning; a search of the present reads no %s window", row.target, kind, hits, kind)
				}
			}
			w.served.detached.Wait()
			if record := oneSearchRecord(t, w.database, "id = $1::uuid", answer.record); record.Shape != row.shape {
				t.Errorf("%s ran the shape %q, want %q", row.target, record.Shape, row.shape)
			}
		})
	}
	// A search of comments alone, of documents alone and of both: at the present each runs its
	// keyword statement and finds nothing, since no comment or document holds the query's word,
	// and at the cut each finds its kinds by meaning (below).
	onlyThese := []struct {
		kinds []string
		want  map[string][]string
	}{
		{[]string{"comment"}, map[string][]string{"comment": {comment}}},
		{[]string{"document"}, map[string][]string{"document": {notes.ID}}},
		{[]string{"comment", "document"}, map[string][]string{"comment": {comment}, "document": {notes.ID}}},
	}
	for _, set := range onlyThese {
		present := v1(url.Values{"q": {searchAtCutQuery}, "kind": set.kinds})
		if answer := searchUnindexedKinds(t, w.handler, present); len(answer.hits) != 0 || answer.degraded != "" {
			t.Errorf("%s answered %v, degraded %q, want no hit and no mark: it runs its keyword statement", present, answer.hits, answer.degraded)
		}
	}

	w.fill(t, cut)
	at := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut answered degraded %q: its meaning statement did not answer", at.Degraded)
	}
	for _, hit := range [][2]string{{"comment", comment}, {"document", notes.ID}, {"issue", w.issue}, {"ask", ask}, {"message", message}} {
		if at.hit(hit[0], hit[1]) == nil {
			t.Errorf("the search at the cut misses the %s %s by meaning, so the control decides nothing: %+v", hit[0], hit[1], at.Results)
		}
	}
	for _, set := range onlyThese {
		at := w.searchAt(t, url.Values{"q": {searchAtCutQuery}, "kind": set.kinds}, cut)
		found := map[string][]string{}
		for _, result := range at.Results {
			found[result.Kind] = append(found[result.Kind], result.ID)
		}
		if at.Degraded != "" || !maps.EqualFunc(found, set.want, slices.Equal[[]string]) {
			t.Errorf("the search at the cut naming %v alone answers %v, degraded %q, want %v by meaning", set.kinds, found, at.Degraded, set.want)
		}
	}
}

// TestASearchOfThePresentNamingCommentsOrDocumentsAloneRunsItsKeywordStatement holds a search of
// the present whose kinds leave its meaning half nothing to read (searchKinds.readsMeaning) to the
// keyword statement of its kinds, as a keywords_only search runs it: it answers its kinds' keyword
// hits and no degraded mark, and its record names the keyword shape, no embedding step, no
// fallback reason and no vector set, though it asked for no keywords_only. That holds for a search
// of comments alone, of documents alone and of both, through /api/v1's two routes and /api/v2's.
// The control is the same search naming the issue's kind too, which has a meaning arm: it runs the
// meaning statement over the same words, so the record of a search that ran it says so.
func TestASearchOfThePresentNamingCommentsOrDocumentsAloneRunsItsKeywordStatement(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")
	processAllPending(t, database, embedder)

	for _, row := range []struct {
		name, target string
		want         map[string][]string
		shape        string
	}{
		{"comments alone", "/api/v1/search/results?q=astrolabe&kind=comment",
			map[string][]string{"comment": {corpus.commentID}}, searchShapeKeyword},
		{"documents alone", "/api/v1/search?q=astrolabe&kind=document",
			map[string][]string{"document": {corpus.primaryArtifactID}}, searchShapeKeyword},
		{"comments and documents through /api/v2", "/api/v2/search-results?q=astrolabe&kind=comment&kind=document",
			map[string][]string{"comment": {corpus.commentID}, "document": {corpus.primaryArtifactID}}, searchShapeKeyword},
		{"comments and the issue's kind, the control", "/api/v1/search/results?q=astrolabe&kind=comment&kind=issue",
			map[string][]string{"comment": {corpus.commentID}, "issue": {corpus.issueKey}}, searchShapeMeaningEvery},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := searchUnindexedKinds(t, handler, row.target)
			if answer.degraded != "" {
				t.Errorf("%s answered degraded %q, want no mark", row.target, answer.degraded)
			}
			if !maps.EqualFunc(answer.hits, row.want, slices.Equal[[]string]) {
				t.Errorf("%s answered %v, want %v", row.target, answer.hits, row.want)
			}
			served.detached.Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", answer.record)
			embedded := slices.Contains(searchStepNames(record.Steps), searchStepEmbed)
			if record.Shape != row.shape || embedded != (row.shape != searchShapeKeyword) {
				t.Errorf("%s ran the shape %q with the steps %v, want %q, with an embedding step only for a meaning shape",
					row.target, record.Shape, searchStepNames(record.Steps), row.shape)
			}
			if record.KeywordsOnly || record.FallbackReason != nil || (record.Embedder == nil) != (row.shape == searchShapeKeyword) {
				t.Errorf("%s recorded keywords_only %t, fallback reason %v and vector set %v", row.target,
					record.KeywordsOnly, record.FallbackReason, record.Embedder)
			}
		})
	}
}

// TestASearchOfCommentsOrDocumentsAloneTakesNoMeaningSlot holds runSearch's keyword route for a
// search of the present naming comments, documents or both and no other kind
// (searchKinds.readsMeaning) to taking no meaning slot and asking the embedder for nothing.
// The control holds every slot and searches all kinds: matching keywords answer marked degraded,
// while a query with no keyword hits is refused as busy. Neither calls the embedder.
func TestASearchOfCommentsOrDocumentsAloneTakesNoMeaningSlot(t *testing.T) {
	t.Parallel()
	seeding := &fakeEmbedder{vectors: map[string][]float32{}}
	seed, database, _ := newTestServer(t, testServerOptions{embedder: seeding})
	corpus := seedKindSearchCorpus(t, seed, "BUSY", "Astrolabe survey")
	embedder := newPassingSearchEmbedder()
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: embedder, store: database, slotWait: busySlotWait})
	holdEverySlot(t, srv)
	before := embedderCalls(&embedder.fakeEmbedder)
	for _, row := range []struct {
		target string
		want   map[string][]string
	}{
		{"/api/v1/search/results?q=astrolabe&kind=comment", map[string][]string{"comment": {corpus.commentID}}},
		{"/api/v1/search?q=astrolabe&kind=document", map[string][]string{"document": {corpus.primaryArtifactID}}},
		{"/api/v2/search-results?q=astrolabe&kind=comment&kind=document",
			map[string][]string{"comment": {corpus.commentID}, "document": {corpus.primaryArtifactID}}},
	} {
		answer := searchUnindexedKinds(t, handler, row.target)
		if answer.degraded != "" || !maps.EqualFunc(answer.hits, row.want, slices.Equal[[]string]) {
			t.Errorf("%s, every meaning slot held, answered %v, degraded %q, want %v and no mark", row.target, answer.hits, answer.degraded, row.want)
		}
	}
	select {
	case text := <-embedder.entered:
		t.Errorf("a search of comments or documents alone asked the embedder for a query embedding of %q", text)
	default:
	}
	if calls := embedderCalls(&embedder.fakeEmbedder) - before; calls != 0 {
		t.Errorf("the searches of comments or documents alone called the embedder %d times, want none", calls)
	}
	busyHit := searchUnindexedKinds(t, handler, "/api/v1/search?q=astrolabe")
	if busyHit.degraded != contracts.SearchDegradedEmbedderUnavailable || len(busyHit.hits["issue"]) == 0 {
		t.Errorf("a search of all kinds with every meaning slot held answered %v, degraded %q; want keyword hits marked %q", busyHit.hits, busyHit.degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	requireKeywordBusyRecord(t, srv, database, "a search of all kinds with keyword hits", busyHit.record, searchOutcomeOK)
	requireBusy(t, "a search of all kinds with no keyword hits", searchRequest(t, handler, "q=unfindablequasar"))
	if calls := embedderCalls(&embedder.fakeEmbedder) - before; calls != 0 {
		t.Errorf("the busy controls called the embedder %d times, want none", calls)
	}
}

// searchAnswerWithoutRun is a search's 200 answer to target as alice, as JSON, less the members
// each read makes afresh (dropFreshSearchMembers), with its total and how many rows its page
// holds: /api/v1's results or /api/v2's items.
func searchAnswerWithoutRun(t *testing.T, handler http.Handler, target string) (answer map[string]any, total float64, rows int) {
	t.Helper()
	response := serveSearch(handler, searchAs(target, "alice", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	answer = decodeBody[map[string]any](t, response)
	dropFreshSearchMembers(answer)
	page, listed := answer["results"].([]any)
	if !listed {
		page, _ = answer["items"].([]any)
	}
	total, _ = answer["total"].(float64)
	return answer, total, len(page)
}

// TestASearchOfCommentsOrDocumentsAloneAnswersWhatKeywordsOnlyAnswers holds runSearch's keyword
// route for a search of the present naming comments, documents or both and no other kind
// (searchKinds.readsMeaning) to answering exactly what the same search with keywords_only=true
// answers: every member of the answer but its record's id and its time, so its rows, their order
// and rank, its total, its reachable count, its filters and its reading of the query. That holds on
// a first page, a later page and a page past the last, within one project, within one project by
// an author since a mark, and through GET /api/v2/search-results within two projects to a date
// window's end and within two projects by an author from the mark. The corpus holds more
// comments and documents than a page, of two projects and two authors, written either side of
// the mark, whose counts of the query's word differ, so each filter and page leaves some rows and
// not others; each keyword answer is held to the rows it must hold, so no comparison is between
// two empty answers.
func TestASearchOfCommentsOrDocumentsAloneAnswersWhatKeywordsOnlyAnswers(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	first := createInteractionIssue(t, handler, "KWRA", "Sextant survey", "The sextant measures angles.\n")
	second := createInteractionIssue(t, handler, "KWRB", "Sextant log", "The sextant sights the sun.\n")
	for _, post := range []struct{ issue, login, body string }{
		{first.Key, "alice", "The sextant is level."},
		{first.Key, "bob", "The sextant sextant needs a new mirror."},
		{first.Key, "alice", "The sextant sextant sextant is stored in its case."},
		{second.Key, "bob", "The sextant was read at noon."},
	} {
		searchComment(t, handler, post.issue, post.login, post.body)
	}
	uploadSearchDocument(t, handler, first.Key, "notes.md", "# Notes\n\nSextant notes on the sextant.\n")
	uploadSearchDocument(t, handler, second.Key, "log.md", "# Log\n\nThe sextant log.\n")
	mark := databaseCut(t, database)
	awaitDatabasePast(t, database, mark.Time())
	// Each document's author is alice, who uploads it (uploadSearchDocument), so the later posts
	// are hers too, and the author filter below names her: a filter by bob would leave no document.
	searchComment(t, handler, first.Key, "alice", "A later sextant remark.")
	uploadSearchDocument(t, handler, first.Key, "later.md", "# Later\n\nA later sextant sheet.\n")
	since := mark.Time().UTC().Format(time.RFC3339Nano)
	end := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)

	v1 := func(query url.Values) string { return "/api/v1/search/results?" + query.Encode() }
	v2 := func(query url.Values) string { return "/api/v2/search-results?" + query.Encode() }
	both := []string{"KWRA", "KWRB"}
	for _, row := range []struct {
		name, path string
		query      url.Values
		// empty is whether the page holds no row, past the last.
		empty bool
	}{
		{"a first page", "v1", url.Values{"q": {"sextant"}, "limit": {"2"}}, false},
		{"a later page", "v1", url.Values{"q": {"sextant"}, "limit": {"2"}, "offset": {"2"}}, false},
		{"a page past the last", "v1", url.Values{"q": {"sextant"}, "limit": {"2"}, "offset": {"40"}}, true},
		{"one project", "v1", url.Values{"q": {"sextant"}, "project": {"KWRA"}}, false},
		{"one project, by an author since the mark", "v1",
			url.Values{"q": {"sextant"}, "project": {"KWRA"}, "author": {"alice"}, "updated_since": {since}}, false},
		{"two projects to a date window's end", "v2", url.Values{"q": {"sextant"}, "project": both, "to": {end}}, false},
		{"two projects, by an author from the mark", "v2", url.Values{"q": {"sextant"}, "project": both, "author": {"alice"}, "from": {since}}, false},
	} {
		for _, kinds := range [][]string{{"comment"}, {"document"}, {"comment", "document"}} {
			t.Run(row.name+", "+strings.Join(kinds, " and "), func(t *testing.T) {
				query := maps.Clone(row.query)
				query["kind"] = kinds
				target := v1
				if row.path == "v2" {
					target = v2
				}
				asked := target(query)
				implicit, _, _ := searchAnswerWithoutRun(t, handler, asked)
				query["keywords_only"] = []string{"true"}
				keywordsOnly := target(query)
				words, total, rows := searchAnswerWithoutRun(t, handler, keywordsOnly)
				if total == 0 || row.empty != (rows == 0) {
					t.Fatalf("%s answered %d rows of a total of %v, want a total above 0 and an empty page: %t",
						keywordsOnly, rows, total, row.empty)
				}
				if !reflect.DeepEqual(implicit, words) {
					got, _ := json.Marshal(implicit)
					want, _ := json.Marshal(words)
					t.Errorf("%s answered\n%s\nwant what %s answers\n%s", asked, got, keywordsOnly, want)
				}
			})
		}
	}
}

// TestAPastTimeCommentHitNamesItsBestBlock: at a cut taken once its window was embedded, a comment
// of three paragraphs, embedded as one window over all three, is found by meaning, and its hit
// names the block whose own text ranks highest for the query, not the comment's first block. A
// comment's covered block is ranked on its block text (searchPageAndTailReading's
// comment_block_texts), and the query's words stand past the head of the third paragraph that a
// block's stored excerpt holds (refs.BlockExcerptRunes), so a reading of the excerpt, as a
// message's block is read, ranks no block above the first. The search is at a cut because the
// present's meaning statement reads no comment window (searchMeaningUnindexedKinds).
func TestAPastTimeCommentHitNamesItsBestBlock(t *testing.T) {
	t.Parallel()
	const query = "theodolite recalibration"
	w := newSearchAtCutWorld(t, "ASBB", "Survey gear", "Body text.")
	w.embedder.vectors[query] = queryVector()
	third := strings.Repeat("The survey party walks the ridge line. ", 15) + "The theodolite needs recalibration before the survey."
	if runes := len([]rune(third)); runes <= refs.BlockExcerptRunes {
		t.Fatalf("the third paragraph is %d runes, want more than the %d a block's excerpt holds", runes, refs.BlockExcerptRunes)
	}
	comment := w.comment(t, "Alpha notes on the mounting bracket.\n\nBeta notes on the tripod legs.\n\n"+third)
	if windows := windowTexts(t, w.database, "comment_block", "comment/"+comment); len(windows) != 1 || windows["b1"] == "" {
		t.Fatalf("the comment's windows = %v, want one window named for its first block", windows)
	}
	w.embedPost(t, "comment", comment, angledVector(0.9, 2))
	processAllPending(t, w.database, w.embedder)
	cut := w.cut(t)
	w.fill(t, cut)

	at := w.searchAt(t, meaning(query), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut answered degraded %q: its meaning arms did not run", at.Degraded)
	}
	hit := at.hit("comment", comment)
	if hit == nil {
		t.Fatalf("the search at the cut misses the comment: %+v", at.Results)
	}
	if hit.BlockID == nil || *hit.BlockID != "b3" {
		t.Fatalf("block_id = %q, want b3, the block holding the query's words", *cmp.Or(hit.BlockID, new("none")))
	}
}

// TestAPastTimeSearchFindsOtherDocumentsPastOneLongDocumentsWindows is why the document arm at a
// cut walks searchWindowCandidates windows rather than the contracts.SearchKindDepth items it
// keeps: one document of more windows than that depth, every one of them nearer the query than
// anything else, fills a walk of that depth on its own, and the arm's `distinct on (id)` then
// yields that one document, losing the short document the query matches by meaning too. The
// search is at a cut because the present's meaning statement reads no document window
// (searchMeaningUnindexedKinds). The test drops embeddings_cosine in its own database so the
// walk reads an exact order and only its depth decides which documents survive: an approximate
// walk can miss the short document among the long one's nearer windows at any depth.
func TestAPastTimeSearchFindsOtherDocumentsPastOneLongDocumentsWindows(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASCR", "Crowded windows", "Body text.")
	// One block per window: a block of exactly the most block text a window holds
	// (itemblocks.WindowTextChars) leaves no room for the one after it.
	const windowChars = 1200
	paragraphs := make([]string, contracts.SearchKindDepth+1)
	for index := range paragraphs {
		line := fmt.Sprintf("Passage %04d of the long document. ", index)
		paragraphs[index] = strings.Repeat(line, 1+windowChars/len(line))[:windowChars]
	}
	long := uploadSearchDocument(t, w.handler, w.issue, "long.md", strings.Join(paragraphs, "\n\n")+"\n")
	short := uploadSearchDocument(t, w.handler, w.issue, "short.md", "A short note on the same subject.\n")
	windowOwedOwners(t, w.served.deps)
	windows := windowTexts(t, w.database, "document_block", long.ID)
	if len(windows) <= contracts.SearchKindDepth {
		t.Fatalf("the long document holds %d windows, want more than the %d items an arm keeps", len(windows), contracts.SearchKindDepth)
	}
	// Each of the long document's windows has a vector of its own, a hair apart from the next and
	// every one nearer the query than the short document's 0.5, so the exact order has one total
	// order.
	for index, id := range slices.Sorted(maps.Keys(windows)) {
		w.embedder.vectors[windows[id]] = angledVector(0.9-float64(index)*0.0001, 10+index)
	}
	embedWindowsAs(t, w.database, w.embedder, "document_block", short.ID, angledVector(0.5, 3))
	// The index goes before the vectors are written, so none of them is inserted into a graph the
	// test never reads.
	if _, err := w.database.Pool.Exec(t.Context(), `drop index embeddings_cosine`); err != nil {
		t.Fatalf("drop embeddings_cosine, so the document arm reads an exact order: %v", err)
	}
	processAllPending(t, w.database, w.embedder)
	cut := w.cut(t)
	w.fill(t, cut)

	if words := w.searchAt(t, keywords(searchAtCutQuery), cut); len(words.Results) != 0 {
		t.Fatalf("the keyword search at the cut answers %+v, want nothing: each hit below must be the meaning arm's", words.Results)
	}
	at := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut answered degraded %q: its meaning arms did not run", at.Degraded)
	}
	for _, document := range []model.Artifact{long, short} {
		if at.hit("document", document.ID) == nil {
			t.Errorf("the search at the cut misses the document %s (%s): it answers %v", document.Name, document.ID, searchResultKeys(at.Results))
		}
	}
}

// TestAPastTimeDocumentMeaningSearchReadsItsNewestVersionsDate: at a cut, the document arm reads
// a document's updated_since date from its newest version, the one that stood at the cut. Of two
// documents embedded near the query, both written before a mark, one gets a second version after
// the mark; a meaning search at a cut after both narrowed by updated_since at the mark finds that
// document, whose first version is older than the mark, and not the other, whose one version is.
// The same search without updated_since finds both, so the other's absence is the filter's.
func TestAPastTimeDocumentMeaningSearchReadsItsNewestVersionsDate(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASVD", "Versioned notes", "Body text.")
	owner := "/api/v1/issues/" + w.issue
	revised := asOfUpload(t, w.handler, owner, "revised.md", "# Revised\n\nThe first draft of the tide table.\n")
	kept := asOfUpload(t, w.handler, owner, "kept.md", "# Kept\n\nThe only draft of the current chart.\n")
	mark := w.cut(t)
	awaitDatabasePast(t, w.database, mark.Time())
	if again := asOfUpload(t, w.handler, owner, "revised.md", "# Revised\n\nThe second draft of the tide table.\n"); again.ID != revised.ID {
		t.Fatalf("the second upload of revised.md wrote the document %s, want a version of %s", again.ID, revised.ID)
	}
	windowOwedOwners(t, w.served.deps)
	embedWindowsAs(t, w.database, w.embedder, "document_block", revised.ID, angledVector(0.9, 2))
	embedWindowsAs(t, w.database, w.embedder, "document_block", kept.ID, angledVector(0.85, 3))
	processAllPending(t, w.database, w.embedder)
	var versions int
	if err := w.database.Pool.QueryRow(t.Context(), `
		select count(*) from artifact_versions where artifact_id = $1::uuid and created_at < $2 and number = 1`,
		revised.ID, mark.Time()).Scan(&versions); err != nil || versions != 1 {
		t.Fatalf("revised.md's first version is older than the mark %s: %d rows (%v), want 1", mark, versions, err)
	}
	cut := w.cut(t)
	w.fill(t, cut)

	every := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if every.Degraded != "" || every.hit("document", revised.ID) == nil || every.hit("document", kept.ID) == nil {
		t.Fatalf("the search at the cut, with no updated_since, answers %+v, degraded %q, want both documents by meaning", every.Results, every.Degraded)
	}
	since := url.Values{"q": {searchAtCutQuery}, "updated_since": {mark.Time().UTC().Format(time.RFC3339Nano)}}
	at := w.searchAt(t, since, cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut answered degraded %q: its meaning arms did not run", at.Degraded)
	}
	if at.hit("document", revised.ID) == nil {
		t.Errorf("the search at the cut since the mark misses revised.md, whose newest version is after the mark: %+v", at.Results)
	}
	if at.hit("document", kept.ID) != nil {
		t.Errorf("the search at the cut since the mark finds kept.md, whose one version is older than the mark: %+v", at.Results)
	}
}

// presentMeaningReadKinds are the windows a meaning statement of the present may read: the
// window kind of each arm the present keeps, every kind but searchMeaningUnindexedKinds'.
var presentMeaningReadKinds = func() []string {
	var kinds []string
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		kinds = append(kinds, searchMeaningArmKinds[kind])
	}
	return kinds
}()

// embeddingsKindBounds matches each form a plan or an index predicate writes a bound on
// embeddings.kind in, as the whole of one operand: one kind (`kind = 'issue'::text`), a list
// (`kind = ANY (ARRAY['issue'::text, ...])` as pg_get_expr writes it, or `kind = ANY
// ('{issue,...}'::text[])` as EXPLAIN does), and the anchored alternation migration
// 20261118011208 and its kin index by. The column may carry its relation's alias (`e.kind`).
var embeddingsKindBounds = []*regexp.Regexp{
	regexp.MustCompile(`^(?:[a-z_]+\.)?kind = '([a-z_]+)'::text$`),
	regexp.MustCompile(`^(?:[a-z_]+\.)?kind = ANY \(ARRAY\[([^\]]*)\]\)$`),
	regexp.MustCompile(`^(?:[a-z_]+\.)?kind = ANY \('\{([^}]*)\}'::text\[\]\)$`),
	regexp.MustCompile(`^(?:[a-z_]+\.)?kind ~ '\^\(([a-z_|]+)\)\$'::text$`),
}

// embeddingsKindsBound is the kinds expression lets a read of embeddings reach, and false where
// it bounds the kind nowhere. expression is read as PostgreSQL writes a condition, an operand of
// an AND or an OR in parentheses of its own, and an OR read before an AND, as SQL binds them: an
// OR reaches the kinds any of its operands reaches, and every kind where one of them bounds none;
// an AND reaches the kinds every operand that bounds the kind reaches; and an operand that is
// none of embeddingsKindBounds' forms, a NOT among them, bounds none.
func embeddingsKindsBound(expression string) ([]string, bool) {
	expression = strings.TrimSpace(expression)
	for {
		inner, wrapped := embeddingsParenthesised(expression)
		if !wrapped {
			break
		}
		expression = inner
	}
	if operands := embeddingsOperands(expression, " OR "); len(operands) > 1 {
		var kinds []string
		for _, operand := range operands {
			these, bound := embeddingsKindsBound(operand)
			if !bound {
				return nil, false
			}
			for _, kind := range these {
				if !slices.Contains(kinds, kind) {
					kinds = append(kinds, kind)
				}
			}
		}
		return kinds, true
	}
	if operands := embeddingsOperands(expression, " AND "); len(operands) > 1 {
		var kinds []string
		bound := false
		for _, operand := range operands {
			these, operandBound := embeddingsKindsBound(operand)
			switch {
			case !operandBound:
			case !bound:
				kinds, bound = these, true
			default:
				kinds = slices.DeleteFunc(kinds, func(kind string) bool { return !slices.Contains(these, kind) })
			}
		}
		return kinds, bound
	}
	for _, pattern := range embeddingsKindBounds {
		if match := pattern.FindStringSubmatch(expression); match != nil {
			var kinds []string
			for _, item := range strings.FieldsFunc(match[1], func(r rune) bool { return r == ',' || r == '|' }) {
				kinds = append(kinds, strings.Trim(strings.TrimSuffix(strings.TrimSpace(item), "::text"), "'"))
			}
			return kinds, true
		}
	}
	return nil, false
}

// embeddingsParenthesised is expression without the parentheses around the whole of it, and
// false where none are: where its first parenthesis closes before its end, or it opens with none.
func embeddingsParenthesised(expression string) (string, bool) {
	if !strings.HasPrefix(expression, "(") {
		return expression, false
	}
	depth, quoted := 0, false
	for at, r := range expression {
		switch {
		case r == '\'':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth == 0 {
				if at != len(expression)-1 {
					return expression, false
				}
				return strings.TrimSpace(expression[1:at]), true
			}
		}
	}
	return expression, false
}

// embeddingsOperands is expression split at each operator that stands outside every parenthesis
// and string literal of it, and expression alone where none does.
func embeddingsOperands(expression, operator string) []string {
	var operands []string
	depth, quoted, start := 0, false, 0
	for at := 0; at < len(expression); at++ {
		switch character := expression[at]; {
		case character == '\'':
			quoted = !quoted
		case quoted:
		case character == '(':
			depth++
		case character == ')':
			depth--
		case depth == 0 && strings.HasPrefix(expression[at:], operator):
			operands = append(operands, expression[start:at])
			start = at + len(operator)
			at = start - 1
		}
	}
	return append(operands, expression[start:])
}

// embeddingsConjunction is the AND of every condition of conditions that is not empty, each in
// parentheses of its own, as embeddingsKindsBound reads one.
func embeddingsConjunction(conditions ...string) string {
	var operands []string
	for _, condition := range conditions {
		if condition != "" {
			operands = append(operands, "("+condition+")")
		}
	}
	return strings.Join(operands, " AND ")
}

// bitmapCondition is the condition the bitmap at holds rows by: a Bitmap Index Scan's index
// condition and its index's predicate, a BitmapAnd's children's conditions ANDed and a
// BitmapOr's ORed, each child in parentheses of its own so that a child bounding no kind leaves
// an OR unbounded.
func (tree searchPlanTree) bitmapCondition(t *testing.T, at int, catalog *planIndexCatalog) string {
	t.Helper()
	node := tree.nodes[at]
	if node.Type == "Bitmap Index Scan" {
		return embeddingsConjunction(node.IndexCond, catalog.predicate(t, node.Index))
	}
	var children []string
	for _, child := range tree.children[at] {
		children = append(children, "("+tree.bitmapCondition(t, child, catalog)+")")
	}
	operator := " AND "
	if node.Type == "BitmapOr" {
		operator = " OR "
	}
	return strings.Join(children, operator)
}

// presentMeaningReadProblems is every read of embeddings in tree that hands up windows of a kind
// outside presentMeaningReadKinds, or of every kind, one line each, and the kinds each read of
// embeddings hands up. What a read hands up is what its index's predicate and every condition it
// tests leave of embeddings.kind - its index condition, its recheck and its filter, and for a
// Bitmap Heap Scan the bitmap under it (bitmapCondition) - and a read testing no kind, a
// sequential scan among them, hands up every kind. Which index a read of the issue, ask or
// message arm walks is the planner's choice, which a fixture this small does not settle
// (searchMeaningIssueArm): on it, the ask and message arms walk embeddings_cosine under their
// kind's filter.
func presentMeaningReadProblems(t *testing.T, tree searchPlanTree, catalog *planIndexCatalog) (problems, tested []string) {
	t.Helper()
	for at, node := range tree.nodes {
		if !tree.physicalScanOf(t, at, "embeddings", catalog) {
			continue
		}
		bounds := []string{node.IndexCond, node.RecheckCond, node.Filter}
		if node.Index != "" {
			bounds = append(bounds, catalog.predicate(t, node.Index))
		}
		if node.Type == "Bitmap Heap Scan" {
			for _, child := range tree.children[at] {
				if slices.Contains([]string{"Bitmap Index Scan", "BitmapAnd", "BitmapOr"}, tree.nodes[child].Type) {
					bounds = append(bounds, tree.bitmapCondition(t, child, catalog))
				}
			}
		}
		kinds, bound := embeddingsKindsBound(embeddingsConjunction(bounds...))
		tested = append(tested, kinds...)
		if bound && !slices.ContainsFunc(kinds, func(kind string) bool { return !slices.Contains(presentMeaningReadKinds, kind) }) {
			continue
		}
		reach := "every kind"
		if bound {
			reach = strings.Join(kinds, ", ")
		}
		problems = append(problems, fmt.Sprintf("%s hands up windows of %s (index condition %q, filter %q)", node, reach, node.IndexCond, node.Filter))
	}
	return problems, tested
}

// TestNoMeaningStatementOfThePresentReadsACommentOrDocumentWindow holds each meaning statement of
// the present - search's seven forms (meaningEvery, meaningScoped, meaningJoined, their several
// forms and the joined forms naming a date window's end) in each set of kinds that has a meaning
// arm (searchKinds.readsMeaning), and the related-item check's six - to reading no comment or
// document window: in the generic plan a prepared statement settles on and in the plan with the
// values its caller binds, each scan of embeddings hands up windows of the issue, the ask or the
// message alone (presentMeaningReadProblems). A set of kinds with no meaning arm holds no meaning
// text (searchKinds.statements), which the test holds too.
//
// The control is main's meaningEvery at 497581c7 (mainAt4975Statements), whose document and
// comment arms read embeddings: the check fails it, and the kinds its reads hand up hold both
// comment_block and document_block, so a check that could not see either arm's read would fail
// the control.
func TestNoMeaningStatementOfThePresentReadsACommentOrDocumentWindow(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	ctx := context.Background()
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	catalog := newPlanIndexCatalog(fixture.database)

	until := time.Now().Add(time.Hour)
	// The frozen main control takes the pre-BM25 arguments. Live statements take the BM25 read's
	// answer through the same builder runMeaningSearch uses, for the exact set and scope tested.
	controlArguments := mainAt4975Arguments(searchMeaningQueryArguments(
		searchParameters{text: documentSearchWord, limit: searchDefaultLimit, viewer: everyProjectViewer}, queryVector(), fixture.embedder.Identity()), true)

	type statement struct {
		name, text string
		arguments  []any
	}
	var statements []statement
	named := map[string]bool{}
	add := func(name, text string, arguments []any) {
		if !named[text] {
			named[text] = true
			statements = append(statements, statement{name, text, arguments})
		}
	}
	for set := range searchKinds(len(searchStatementsByKinds)) {
		own := set.statements()
		if !set.readsMeaning() {
			if texts := [...]string{own.meaningEvery, own.meaningScoped, own.meaningJoined, own.meaningSeveral,
				own.meaningSeveralJoined, own.meaningJoinedUntil, own.meaningSeveralJoinedUntil}; texts != [7]string{} {
				t.Errorf("set %d ranks %v, which has no meaning arm, and holds meaning texts", set, searchKindsAsked(set))
			}
			continue
		}
		arguments := func(project string, projects []string, end *time.Time) []any {
			subject := searchParameters{text: documentSearchWord, project: project, projects: projects, until: end, limit: searchDefaultLimit, kinds: set, viewer: everyProjectViewer}
			return presentMeaningArguments(t, ctx, fixture.database, subject, queryVector(), fixture.embedder.Identity())
		}
		every, one := arguments("", nil, nil), arguments(fixture.project, nil, nil)
		several := arguments("", []string{fixture.project, "OPS"}, nil)
		oneUntil := arguments(fixture.project, nil, &until)
		severalUntil := arguments("", []string{fixture.project, "OPS"}, &until)
		for _, form := range []struct {
			field, text string
			arguments   []any
		}{
			{"meaningEvery", own.meaningEvery, every},
			{"meaningScoped", own.meaningScoped, one},
			{"meaningJoined", own.meaningJoined, one},
			{"meaningSeveral", own.meaningSeveral, several},
			{"meaningSeveralJoined", own.meaningSeveralJoined, several},
			{"meaningJoinedUntil", own.meaningJoinedUntil, oneUntil},
			{"meaningSeveralJoinedUntil", own.meaningSeveralJoinedUntil, severalUntil},
		} {
			add(searchSetStatementName(set, form.field), form.text, form.arguments)
		}
	}
	// The related-item check's six, bound as relatedSearch binds them over this fixture: search's
	// eight with the check's own depth, the meaning stage's three, the chosen lexemes and their idf,
	// the owners an excluding statement leaves out, and the acting credential.
	related := func(project string, excluding bool) []any {
		_, bound := fixture.relatedArgumentsFor(project)
		if excluding {
			bound = append(bound, []string{"issue:" + fixture.issueKey})
		}
		return append(bound, documentSearchSeen()...)
	}
	add("relatedMeaningQuery", relatedMeaningQuery, related("", false))
	add("relatedMeaningScopedQuery", relatedMeaningScopedQuery, related(fixture.project, false))
	add("relatedMeaningJoinedQuery", relatedMeaningJoinedQuery, related(fixture.project, false))
	add("relatedMeaningExcludingQuery", relatedMeaningExcludingQuery, related("", true))
	add("relatedMeaningScopedExcludingQuery", relatedMeaningScopedExcludingQuery, related(fixture.project, true))
	add("relatedMeaningJoinedExcludingQuery", relatedMeaningJoinedExcludingQuery, related(fixture.project, true))
	// Four sets have no meaning arm: those ranking documents, comments, both, or nothing.
	if want := (len(searchStatementsByKinds)-4)*7 + 6; len(statements) != want {
		t.Fatalf("the present has %d distinct meaning statements, want %d: two forms share a text, or a form is missing", len(statements), want)
	}

	for index, statement := range statements {
		t.Run(statement.name, func(t *testing.T) {
			for _, plan := range searchStatementPlans(t, connection, fmt.Sprintf("present_meaning_reads_%d", index), statement.text, statement.arguments) {
				problems, _ := presentMeaningReadProblems(t, newSearchPlanTree(t, plan.plan), catalog)
				for _, problem := range problems {
					t.Errorf("%s, %s plan: %s", statement.name, plan.mode, problem)
				}
			}
		})
	}

	control := mainAt4975Statements(0).meaningEvery
	for _, plan := range searchStatementPlans(t, connection, "present_meaning_reads_control", control, controlArguments) {
		problems, tested := presentMeaningReadProblems(t, newSearchPlanTree(t, plan.plan), catalog)
		explaintest.RequireControlFails(t, "main's meaningEvery at 497581c7, "+plan.mode+" plan", "the control",
			"a statement that reads comment or document windows from one that does not", plan.plan, func(tb testing.TB) {
				for _, problem := range problems {
					tb.Errorf("%s", problem)
				}
			})
		for _, kind := range []string{"comment_block", "document_block"} {
			if !slices.Contains(tested, kind) {
				t.Errorf("main's meaningEvery at 497581c7, %s plan: no read of embeddings names %s, so the check never saw that arm", plan.mode, kind)
			}
		}
	}
}

// The bounds a plan and an index predicate write on embeddings.kind read as the kinds they let a
// read reach (embeddingsKindsBound), and an expression bounding no kind reads as unbounded. An OR
// reaches what any of its operands reaches, and every kind where one of them bounds none, so the
// OR of the issue's kind and the document's reads as both, which a reading that intersected every
// equality it met, the AND's reading, would take for no kind at all and so for a safe read.
func TestEmbeddingsKindsBoundReadsEachFormOfABound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		expression string
		kinds      []string
		bound      bool
	}{
		{"(kind = 'issue'::text)", []string{"issue"}, true},
		{"(e.kind = 'issue'::text)", []string{"issue"}, true},
		{"((kind = 'issue'::text) AND (embedding IS NOT NULL))", []string{"issue"}, true},
		{"(kind = ANY (ARRAY['issue'::text, 'document_block'::text, 'comment_block'::text]))",
			[]string{"issue", "document_block", "comment_block"}, true},
		{"(kind = ANY ('{ask_part,message_block}'::text[]))", []string{"ask_part", "message_block"}, true},
		{"(kind ~ '^(document_block|comment_block|message_block|ask_part)$'::text)",
			[]string{"document_block", "comment_block", "message_block", "ask_part"}, true},
		{"(kind = ANY (ARRAY['issue'::text, 'document_block'::text])) AND (kind = 'issue'::text)", []string{"issue"}, true},
		{"((kind = 'issue'::text) OR (kind = 'document_block'::text))", []string{"issue", "document_block"}, true},
		{"((kind = 'issue'::text) OR (embedding IS NOT NULL))", nil, false},
		{"((kind = ANY (ARRAY['issue'::text, 'document_block'::text])) AND ((kind = 'issue'::text) OR (kind = 'ask_part'::text)))",
			[]string{"issue"}, true},
		{"((kind = 'issue'::text) AND ((kind = 'document_block'::text) OR (embedding IS NOT NULL)))", []string{"issue"}, true},
		{"(NOT (kind = 'issue'::text))", nil, false},
		{"(kind <> 'issue'::text)", nil, false},
		{"((kind)::text = 'issue'::text)", nil, false},
		{"(embedding IS NOT NULL)", nil, false},
		{"", nil, false},
	} {
		kinds, bound := embeddingsKindsBound(row.expression)
		if bound != row.bound || !slices.Equal(kinds, row.kinds) {
			t.Errorf("embeddingsKindsBound(%q) = %v, %t, want %v, %t", row.expression, kinds, bound, row.kinds, row.bound)
		}
	}
}

// A Bitmap Heap Scan of embeddings hands up what the bitmap under it holds (bitmapCondition): a
// BitmapOr of a scan of the issue's kind and one of the document's hands up both, which
// presentMeaningReadProblems names, and a BitmapAnd of a scan of the issue's and the document's
// kinds and one of the issue's alone hands up the issue's, which it does not. Neither heap scan
// rechecks or filters the kind, so the bitmap is all that bounds it.
func TestPresentMeaningReadProblemsReadsTheBitmapUnderAHeapScan(t *testing.T) {
	t.Parallel()
	catalog := &planIndexCatalog{read: map[string][3]string{
		"embeddings_issue_kind":    {"embeddings", "btree", ""},
		"embeddings_kinds":         {"embeddings", "btree", ""},
		"embeddings_document_kind": {"embeddings", "btree", ""},
	}}
	heap := func(bitmap, first, firstCond, second, secondCond string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"Node Type": "Bitmap Heap Scan", "Relation Name": "embeddings", "Plans": [
			{"Node Type": %q, "Parent Relationship": "Outer", "Plans": [
				{"Node Type": "Bitmap Index Scan", "Parent Relationship": "Member", "Index Name": %q, "Index Cond": %q},
				{"Node Type": "Bitmap Index Scan", "Parent Relationship": "Member", "Index Name": %q, "Index Cond": %q}]}]}`,
			bitmap, first, firstCond, second, secondCond))
	}
	for _, row := range []struct {
		name     string
		plan     json.RawMessage
		problems int
		tested   []string
	}{
		{"a BitmapOr of the issue's kind and the document's",
			heap("BitmapOr", "embeddings_issue_kind", "(kind = 'issue'::text)", "embeddings_document_kind", "(kind = 'document_block'::text)"),
			1, []string{"issue", "document_block"}},
		{"a BitmapAnd of the issue's and the document's kinds and the issue's alone",
			heap("BitmapAnd", "embeddings_kinds", "(kind = ANY ('{issue,document_block}'::text[]))", "embeddings_issue_kind", "(kind = 'issue'::text)"),
			0, []string{"issue"}},
	} {
		problems, tested := presentMeaningReadProblems(t, newSearchPlanTree(t, row.plan), catalog)
		if len(problems) != row.problems || !slices.Equal(tested, row.tested) {
			t.Errorf("%s: problems %v, kinds handed up %v, want %d problems and %v", row.name, problems, tested, row.problems, row.tested)
		}
	}
}
