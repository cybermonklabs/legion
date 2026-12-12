package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The meaning statements of the present leave out the document and comment arms
// (searchMeaningUnindexedKinds), and read the windows of the documents and comments their keyword
// arms find, each through its owner (searchOwnWindowLegs); a search of the present naming no
// other kind takes a meaning slot only if one is free (runSearch). A search at a cut keeps both
// arms.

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
	return unindexedKindsAnswerOf(t, target, serveSearch(handler, searchAs(target, "alice", "")))
}

// unindexedKindsAnswerOf is the answer response gives to target, which must be 200.
func unindexedKindsAnswerOf(t *testing.T, target string, response *httptest.ResponseRecorder) unindexedKindsAnswer {
	t.Helper()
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
// documents or both and no other kind finds nothing, since none of them holds the query's word
// for its keyword arm to find, and the same search at the cut finds those kinds by meaning.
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
					t.Errorf("%s answered the %ss %v by meaning; a search of the present finds no %s by meaning alone", row.target, kind, hits, kind)
				}
			}
			w.served.detached.Wait()
			if record := oneSearchRecord(t, w.database, "id = $1::uuid", answer.record); record.Shape != row.shape {
				t.Errorf("%s ran the shape %q, want %q", row.target, record.Shape, row.shape)
			}
		})
	}
	// A search of comments alone, of documents alone and of both: at the present each finds
	// nothing, since no comment or document holds the query's word, and at the cut each finds its
	// kinds by meaning (below).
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
			t.Errorf("%s answered %v, degraded %q, want no hit and no mark: no comment or document holds its word", present, answer.hits, answer.degraded)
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

// TestASearchOfCommentsOrDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld holds runSearch's
// route for a search of the present naming comments, documents or both and no other kind while
// every meaning slot is held by a search waiting in the embedder (startHeldSearches): it takes no
// slot, waits for none, makes no embedding call, and answers its kinds' keyword hits by the keyword
// statement, unmarked, naming no block, its record naming the keyword shape. With a slot free it
// runs its meaning statement
// (TestASearchOfThePresentNamingCommentsOrDocumentsAloneRanksThemByTheirOwnWindows). The corpus is
// written through a server of its own over the same database, since an issue create runs the
// related-item check, which waits on the held server's embedder. The control is a search naming
// no kind, which has meaning arms: under the same hold it waits its server's wait in line
// (busySlotWait), then answers its keyword hits marked embedder_unavailable, with no embedding
// call and a keyword-busy record whose meaning_slot step timed out, so every slot was held.
func TestASearchOfCommentsOrDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld(t *testing.T) {
	// Not parallel: the held searches give their slots back by themselves at searchEmbedTimeout,
	// so the test must finish inside it.
	seeding := &fakeEmbedder{vectors: map[string][]float32{}}
	seed, database, _ := newTestServer(t, testServerOptions{embedder: seeding})
	corpus := seedKindSearchCorpus(t, seed, "BUSY", "Astrolabe survey")
	held := newHeldSearchEmbedder()
	held.pass, held.vectors["astrolabe"] = "astrolabe", queryVector()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{embedder: held, store: database, slotWait: busySlotWait})
	testcleanup.Add(t, sync.OnceFunc(func() { close(held.release) }))
	startHeldSearches(t, handler, held, make(chan *httptest.ResponseRecorder, 5))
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
		select {
		case text := <-held.entered:
			t.Errorf("%s, every meaning slot held, asked the embedder for %q, want no embedding call", row.target, text)
		default:
		}
		served.detached.Wait()
		if record := oneSearchRecord(t, database, "id = $1::uuid", answer.record); record.Shape != searchShapeKeyword {
			t.Errorf("%s ran the shape %q, want %q", row.target, record.Shape, searchShapeKeyword)
		}
	}
	for _, result := range searchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment&kind=document").Results {
		if result.BlockID != nil {
			t.Errorf("the %s %s names the block %s while every slot is held, want none: its keyword statement reads no window", result.Kind, result.ID, *result.BlockID)
		}
	}
	const control = "a search naming no kind, every meaning slot held"
	busy := searchRequest(t, handler, "q=astrolabe")
	if busy.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, want 200 with its keyword hits", control, busy.Code, busy.Body)
	}
	busyID := searchIDOf(t, control, busy)
	answer := decodeBody[displaymodel.SearchResponse](t, busy)
	if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable ||
		!slices.ContainsFunc(answer.Results, func(r displaymodel.SearchResult) bool { return r.Kind == "issue" && r.ID == corpus.issueKey }) {
		t.Errorf("%s answered %+v degraded %q, want the keyword hit %s marked %q",
			control, answer.Results, answer.Degraded, corpus.issueKey, contracts.SearchDegradedEmbedderUnavailable)
	}
	requireNoEmbedding(t, held, control, "astrolabe")
	requireKeywordBusyRecord(t, served, database, control, busyID, searchOutcomeOK)
}

