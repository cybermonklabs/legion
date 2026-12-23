package api

import (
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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The present can rank keyword-matched documents and comments by their own windows, though
// neither kind has a window meaning arm. A cut has no own-window scoring, so documents use words
// alone there and a search of documents alone needs no embedder or meaning slot. Comments, at the
// present and at a cut, are also found by meaning as moved posts (searchMovedCommentArm), so a
// search whose kinds hold them takes a slot.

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
// answers the issue, the ask and the moved post by meaning, the last through the moved posts' arm
// (searchMovedCommentArm) as the comment with its id, and no comment this build wrote and no
// document. The moved post is written as the base writes one (baseIssueMessage). The query is
// searchAtCutQuery, which no text of the test holds, so every hit is a meaning hit. The shapes are
// a search of every project, of one project once the embeddings project_key fill is done, of one
// project narrowed by an author (the joined statement), and through GET /api/v2/search-results of
// several projects, of several narrowed by an author, and of one and of several to a date window's
// end; each search's record names the shape it ran.
//
// Main's frozen statement still has both removed arms, so it must find the comment and document
// on this corpus. That distinguishes omitted arms from windows too far away to match. A mixed
// search at the cut must still find the issue, ask and moved post by meaning. A set of comments
// alone, at the present and at the cut, finds the moved post by meaning and not the comment this
// build wrote, and a set of documents alone returns no hit for a word its text does not hold.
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
	message := w.movedPost(t, "The mast needs new rope.")
	w.embedPost(t, "message", message, angledVector(0.8, 6))
	processAllPending(t, w.database, w.embedder)
	requireMovedPostCopied(t, w.database, message)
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

	want := map[string][]string{"issue": {w.issue}, "ask": {ask}, "comment": {message}}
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
			if hits := answer.hits["document"]; len(hits) != 0 {
				t.Errorf("%s answered the documents %v by meaning; a search of the present finds no document by meaning alone", row.target, hits)
			}
			w.served.detached.Wait()
			if record := oneSearchRecord(t, w.database, "id = $1::uuid", answer.record); record.Shape != row.shape {
				t.Errorf("%s ran the shape %q, want %q", row.target, record.Shape, row.shape)
			}
		})
	}
	onlyThese := []struct {
		kinds []string
		want  map[string][]string
	}{
		{[]string{"comment"}, map[string][]string{"comment": {message}}},
		{[]string{"document"}, map[string][]string{}},
		{[]string{"comment", "document"}, map[string][]string{"comment": {message}}},
	}
	for _, set := range onlyThese {
		present := v1(url.Values{"q": {searchAtCutQuery}, "kind": set.kinds})
		if answer := searchUnindexedKinds(t, w.handler, present); !maps.EqualFunc(answer.hits, set.want, slices.Equal[[]string]) || answer.degraded != "" {
			t.Errorf("%s answered %v, degraded %q, want %v and no mark: only the moved post means the query", present, answer.hits, answer.degraded, set.want)
		}
	}

	w.fill(t, cut)
	at := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut answered degraded %q: its meaning statement did not answer", at.Degraded)
	}
	for _, hit := range [][2]string{{"issue", w.issue}, {"ask", ask}, {"comment", message}} {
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
		at := w.searchAt(t, url.Values{"q": {searchAtCutQuery}, "kind": set.kinds}, cut)
		found := map[string][]string{}
		for _, result := range at.Results {
			found[result.Kind] = append(found[result.Kind], result.ID)
		}
		if at.Degraded != "" || !maps.EqualFunc(found, set.want, slices.Equal[[]string]) {
			t.Errorf("the search at the cut naming %v alone answers %v, degraded %q, want %v and no mark", set.kinds, found, at.Degraded, set.want)
		}
	}
}

// TestASearchOfDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld holds runSearch's route for a
// search of the present naming documents and no other kind while every meaning slot is held by a
// search waiting in the embedder (startHeldSearches): it takes no slot, waits for none, makes no
// embedding call, and answers its kind's keyword hits by the keyword statement, unmarked, naming
// no block, its record naming the keyword shape. With a slot free it runs its meaning statement
// (TestASearchOfThePresentNamingCommentsOrDocumentsAloneRanksThemByTheirOwnWindows). A search
// whose kinds hold comments, alone or with documents, runs the moved posts' arm
// (searchMovedCommentArm), so it takes a meaning slot as any meaning search does (hasMeaningArm):
// under the same hold it waits its server's wait in line (busySlotWait), then answers its keyword
// hits marked embedder_unavailable, with no embedding call and a keyword-busy record whose
// meaning_slot step timed out. The corpus is written through a server of its own over the same
// database, since an issue create runs the related-item check, which waits on the held server's
// embedder. The control is a search naming no kind, which waits and answers as the searches of
// comments do. The corpus's message is a comment too, under its own id, so a search of comments
// finds it by its words beside the corpus's comment, in either order of rank.
//
//nolint:paralleltest // the held searches give their slots back by themselves at searchEmbedTimeout, so the test must finish inside it.
func TestASearchOfDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld(t *testing.T) {
	seeding := &fakeEmbedder{vectors: map[string][]float32{}}
	seed, database, _ := newTestServer(t, testServerOptions{embedder: seeding})
	corpus := seedKindSearchCorpus(t, seed, "BUSY", "Astrolabe survey")
	held := newHeldSearchEmbedder()
	held.pass, held.vectors["astrolabe"] = "astrolabe", queryVector()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{embedder: held, store: database, slotWait: busySlotWait})
	testcleanup.Add(t, sync.OnceFunc(func() { close(held.release) }))
	startHeldSearches(t, handler, held, make(chan *httptest.ResponseRecorder, 5))
	comments := slices.Sorted(slices.Values([]string{corpus.commentID, corpus.messageID}))
	for _, row := range []struct {
		target string
		want   map[string][]string
		// waits is whether the set holds comments, whose search waits for a meaning slot.
		waits bool
	}{
		{"/api/v1/search/results?q=astrolabe&kind=comment", map[string][]string{"comment": comments}, true},
		{"/api/v1/search?q=astrolabe&kind=document", map[string][]string{"document": {corpus.primaryArtifactID}}, false},
		{"/api/v2/search-results?q=astrolabe&kind=comment&kind=document",
			map[string][]string{"comment": comments, "document": {corpus.primaryArtifactID}}, true},
	} {
		answer := searchUnindexedKinds(t, handler, row.target)
		for _, ids := range answer.hits {
			slices.Sort(ids)
		}
		degraded := ""
		if row.waits {
			degraded = contracts.SearchDegradedEmbedderUnavailable
		}
		if answer.degraded != degraded || !maps.EqualFunc(answer.hits, row.want, slices.Equal[[]string]) {
			t.Errorf("%s, every meaning slot held, answered %v, degraded %q, want %v and degraded %q", row.target, answer.hits, answer.degraded, row.want, degraded)
		}
		requireNoEmbedding(t, held, row.target+", every meaning slot held", "astrolabe")
		if row.waits {
			requireKeywordBusyRecord(t, served, database, row.target+", every meaning slot held", answer.record, searchOutcomeOK)
			continue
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
// embedder_unavailable, its record naming embed_timeout. The corpus's message is a comment too,
// under its own id, so the search finds it by its words beside the corpus's comment. The control
// is the search taking no slot, under which every slot is still free while it waits.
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
	for _, ids := range answer.hits {
		slices.Sort(ids)
	}
	if want := map[string][]string{"comment": slices.Sorted(slices.Values([]string{corpus.commentID, corpus.messageID}))}; answer.degraded != contracts.SearchDegradedEmbedderUnavailable ||
		!maps.EqualFunc(answer.hits, want, slices.Equal[[]string]) {
		t.Errorf("%s answered %v, degraded %q, want %v marked %q", target, answer.hits, answer.degraded, want, contracts.SearchDegradedEmbedderUnavailable)
	}
	served.detached.Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", answer.record); deref(record.FallbackReason) != searchFallbackEmbedTimeout {
		t.Errorf("%s records the fallback reason %q, want %q", target, deref(record.FallbackReason), searchFallbackEmbedTimeout)
	}
}

