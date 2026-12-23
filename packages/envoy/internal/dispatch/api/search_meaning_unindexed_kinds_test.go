package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The present can rank keyword-matched documents and comments by their own windows, even though
// neither kind has a meaning arm. A cut has no own-window scoring, so those kinds use words alone
// and a search naming no retained meaning kind needs no embedder or meaning slot.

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
// Main's frozen statement still has both removed arms, so it must find the comment and document
// on this corpus. That distinguishes omitted arms from windows too far away to match. A mixed
// search at the cut must still find the issue, ask and message by meaning, while document/comment
// sets alone return no hit for a word their text does not hold.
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

	parameters := searchParameters{text: searchAtCutQuery, limit: searchDefaultLimit, viewer: everyProjectViewer}
	main := readStatementAnswer(t, t.Context(), w.database, mainAt4975Statements(0).meaningEvery,
		mainAt4975Arguments(searchMeaningQueryArguments(t.Context(), parameters, queryVector(), w.embedder.Identity()), true),
		searchScanSettings(searchMeaningScan, searchStatementBound))
	for _, item := range []string{"comment/" + comment, "document/" + notes.ID} {
		if !slices.Contains(main.items, item) {
			t.Fatalf("main's frozen meaning statement misses %s: %v; the omitted-arm control has no matching window", item, main.items)
		}
	}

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
	onlyThese := [][]string{{"comment"}, {"document"}, {"comment", "document"}}
	for _, set := range onlyThese {
		present := v1(url.Values{"q": {searchAtCutQuery}, "kind": set})
		if answer := searchUnindexedKinds(t, w.handler, present); len(answer.hits) != 0 || answer.degraded != "" {
			t.Errorf("%s answered %v, degraded %q, want no hit and no mark: no comment or document holds its word", present, answer.hits, answer.degraded)
		}
	}

	w.fill(t, cut)
	at := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut answered degraded %q: its meaning statement did not answer", at.Degraded)
	}
	for _, hit := range [][2]string{{"issue", w.issue}, {"ask", ask}, {"message", message}} {
		if at.hit(hit[0], hit[1]) == nil {
			t.Errorf("the mixed search at the cut misses the %s %s by meaning: %+v", hit[0], hit[1], at.Results)
		}
	}
	for _, hit := range [][2]string{{"comment", comment}, {"document", notes.ID}} {
		if at.hit(hit[0], hit[1]) != nil {
			t.Errorf("the mixed search at the cut finds the %s %s without matching words: %+v", hit[0], hit[1], at.Results)
		}
	}
	for _, set := range onlyThese {
		at := w.searchAt(t, url.Values{"q": {searchAtCutQuery}, "kind": set}, cut)
		found := map[string][]string{}
		for _, result := range at.Results {
			found[result.Kind] = append(found[result.Kind], result.ID)
		}
		if at.Degraded != "" || len(found) != 0 {
			t.Errorf("the search at the cut naming %v alone answers %v, degraded %q, want no hit and no mark", set, found, at.Degraded)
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
//
//nolint:paralleltest // the held searches give their slots back by themselves at searchEmbedTimeout, so the test must finish inside it.
func TestASearchOfCommentsOrDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld(t *testing.T) {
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

// Embedded windows cannot supply ranks or blocks at a cut for document/comment-only sets, even
// when every meaning slot is held. The mixed-kind control must still embed and find a message
// whose words do not match, so an unconditional keyword route cannot pass.
func TestAPastTimeCommentOnlySearchUsesWordsWithoutEmbedding(t *testing.T) {
	t.Parallel()
	const query = "theodolite recalibration"
	w := newSearchAtCutWorldWith(t, testServerOptions{slotWait: busySlotWait}, "ASBB", "Survey gear", "Body text.")
	w.embedder.vectors[query] = queryVector()
	comment := w.comment(t, "The theodolite needs recalibration before the survey.")
	document := asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "survey.md", "# Notes\n\nThe theodolite needs recalibration before the survey.\n")
	message := w.message(t, "The tripod legs need tightening.")
	windowOwedOwners(t, w.served.deps)
	w.embedPost(t, "comment", comment, angledVector(0.9, 2))
	embedWindowsAs(t, w.database, w.embedder, "document_block", document.ID, angledVector(0.9, 3))
	w.embedPost(t, "message", message, angledVector(0.85, 4))
	processAllPending(t, w.database, w.embedder)
	cut := w.cut(t)
	w.fill(t, cut)

	withoutHandler, _, _, withoutServer := newRegisteredTestServer(t, testServerOptions{store: w.database})
	for _, configuration := range []struct {
		name      string
		handler   http.Handler
		served    *server
		holdSlots bool
	}{
		{"configured embedder", w.handler, w.served, false},
		{"configured embedder, slots held", w.handler, w.served, true},
		{"absent embedder", withoutHandler, withoutServer, false},
		{"absent embedder, slots held", withoutHandler, withoutServer, true},
	} {
		t.Run(configuration.name, func(t *testing.T) {
			for _, set := range []struct {
				kinds []string
				want  map[string][]string
			}{
				{[]string{"comment"}, map[string][]string{"comment": {comment}}},
				{[]string{"document"}, map[string][]string{"document": {document.ID}}},
				{[]string{"comment", "document"}, map[string][]string{"comment": {comment}, "document": {document.ID}}},
			} {
				for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
					t.Run(strings.Join(set.kinds, "+")+" "+path, func(t *testing.T) {
						if configuration.holdSlots {
							defer holdEverySlot(t, configuration.served)()
						}
						w.embedder.callsMu.Lock()
						before := w.embedder.calls
						w.embedder.callsMu.Unlock()
						target := withAsOf(t, path+"?"+url.Values{"q": {query}, "kind": set.kinds}.Encode(), cut)
						response := serveSearch(configuration.handler, searchAs(target, "alice", ""))
						answer := unindexedKindsAnswerOf(t, target, response)
						w.embedder.callsMu.Lock()
						calls := w.embedder.calls - before
						w.embedder.callsMu.Unlock()
						if calls != 0 {
							t.Errorf("%s made %d embedding calls, want none", target, calls)
						}
						if answer.degraded != "" || !maps.EqualFunc(answer.hits, set.want, slices.Equal[[]string]) {
							t.Errorf("%s answers %v, degraded %q, want %v and no mark", target, answer.hits, answer.degraded, set.want)
						}
						if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
							t.Errorf("%s names the cut %q, want %q", target, named, cut)
						}
						found := decodeBody[displaymodel.SearchResponse](t, response)
						if want := len(set.want); found.Total != want || found.Reachable != want {
							t.Errorf("%s counts total %d, reachable %d, want %d", target, found.Total, found.Reachable, want)
						}
						for _, hit := range found.Results {
							if hit.BlockID != nil {
								t.Errorf("%s names block %q for the %s %s, want none", target, *hit.BlockID, hit.Kind, hit.ID)
							}
						}
						configuration.served.detached.Wait()
						record := oneSearchRecord(t, w.database, "id = $1::uuid", answer.record)
						if record.Shape != searchShapeKeyword || record.KeywordsOnly || record.FallbackReason != nil {
							t.Errorf("%s records shape %q, keywords_only %t and fallback %v, want an unmarked implicit keyword search",
								target, record.Shape, record.KeywordsOnly, record.FallbackReason)
						}
						if record.EmbedUS != nil || record.Embedder != nil || record.TextVersion != nil {
							t.Errorf("%s records embedding data: %+v", target, record)
						}
						for _, step := range record.Steps {
							if step.Name == searchStepEmbed || step.Name == searchStepMeaningSlot {
								t.Errorf("%s records an unexpected %s step", target, step.Name)
							}
						}
					})
				}
			}
		})
	}

	w.embedder.callsMu.Lock()
	before := w.embedder.calls
	w.embedder.callsMu.Unlock()
	mixed := w.searchAt(t, url.Values{"q": {query}, "kind": {"comment", "document", "message"}}, cut)
	w.embedder.callsMu.Lock()
	calls := w.embedder.calls - before
	w.embedder.callsMu.Unlock()
	if calls != 1 || mixed.Degraded != "" || mixed.hit("message", message) == nil {
		t.Fatalf("the mixed-kind control made %d embedding calls, degraded %q, hits %+v; want one call and the message by meaning", calls, mixed.Degraded, mixed.Results)
	}
	for _, hit := range [][2]string{{"comment", comment}, {"document", document.ID}} {
		if got := mixed.hit(hit[0], hit[1]); got == nil || got.BlockID != nil {
			t.Errorf("the mixed-kind control answers the %s as %+v, want its keyword hit without a block", hit[0], got)
		}
	}
	w.served.detached.Wait()
	if record := oneSearchRecord(t, w.database, "id = $1::uuid", mixed.SearchID); record.Shape != searchShapeMeaningAsOf {
		t.Errorf("the mixed-kind control records shape %q, want %q", record.Shape, searchShapeMeaningAsOf)
	}

	absentTarget := withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {query}, "kind": {"comment", "document", "message"}}.Encode(), cut)
	absent := searchUnindexedKinds(t, withoutHandler, absentTarget)
	if absent.degraded != contracts.SearchDegradedEmbedderUnavailable || len(absent.hits["message"]) != 0 {
		t.Errorf("the absent-embedder mixed-kind control answers %v, degraded %q, want keyword hits marked %q and no message",
			absent.hits, absent.degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	withoutServer.detached.Wait()
	if record := oneSearchRecord(t, w.database, "id = $1::uuid", absent.record); record.Shape != searchShapeKeywordDegraded {
		t.Errorf("the absent-embedder mixed-kind control records shape %q, want %q", record.Shape, searchShapeKeywordDegraded)
	}

	t.Run("mixed kinds with every meaning slot held", func(t *testing.T) {
		defer holdEverySlot(t, w.served)()
		w.embedder.callsMu.Lock()
		before := w.embedder.calls
		w.embedder.callsMu.Unlock()
		mixed := w.searchAt(t, url.Values{"q": {query}, "kind": {"comment", "document", "message"}}, cut)
		w.embedder.callsMu.Lock()
		calls := w.embedder.calls - before
		w.embedder.callsMu.Unlock()
		if calls != 0 || mixed.Degraded != contracts.SearchDegradedEmbedderUnavailable || mixed.hit("message", message) != nil {
			t.Errorf("the held-slot mixed-kind control made %d embedding calls, degraded %q, hits %+v; want keyword fallback marked %q and no message",
				calls, mixed.Degraded, mixed.Results, contracts.SearchDegradedEmbedderUnavailable)
		}
		for _, hit := range [][2]string{{"comment", comment}, {"document", document.ID}} {
			if got := mixed.hit(hit[0], hit[1]); got == nil || got.BlockID != nil {
				t.Errorf("the held-slot mixed-kind control answers the %s as %+v, want its keyword hit without a block", hit[0], got)
			}
		}
		requireKeywordBusyRecord(t, w.served, w.database, "the held-slot mixed-kind control", mixed.SearchID, searchOutcomeOK)
	})
}

// A document's first version is older than the mark, so only the newest version's date can keep
// revised.md under updated_since. The unfiltered keyword search is the control for kept.md.
func TestAPastTimeDocumentKeywordSearchReadsItsNewestVersionsDate(t *testing.T) {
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
	var versions int
	if err := w.database.Pool.QueryRow(t.Context(), `
		select count(*) from artifact_versions where artifact_id = $1::uuid and created_at < $2 and number = 1`,
		revised.ID, mark.Time()).Scan(&versions); err != nil || versions != 1 {
		t.Fatalf("revised.md's first version is older than the mark %s: %d rows (%v), want 1", mark, versions, err)
	}
	cut := w.cut(t)
	w.fill(t, cut)

	every := w.searchAt(t, keywords("draft"), cut)
	if every.Degraded != "" || every.hit("document", revised.ID) == nil || every.hit("document", kept.ID) == nil {
		t.Fatalf("the search at the cut, with no updated_since, answers %+v, degraded %q, want both documents by keyword", every.Results, every.Degraded)
	}
	since := keywords("draft")
	since.Set("updated_since", mark.Time().UTC().Format(time.RFC3339Nano))
	at := w.searchAt(t, since, cut)
	if at.Degraded != "" {
		t.Fatalf("the keyword search at the cut answered degraded %q", at.Degraded)
	}
	if at.hit("document", revised.ID) == nil {
		t.Errorf("the search at the cut since the mark misses revised.md, whose newest version is after the mark: %+v", at.Results)
	}
	if at.hit("document", kept.ID) != nil {
		t.Errorf("the search at the cut since the mark finds kept.md, whose one version is older than the mark: %+v", at.Results)
	}
}