// TestASearchOfCommentsOrDocumentsAloneWaitsOnASlowEmbedderUnderItsSlot holds a search of the
// present naming comments alone, with a slot free and an embedder that never answers, to what any
// meaning search does (runSearch, embedQuery): it takes a meaning slot, which it holds while it
// waits, so the process's four slots still bound the embedding calls such searches make; its
// embedding ends at searchEmbedTimeout; and it answers its keyword hits marked
// embedder_unavailable, its record naming embed_timeout. The control is the search taking no slot,
// under which every slot is still free while it waits.
func TestASearchOfCommentsOrDocumentsAloneWaitsOnASlowEmbedderUnderItsSlot(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	embedder := &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){
		"astrolabe": embeddingSignals(entered),
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	corpus := seedKindSearchCorpus(t, handler, "SLOW", "Astrolabe survey")
	processAllPending(t, database, embedder)
	target := "/api/v1/search/results?q=astrolabe&kind=comment"
	answered := make(chan *httptest.ResponseRecorder, 1)
	started := time.Now()
	go func() { answered <- serveSearch(handler, searchAs(target, "alice", "")) }()
	testwait.Receive(t, "the search's embedding to start", entered)
	slots := served.meaningSearchSlots()
	if slots.shared.TryAcquire(meaningSearchLimit) {
		slots.shared.Release(meaningSearchLimit)
		t.Errorf("%s holds no meaning slot while it waits on the embedder: its embedding calls are bounded by nothing", target)
	}
	answer := unindexedKindsAnswerOf(t, target, testwait.Receive(t, "the search's answer", answered))
	if waited := time.Since(started); waited < searchEmbedTimeout {
		t.Errorf("%s answered after %v, want no sooner than the embedding's bound, %v", target, waited, searchEmbedTimeout)
	}
	if want := map[string][]string{"comment": {corpus.commentID}}; answer.degraded != contracts.SearchDegradedEmbedderUnavailable ||
		!maps.EqualFunc(answer.hits, want, slices.Equal[[]string]) {
		t.Errorf("%s answered %v, degraded %q, want %v marked %q", target, answer.hits, answer.degraded, want, contracts.SearchDegradedEmbedderUnavailable)
	}
	served.detached.Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", answer.record); deref(record.FallbackReason) != searchFallbackEmbedTimeout {
		t.Errorf("%s records the fallback reason %q, want %q", target, deref(record.FallbackReason), searchFallbackEmbedTimeout)
	}
}

// TestAPastTimeCommentHitNamesItsBestBlock: at a cut taken once its window was embedded, a comment
// of three paragraphs, embedded as one window over all three, is found by meaning, and its hit
// names the block whose own text ranks highest for the query, not the comment's first block. A
// comment's covered block is ranked on its block text (searchPageAndTailReading's
// comment_block_texts), and the query's words stand past the head of the third paragraph that a
// block's stored excerpt holds (refs.BlockExcerptRunes), so a reading of the excerpt, as a
// message's block is read, ranks no block above the first. The search is at a cut because the
// present finds no comment by meaning alone (searchMeaningUnindexedKinds).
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
// search is at a cut because the present finds no document by meaning alone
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