// TestAPastTimeSearchOfDocumentsAloneUsesWordsWithoutEmbedding holds the slot rule at a cut
// (hasMeaningArm, wordsAloneAtACut). Embedded windows cannot supply ranks or blocks at a cut for a
// set of documents alone, even when every meaning slot is held: it runs its keyword statement,
// takes no slot and calls no embedder. A set whose kinds hold comments - alone, with documents, or
// with messages, which this build reads as comments - runs the moved posts' arm
// (searchAsOfMovedCommentArm), so it takes a meaning slot and calls the embedder: with one it finds
// the moved post, written as the base writes one (baseIssueMessage), by meaning, and the comment
// this build wrote and the document by their words alone; with every slot held it answers those
// keyword hits marked embedder_unavailable, its record keyword-busy; and with no embedder it
// answers them marked embedder_unavailable. The moved post shares no word with the query, so an
// unconditional keyword route cannot pass.
func TestAPastTimeSearchOfDocumentsAloneUsesWordsWithoutEmbedding(t *testing.T) {
	t.Parallel()
	const query = "theodolite recalibration"
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements, slotWait: busySlotWait}, "ASBB", "Survey gear", "Body text.")
	w.embedder.vectors[query] = queryVector()
	comment := w.comment(t, "The theodolite needs recalibration before the survey.")
	document := asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "survey.md", "# Notes\n\nThe theodolite needs recalibration before the survey.\n")
	message := w.movedPost(t, "The tripod legs need tightening.")
	windowOwedOwners(t, w.served.deps)
	w.embedPost(t, "comment", comment, angledVector(0.9, 2))
	embedWindowsAs(t, w.database, w.embedder, "document_block", document.ID, angledVector(0.9, 3))
	w.embedPost(t, "message", message, angledVector(0.85, 4))
	processAllPending(t, w.database, w.embedder)
	requireMovedPostCopied(t, w.database, message)
	cut := w.cut(t)
	w.fill(t, cut)
	calls := func() int {
		w.embedder.callsMu.Lock()
		defer w.embedder.callsMu.Unlock()
		return w.embedder.calls
	}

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
			for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
				t.Run("document "+path, func(t *testing.T) {
					if configuration.holdSlots {
						defer holdEverySlot(t, configuration.served)()
					}
					sql, err := asof.Bind(searchAsOfKeywordQuery(store.TextVersions{Cut: cut.Time()}, true, searchNoKind&^(1<<searchDocumentKind), true), cut)
					if err != nil {
						t.Fatalf("bind the keyword statement at the cut: %v", err)
					}
					before := calls()
					mark := statements.mark()
					target := withAsOf(t, path+"?"+url.Values{"q": {query}, "kind": {"document"}}.Encode(), cut)
					response := serveSearch(configuration.handler, searchAs(target, "alice", ""))
					answer := unindexedKindsAnswerOf(t, target, response)
					if made := calls() - before; made != 0 {
						t.Errorf("%s made %d embedding calls, want none", target, made)
					}
					if want := map[string][]string{"document": {document.ID}}; answer.degraded != "" || !maps.EqualFunc(answer.hits, want, slices.Equal[[]string]) {
						t.Errorf("%s answers %v, degraded %q, want %v and no mark", target, answer.hits, answer.degraded, want)
					}
					if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
						t.Errorf("%s names the cut %q, want %q", target, named, cut)
					}
					found := decodeBody[displaymodel.SearchResponse](t, response)
					if found.Total != 1 || found.Reachable != 1 {
						t.Errorf("%s counts total %d, reachable %d, want 1", target, found.Total, found.Reachable)
					}
					for _, hit := range found.Results {
						if hit.BlockID != nil {
							t.Errorf("%s names block %q for the %s %s, want none", target, *hit.BlockID, hit.Kind, hit.ID)
						}
					}
					if ran := statements.holding(mark, sql); ran != 1 {
						t.Errorf("%s ran its historical keyword statement %d times, want once", target, ran)
					}
					if ran := statements.holding(mark, cutMeaningStatementMarker); ran != 0 {
						t.Errorf("%s ran a historical meaning statement %d times, want none", target, ran)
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
			for _, kinds := range [][]string{{"comment"}, {"comment", "document"}, {"comment", "document", "message"}} {
				t.Run(strings.Join(kinds, "+"), func(t *testing.T) {
					if configuration.holdSlots {
						defer holdEverySlot(t, configuration.served)()
					}
					embedded := configuration.handler == w.handler && !configuration.holdSlots
					want := map[string][]string{"comment": {comment}}
					if embedded {
						want["comment"] = slices.Sorted(slices.Values([]string{comment, message}))
					}
					if slices.Contains(kinds, "document") {
						want["document"] = []string{document.ID}
					}
					before := calls()
					mark := statements.mark()
					target := withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {query}, "kind": kinds}.Encode(), cut)
					response := serveSearch(configuration.handler, searchAs(target, "alice", ""))
					answer := unindexedKindsAnswerOf(t, target, response)
					for _, ids := range answer.hits {
						slices.Sort(ids)
					}
					made, degraded, meaningStatements := 0, contracts.SearchDegradedEmbedderUnavailable, 0
					if embedded {
						made, degraded, meaningStatements = 1, "", 1
					}
					if got := calls() - before; configuration.handler == w.handler && got != made {
						t.Errorf("%s made %d embedding calls, want %d", target, got, made)
					}
					if answer.degraded != degraded || !maps.EqualFunc(answer.hits, want, slices.Equal[[]string]) {
						t.Errorf("%s answers %v, degraded %q, want %v and degraded %q", target, answer.hits, answer.degraded, want, degraded)
					}
					for _, hit := range decodeBody[displaymodel.SearchResponse](t, response).Results {
						if named := hit.BlockID != nil; named != (hit.ID == message) {
							t.Errorf("%s answers the %s %s naming a block: %t, want a block for the moved post's meaning hit alone", target, hit.Kind, hit.ID, named)
						}
					}
					if ran := statements.holding(mark, cutMeaningStatementMarker); configuration.handler == w.handler && ran != meaningStatements {
						t.Errorf("%s ran %d historical meaning statements, want %d", target, ran, meaningStatements)
					}
					switch {
					case embedded:
						w.served.detached.Wait()
						if record := oneSearchRecord(t, w.database, "id = $1::uuid", answer.record); record.Shape != searchShapeMeaningAsOf {
							t.Errorf("%s records shape %q, want %q", target, record.Shape, searchShapeMeaningAsOf)
						}
					case configuration.handler == w.handler:
						requireKeywordBusyRecord(t, w.served, w.database, target+", every meaning slot held", answer.record, searchOutcomeOK)
					default:
						withoutServer.detached.Wait()
						if record := oneSearchRecord(t, w.database, "id = $1::uuid", answer.record); record.Shape != searchShapeKeywordDegraded {
							t.Errorf("%s records shape %q, want %q", target, record.Shape, searchShapeKeywordDegraded)
						}
					}
				})
			}
		})
	}
}

// cutMeaningStatementMarker is a CTE every meaning statement holds and no keyword statement does:
// the moved posts' arm's candidates (searchMovedCommentArm, searchAsOfMovedCommentArm), which a
// meaning statement writes whatever its kinds (searchCommentMeaningArms), so a test tells the
// meaning statement a search sends from its keyword statement.
const cutMeaningStatementMarker = "meaning_moved_comment_candidates"

// holding is how many statements recorded since mark contain text. It reads no argument: the store
// sends a statement bound to a cut with its query mode ahead of its parameters (boundArgs), so
// count's test of the first argument never matches at a cut.
func (c *statementCounter) holding(since int, text string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := 0
	for _, statement := range c.sent[since:] {
		if strings.Contains(statement.sql, text) {
			held++
		}
	}
	return held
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

// ownWindowKey matches the index condition of a read keyed on the owner key of the keyword
// candidate searchOwnWindowLeg names l, which a plan holding two such reads writes l_1 and l_2:
// embeddings_window_owner's second key, the window's owner key, equal to an expression of the
// candidate's id.
var ownWindowKey = regexp.MustCompile(`split_part\(id, '#'::text, 1\) = .*\bl(_[0-9]+)?\.id\b`)

// ownWindowReadProblem is why the read of embeddings at at, which hands up kinds, is not a read of
// one keyword candidate's own windows, and "" where it is: it hands up document or comment
// windows alone, of one kind; every index it reads is embeddings_window_owner, keyed on the owner
// key of the row ownWindowKey names; and it runs on the inner side of a nested loop whose other
// side scans ranked_legs, each list's first $7 rows (searchOwnWindowLegs), so it runs once for
// each candidate and reads that candidate's windows alone.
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
		if scan.Index != "embeddings_window_owner" || !ownWindowKey.MatchString(scan.IndexCond) {
			return fmt.Sprintf("%s is not embeddings_window_owner keyed on a keyword candidate's owner key", scan)
		}
	}
	loop := node.Parent
	for loop >= 0 && tree.nodes[loop].Type != "Nested Loop" {
		loop = tree.nodes[loop].Parent
	}
	if loop < 0 {
		return "it runs under no nested loop"
	}
	for _, child := range tree.children[loop] {
		side := explaintest.Subtree(tree.nodes, child)
		if slices.Contains(side, at) {
			continue
		}
		if slices.ContainsFunc(side, func(under int) bool {
			return tree.nodes[under].Type == "CTE Scan" && tree.nodes[under].CTE == "ranked_legs"
		}) {
			return ""
		}
	}
	return "its nested loop is driven by no scan of ranked_legs, the keyword candidates"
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
// hands up windows of the issue, the ask or the message alone, or is a read of
// embeddings_window_owner keyed on a keyword candidate's owner key and driven by ranked_legs,
// each list's first $7 rows (presentMeaningReadProblems, ownWindowReadProblem), which the
// statement's text bounds by pos (searchOwnWindowCandidates). Each plan of a statement whose set
// ranks documents reads document windows so, and comments comment windows, so the check is never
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
	controlArguments := mainAt4975Arguments(searchMeaningQueryArguments(ctx,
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
		return slices.Concat(bound, documentSearchSeen(), movedCommentArguments(nil))
	}
	// boundFor is argumentsFor read once for each binding of each set: the forms that share a
	// binding (meaningScoped and meaningJoined, their several forms, the related-item check's
	// scoped pairs) bind the same BM25 read and the same values. Its memo is keyed by the binding
	// and the set as their own types, so no other pair of numbers can name an entry.
	type boundKey struct {
		binding presentMeaningBinding
		set     searchKinds
	}
	read := map[boundKey][]any{}
	boundFor := func(binding presentMeaningBinding, set searchKinds) []any {
		key := boundKey{binding: binding, set: set}
		if arguments, done := read[key]; done {
			return arguments
		}
		read[key] = argumentsFor(binding, set)
		return read[key]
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
			for _, plan := range searchStatementPlans(t, connection, fmt.Sprintf("present_meaning_reads_%d", index), statement.text, boundFor(statement.binding, statement.set)) {
				problems, _, owned := presentMeaningReadProblems(t, newSearchPlanTree(t, plan.plan), catalog)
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
		{"this build's meaningEvery reading every window of each kind", ownWindowScanControl(searchKinds(0).statements().meaningEvery), boundFor(presentMeaningEvery, 0)},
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

// ownWindowScanControl is statement with the owner key each own-window read is keyed on
// (searchOwnWindowLeg) written as a pattern its index cannot serve, so each read tests every
// window of its kind: the read TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner
// must refuse.
func ownWindowScanControl(statement string) string {
	for _, key := range []string{"l.id", "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id"} {
		statement = strings.ReplaceAll(statement, "split_part(e.id, '#', 1) = "+key+"\n", "e.id like "+key+" || '#%'\n")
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