// presentMeaningReadKinds are the windows a meaning arm of the present may read: the window kind
// of each arm the present keeps, every kind but searchMeaningUnindexedKinds'. Document and comment
// windows are read one keyword candidate's own at a time (ownWindowReadProblem).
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
	regexp.MustCompile(`^(?:[a-z_][a-z_0-9]*\.)?kind = '([a-z_]+)'::text$`),
	regexp.MustCompile(`^(?:[a-z_][a-z_0-9]*\.)?kind = ANY \(ARRAY\[([^\]]*)\]\)$`),
	regexp.MustCompile(`^(?:[a-z_][a-z_0-9]*\.)?kind = ANY \('\{([^}]*)\}'::text\[\]\)$`),
	regexp.MustCompile(`^(?:[a-z_][a-z_0-9]*\.)?kind ~ '\^\(([a-z_|]+)\)\$'::text$`),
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
// outside presentMeaningReadKinds, or of every kind, one line each, but a read of one keyword
// candidate's own document or comment windows (ownWindowReadProblem); the kinds each read of
// embeddings hands up; and the window kinds read one candidate's own at a time. What a read hands
// up is what its index's predicate and every condition it tests leave of embeddings.kind - its
// index condition, its recheck and its filter, and for a Bitmap Heap Scan the bitmap under it
// (bitmapCondition) - and a read testing no kind, a sequential scan among them, hands up every
// kind. Which index a read of the issue, ask or message arm walks is the planner's choice, which
// a fixture this small does not settle (searchMeaningIssueArm): on it, the ask and message arms
// walk embeddings_cosine under their kind's filter.
func presentMeaningReadProblems(t *testing.T, tree searchPlanTree, catalog *planIndexCatalog) (problems, tested, owned []string) {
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
		why := ownWindowReadProblem(tree, at, kinds)
		if bound && why == "" {
			owned = append(owned, kinds...)
			continue
		}
		problems = append(problems, fmt.Sprintf("%s hands up windows of %s (index condition %q, filter %q): %s", node, reach, node.IndexCond, node.Filter, why))
	}
	return problems, tested, owned
}

// ownWindowKey matches the primary-key re-read of a window returned by dispatch_owner_windows.
// ownWindowLookupProblem holds the plan's function call to the keyword candidate's owner key,
// and requireOwnWindowLookupIndex holds its body to embeddings_window_owner.
var ownWindowKey = regexp.MustCompile(`\bid = owned_window(_[0-9]+)?\.id\b`)

// ownWindowCalls reads the owner argument of the plan's Function Call, not the statement's
// constructed text: a document's candidate id, or a comment's id with its window-owner prefix.
// The captured alias must be a scan of ranked_legs that drives this lookup.
var ownWindowCalls = map[string]*regexp.Regexp{
	refs.DocumentWindowKind:       regexp.MustCompile(`^(?:public\.)?dispatch_owner_windows\('document_block'::text, ([a-z_][a-z_0-9]*)\.id\)$`),
	refs.ItemComment.WindowKind(): regexp.MustCompile(`^(?:public\.)?dispatch_owner_windows\('comment_block'::text, \('comment/'::text \|\| ([a-z_][a-z_0-9]*)\.id\)\)$`),
}

func ownWindowLookupProblem(tree searchPlanTree, at int, kind string) string {
	if tree.functions[at] != "dispatch_owner_windows" || ownWindowCalls[kind] == nil {
		return "not a dispatch_owner_windows lookup of this window kind"
	}
	owner := ownWindowCalls[kind].FindStringSubmatch(tree.calls[at])
	if owner == nil {
		return fmt.Sprintf("its Function Call %q is not keyed on the candidate's owner", tree.calls[at])
	}
	for loop := tree.nodes[at].Parent; loop >= 0; loop = tree.nodes[loop].Parent {
		if tree.nodes[loop].Type != "Nested Loop" {
			continue
		}
		for _, child := range tree.children[loop] {
			side := explaintest.Subtree(tree.nodes, child)
			if slices.Contains(side, at) {
				continue
			}
			if slices.ContainsFunc(side, func(under int) bool {
				node := tree.nodes[under]
				return node.Type == "CTE Scan" && node.CTE == "ranked_legs" && node.Alias == owner[1]
			}) {
				return ""
			}
		}
	}
	return "its owner argument is not supplied by a driving scan of ranked_legs"
}

// ownWindowReadProblem is why the read of embeddings at at, which hands up kinds, is not a read of
// one keyword candidate's own windows, and "" where it is: it hands up document or comment
// windows alone, of one kind, by embeddings_pkey keyed on dispatch_owner_windows' answer.
// That function scan must drive the re-read, under a nested loop driven by ranked_legs,
// each list's first $7 rows (searchOwnWindowLegs).
func ownWindowReadProblem(tree searchPlanTree, at int, kinds []string) string {
	if len(kinds) != 1 || (kinds[0] != refs.DocumentWindowKind && kinds[0] != refs.ItemComment.WindowKind()) {
		return "not one kind of document or comment window"
	}
	node := tree.nodes[at]
	var keyed []explaintest.Node
	switch node.Type {
	case "Index Scan", "Index Only Scan", "Bitmap Index Scan":
		keyed = append(keyed, node)
	case "Bitmap Heap Scan":
		for _, under := range explaintest.Subtree(tree.nodes, at)[1:] {
			if child := tree.nodes[under]; child.Type == "Bitmap Index Scan" {
				keyed = append(keyed, child)
			}
		}
	}
	if len(keyed) == 0 {
		return "it reads through no index"
	}
	for _, scan := range keyed {
		if scan.Index != "embeddings_pkey" || !ownWindowKey.MatchString(scan.IndexCond) {
			return fmt.Sprintf("%s is not embeddings_pkey keyed on dispatch_owner_windows' answer", scan)
		}
	}
	lookup := false
	for loop := node.Parent; loop >= 0; loop = tree.nodes[loop].Parent {
		if tree.nodes[loop].Type != "Nested Loop" {
			continue
		}
		for _, child := range tree.children[loop] {
			side := explaintest.Subtree(tree.nodes, child)
			if slices.Contains(side, at) {
				continue
			}
			if slices.ContainsFunc(side, func(under int) bool {
				if tree.nodes[under].Type != "Function Scan" || tree.functions[under] != "dispatch_owner_windows" {
					return false
				}
				lookup = true
				return ownWindowLookupProblem(tree, under, kinds[0]) == ""
			}) {
				return ""
			}
		}
	}
	if !lookup {
		return "its primary-key read is driven by no dispatch_owner_windows lookup"
	}
	return "its nested loop is driven by no scan of ranked_legs, the keyword candidates"
}

// requireOwnWindowLookupIndex explains the reused lookup's catalog body as its owner runs it.
// A primary-key re-read alone proves no owner-bounded lookup: the body must still read
// embeddings_window_owner with both the kind and the owner key as index conditions.
func requireOwnWindowLookupIndex(t *testing.T, database *store.Store, kind string) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var owner string
	if err := tx.QueryRow(ctx, `select split_part(id, '#', 1) from embeddings where kind = $1 limit 1`, kind).Scan(&owner); err != nil {
		t.Fatalf("find a %s window for the owner lookup's plan: %v", kind, err)
	}
	plan := explaintest.OnePlan(t, lookupBodyExplained(t, tx, "dispatch_owner_windows", []any{kind, owner}))
	scans := explaintest.IndexScans(t, plan)
	if len(scans) == 0 || explaintest.SeqScansRelation(t, plan, "embeddings") {
		t.Fatalf("dispatch_owner_windows reads %s through no index:\n%s", kind, explaintest.Outline(t, plan))
	}
	for _, scan := range scans {
		if scan.Index != "embeddings_window_owner" || !strings.Contains(scan.Cond, "kind") || !strings.Contains(scan.Cond, "split_part") {
			t.Errorf("dispatch_owner_windows reads %s through %s with condition %q, want embeddings_window_owner keyed by kind and owner",
				kind, scan, scan.Cond)
		}
	}
}

// searchOwnWindowCandidates is the CTE every own-window read of searchOwnWindowLegs is driven by,
// as the statement writes it: each list's first $7 rows.
const searchOwnWindowCandidates = "ranked_legs as (\n  select * from ranked where pos <= $7\n)"

// TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner holds each meaning statement
// of the present (presentMeaningStatements) - search's seven forms in each set of kinds, and the
// related-item check's six, each bound as its caller binds it - to reading no comment or document
// window but the windows of the documents and comments its keyword arms keep, one candidate's own
// at a time: in the generic plan a prepared statement settles on and in the plan with the values
// its caller binds, each scan of embeddings
// hands up windows of the issue, the ask or the message alone, or is a primary-key re-read
// of dispatch_owner_windows' answer driven by ranked_legs, each list's first $7 rows
// (presentMeaningReadProblems, ownWindowReadProblem). The lookup is keyed on the candidate's
// owner key and its body must read embeddings_window_owner (requireOwnWindowLookupIndex).
// The statement's text bounds its candidates by pos (searchOwnWindowCandidates).
// Each plan of a statement whose set ranks documents reads document windows so, and comments
// comment windows, so the check is never
// held over a plan with no such read. A set that ranks documents or comments alone builds one text
// for the three meaning forms of one project form, and one for the two of several
// (searchOwnWindowLegs reads no project scope). The fixture holds thousands of windows of each of
// those two kinds (growOwnWindows), so a read of every window of a kind costs its planner more
// than a read of one owner's, as it does on production's corpus: over the few windows of
// newDocumentSearchFixture alone, a scan of embeddings_kind_project under the kind's condition
// costs the same as the owner's and the plan says nothing of the statement.
//
// The controls are main's meaningEvery at 497581c7 (mainAt4975Statements), whose document and
// comment arms read every window of their kinds through embeddings_cosine, and this build's
// meaningEvery with each own-window read's owner key written as a pattern (ownWindowScanControl),
// which reads every window of the kind: the check fails both, and the kinds main's reads hand up
// hold both comment_block and document_block, so a check that could not see either arm's read would
// fail the control.
func TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	growOwnWindows(t, fixture.database, fixture.embedder.Identity())
	for _, kind := range []string{refs.DocumentWindowKind, refs.ItemComment.WindowKind()} {
		requireOwnWindowLookupIndex(t, fixture.database, kind)
	}
	ctx := context.Background()
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	catalog := newPlanIndexCatalog(fixture.database)

	until := time.Now().Add(time.Hour)
	// Each meaning statement of the present takes the BM25 read's answer for its own set and scope,
	// bound as runMeaningSearch binds it (presentMeaningArguments). main's meaningEvery at 497581c7
	// takes main's own arguments, read before the BM25 read existed (mainAt4975Arguments).
	arguments := func(set searchKinds, project string, projects []string, end *time.Time) []any {
		subject := searchParameters{text: documentSearchWord, project: project, projects: projects, until: end, limit: searchDefaultLimit, kinds: set, viewer: everyProjectViewer}
		return presentMeaningArguments(t, ctx, fixture.database, subject, queryVector(), fixture.embedder.Identity())
	}
	controlArguments := mainAt4975Arguments(searchMeaningQueryArguments(
		searchParameters{text: documentSearchWord, limit: searchDefaultLimit, viewer: everyProjectViewer}, queryVector(), fixture.embedder.Identity()), true)

	argumentsFor := func(binding presentMeaningBinding, set searchKinds) []any {
		switch binding {
		case presentMeaningEvery:
			return arguments(set, "", nil, nil)
		case presentMeaningOne:
			return arguments(set, fixture.project, nil, nil)
		case presentMeaningSeveral:
			return arguments(set, "", []string{fixture.project, "OPS"}, nil)
		case presentMeaningOneUntil:
			return arguments(set, fixture.project, nil, &until)
		case presentMeaningSeveralUntil:
			return arguments(set, "", []string{fixture.project, "OPS"}, &until)
		}
		// The related-item check's six, bound as relatedSearch binds them over this fixture:
		// search's eight with the check's own depth, the meaning stage's three, the chosen lexemes
		// and their idf, the owners an excluding statement leaves out, and the acting credential.
		project := ""
		if binding == presentMeaningRelatedScoped || binding == presentMeaningRelatedScopedExcluding {
			project = fixture.project
		}
		_, bound := fixture.relatedArgumentsFor(project)
		if binding == presentMeaningRelatedExcluding || binding == presentMeaningRelatedScopedExcluding {
			bound = append(bound, []string{"issue:" + fixture.issueKey})
		}
		return append(bound, documentSearchSeen()...)
	}
	// owns is the window kinds a statement must read through their owners: those of the document
	// and comment kinds its set ranks.
	ownsOf := func(set searchKinds) []string {
		var owns []string
		if set&(1<<searchDocumentKind) == 0 {
			owns = append(owns, refs.DocumentWindowKind)
		}
		if set&(1<<searchCommentKind) == 0 {
			owns = append(owns, refs.ItemComment.WindowKind())
		}
		return owns
	}
	statements := presentMeaningStatements(t)

	for index, statement := range statements {
		owns := ownsOf(statement.kinds)
		t.Run(statement.name, func(t *testing.T) {
			if strings.Contains(statement.text, "ranked_legs as (") != (len(owns) > 0) ||
				len(owns) > 0 && !strings.Contains(statement.text, searchOwnWindowCandidates) {
				t.Fatalf("%s reads own windows %t for the kinds %v, and its candidates are not %q", statement.name,
					strings.Contains(statement.text, "ranked_legs as ("), owns, searchOwnWindowCandidates)
			}
			for _, plan := range searchStatementPlans(t, connection, fmt.Sprintf("present_meaning_reads_%d", index), statement.text, argumentsFor(statement.binding, statement.set)) {
				tree := newSearchPlanTree(t, plan.plan)
				for _, kind := range owns {
					lookups := 0
					for at, function := range tree.functions {
						if function != "dispatch_owner_windows" || !strings.Contains(tree.calls[at], "'"+kind+"'::text") {
							continue
						}
						lookups++
						if why := ownWindowLookupProblem(tree, at, kind); why != "" {
							t.Errorf("%s, %s plan: %s: %s", statement.name, plan.mode, tree.calls[at], why)
						}
					}
					if lookups != 3 {
						t.Errorf("%s, %s plan: %d %s owner lookups, want both counts and the nearest-window read",
							statement.name, plan.mode, lookups, kind)
					}
				}
				problems, _, owned := presentMeaningReadProblems(t, tree, catalog)
				for _, problem := range problems {
					t.Errorf("%s, %s plan: %s", statement.name, plan.mode, problem)
				}
				for _, kind := range owns {
					if !slices.Contains(owned, kind) {
						t.Errorf("%s, %s plan: no read of %s windows through their owner, so the check saw none:\n%s",
							statement.name, plan.mode, kind, explaintest.Outline(t, plan.plan))
					}
				}
			}
		})
	}

	controls := []struct {
		name, text string
		args       []any
	}{
		{"main's meaningEvery at 497581c7", mainAt4975Statements(0).meaningEvery, controlArguments},
		{"this build's meaningEvery reading every window of each kind", ownWindowScanControl(searchKinds(0).statements().meaningEvery), argumentsFor(presentMeaningEvery, 0)},
	}
	for index, control := range controls {
		for _, plan := range searchStatementPlans(t, connection, fmt.Sprintf("present_meaning_reads_control_%d", index), control.text, control.args) {
			problems, tested, _ := presentMeaningReadProblems(t, newSearchPlanTree(t, plan.plan), catalog)
			explaintest.RequireControlFails(t, control.name+", "+plan.mode+" plan", "the control",
				"a statement that reads every comment or document window from one that reads its candidates' own", plan.plan, func(tb testing.TB) {
					for _, problem := range problems {
						tb.Errorf("%s", problem)
					}
				})
			for _, kind := range []string{"comment_block", "document_block"} {
				if !slices.Contains(tested, kind) {
					t.Errorf("%s, %s plan: no read of embeddings names %s, so the check never saw that arm", control.name, plan.mode, kind)
				}
			}
		}
	}
}

// presentMeaningBinding is how a meaning statement of the present binds its project scope and date
// window: search's forms by the project form and end they read, the related-item check's by
// whether it is scoped to one project and leaves owners out. A test attaches each one's arguments.
type presentMeaningBinding int

const (
	presentMeaningEvery presentMeaningBinding = iota
	presentMeaningOne
	presentMeaningSeveral
	presentMeaningOneUntil
	presentMeaningSeveralUntil
	presentMeaningRelated
	presentMeaningRelatedScoped
	presentMeaningRelatedExcluding
	presentMeaningRelatedScopedExcluding
)

// presentMeaningStatement is one meaning statement of the present: its name, its text, the set of
// kinds it was built for (searchKinds.statements), the kinds that set ranks (every kind for the
// related-item check's) and how it binds its arguments.
type presentMeaningStatement struct {
	name, text string
	set, kinds searchKinds
	binding    presentMeaningBinding
}

// presentMeaningStatements is every distinct meaning statement of the present, named by the first
// form that builds its text: search's seven forms (meaningEvery, meaningScoped, meaningJoined, their
// several forms and the joined forms naming a date window's end) in each set of kinds, and the
// related-item check's six. TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner and
// TestNoKindIsBothAMeaningArmAndAnOwnWindowLeg read this one list. It fails t unless the list holds
// as many distinct texts as the forms build: three sets have no meaning arm - those ranking
// documents, comments or both - and build four texts for their seven forms (searchOwnWindowLegs
// reads no project scope), so a form two texts share, or a form missing, is caught here.
func presentMeaningStatements(t *testing.T) []presentMeaningStatement {
	t.Helper()
	var statements []presentMeaningStatement
	named := map[string]bool{}
	add := func(statement presentMeaningStatement) {
		if !named[statement.text] {
			named[statement.text] = true
			statements = append(statements, statement)
		}
	}
	for set := range searchKinds(len(searchStatementsByKinds)) {
		own := set.statements()
		for _, form := range []struct {
			field, text string
			binding     presentMeaningBinding
		}{
			{"meaningEvery", own.meaningEvery, presentMeaningEvery},
			{"meaningScoped", own.meaningScoped, presentMeaningOne},
			{"meaningJoined", own.meaningJoined, presentMeaningOne},
			{"meaningSeveral", own.meaningSeveral, presentMeaningSeveral},
			{"meaningSeveralJoined", own.meaningSeveralJoined, presentMeaningSeveral},
			{"meaningJoinedUntil", own.meaningJoinedUntil, presentMeaningOneUntil},
			{"meaningSeveralJoinedUntil", own.meaningSeveralJoinedUntil, presentMeaningSeveralUntil},
		} {
			add(presentMeaningStatement{searchSetStatementName(set, form.field), form.text, set, set.candidateKinds(), form.binding})
		}
	}
	for _, related := range []presentMeaningStatement{
		{"relatedMeaningQuery", relatedMeaningQuery, 0, 0, presentMeaningRelated},
		{"relatedMeaningScopedQuery", relatedMeaningScopedQuery, 0, 0, presentMeaningRelatedScoped},
		{"relatedMeaningJoinedQuery", relatedMeaningJoinedQuery, 0, 0, presentMeaningRelatedScoped},
		{"relatedMeaningExcludingQuery", relatedMeaningExcludingQuery, 0, 0, presentMeaningRelatedExcluding},
		{"relatedMeaningScopedExcludingQuery", relatedMeaningScopedExcludingQuery, 0, 0, presentMeaningRelatedScopedExcluding},
		{"relatedMeaningJoinedExcludingQuery", relatedMeaningJoinedExcludingQuery, 0, 0, presentMeaningRelatedScopedExcluding},
	} {
		add(related)
	}
	if want := (len(searchStatementsByKinds)-3)*7 + 3*4 + 6; len(statements) != want {
		t.Fatalf("the present has %d distinct meaning statements, want %d: two forms share a text, or a form is missing", len(statements), want)
	}
	return statements
}

// ownWindowsGrown is how many windows growOwnWindows writes of each of the document and comment
// window kinds.
const ownWindowsGrown = 5000

// growOwnWindows adds ownWindowsGrown document windows and as many comment windows to database's
// embeddings, each of an owner of its own that no document or comment is, settled at identity with
// no vector, and analyzes the table, so its planner prices a read of every window of either kind
// at thousands of rows and a read of one owner's at about one, as production's planner does.
func growOwnWindows(t *testing.T, database *store.Store, identity string) {
	t.Helper()
	ctx := context.Background()
	written, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, covers)
		select k.kind, k.prefix || gen_random_uuid() || '#b1', 'A window of no item', md5(k.kind || n), md5(k.kind || n), $1, array['b1']
		from generate_series(1, $2::int) n
		cross join (values ('`+refs.DocumentWindowKind+`', ''), ('`+refs.ItemComment.WindowKind()+`', '`+refs.ItemComment.WindowOwnerKey("")+`')) k(kind, prefix)
	`, identity, ownWindowsGrown)
	if err != nil {
		t.Fatalf("grow the document and comment windows: %v", err)
	}
	if written.RowsAffected() != 2*ownWindowsGrown {
		t.Fatalf("grew %d windows, want %d", written.RowsAffected(), 2*ownWindowsGrown)
	}
	if _, err := database.Pool.Exec(ctx, "analyze embeddings"); err != nil {
		t.Fatalf("analyze embeddings: %v", err)
	}
}

// ownWindowScanControl replaces each owner lookup with a pattern read of embeddings.
// The primary-key re-read remains, so a check that saw only that re-read would miss the defect:
// TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner must reject the unkeyed source.
func ownWindowScanControl(statement string) string {
	for _, own := range searchOwnWindowKinds {
		lookup := "public.dispatch_owner_windows('" + own.windowKind + "', " + own.ownerKey + ") owned_window"
		unkeyed := "(select e.id from embeddings e where e.kind = '" + own.windowKind + "' and e.id like " + own.ownerKey + " || '#%') owned_window"
		statement = strings.ReplaceAll(statement, lookup, unkeyed)
	}
	return statement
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
		{"((e_1.kind = 'issue'::text) OR (c_2.kind = ANY (ARRAY['document_block'::text]))) OR ((e_3.kind = ANY ('{comment_block}'::text[])) OR (c_4.kind ~ '^(ask_part|message_block)$'::text))",
			[]string{"issue", "document_block", "comment_block", "ask_part", "message_block"}, true},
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
		problems, tested, _ := presentMeaningReadProblems(t, newSearchPlanTree(t, row.plan), catalog)
		if len(problems) != row.problems || !slices.Equal(tested, row.tested) {
			t.Errorf("%s: problems %v, kinds handed up %v, want %d problems and %v", row.name, problems, tested, row.problems, row.tested)
		}
	}
}
