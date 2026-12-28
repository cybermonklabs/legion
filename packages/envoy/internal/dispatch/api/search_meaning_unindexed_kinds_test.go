package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unindexedKindsAnswer struct {
	hits     map[string][]string
	degraded string
	record   string
}

func searchUnindexedKinds(t *testing.T, handler http.Handler, target string) unindexedKindsAnswer {
	t.Helper()
	return unindexedKindsAnswerOf(t, target, serveSearch(handler, searchAs(target, "alice", "")))
}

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

// If this test fails because it is brittle, delete it.
func TestAMeaningSearchOfThePresentFindsNoCommentOrDocumentByMeaning(t *testing.T) {
	t.Parallel()
	const project, title, spec = "UNIX", "Rig the schooner", "The rigging plan."
	w := newSearchAtCutWorld(t, project, title, spec)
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
		{"one project", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}}), searchShapeMeaningScoped},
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

// If this test fails because it is brittle, delete it.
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

var presentMeaningReadKinds = func() []string {
	var kinds []string
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		kinds = append(kinds, searchMeaningArmKinds[kind])
	}
	return kinds
}()

var embeddingsKindBounds = []*regexp.Regexp{
	regexp.MustCompile(`^(?:[a-z_]+\.)?kind = '([a-z_]+)'::text$`),
	regexp.MustCompile(`^(?:[a-z_]+\.)?kind = ANY \(ARRAY\[([^\]]*)\]\)$`),
	regexp.MustCompile(`^(?:[a-z_]+\.)?kind = ANY \('\{([^}]*)\}'::text\[\]\)$`),
	regexp.MustCompile(`^(?:[a-z_]+\.)?kind ~ '\^\(([a-z_|]+)\)\$'::text$`),
}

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

func embeddingsConjunction(conditions ...string) string {
	var operands []string
	for _, condition := range conditions {
		if condition != "" {
			operands = append(operands, "("+condition+")")
		}
	}
	return strings.Join(operands, " AND ")
}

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

var ownWindowKey = regexp.MustCompile(`split_part\(id, '#'::text, 1\) = .*\bl(_[0-9]+)?\.id\b`)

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

const searchOwnWindowCandidates = "ranked_legs as (\n  select * from ranked where pos <= $7\n)"

// If this test fails because it is brittle, delete it.
func TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	growOwnWindows(t, fixture.database, fixture.embedder.Identity())
	ctx := context.Background()
	drainSearchItems(t, ctx, fixture.database)
	catalog := newPlanIndexCatalog(fixture.database)

	until := time.Now().Add(time.Hour)
	arguments := func(tb testing.TB, set searchKinds, project string, projects []string, end *time.Time) []any {
		subject := searchParameters{text: documentSearchWord, project: project, projects: projects, until: end, limit: searchDefaultLimit, kinds: set, viewer: everyProjectViewer}
		base := searchMeaningQueryArguments(ctx, subject, queryVector(), fixture.embedder.Identity())
		return bm25ReadAnswered(tb, ctx, fixture.database, subject, base)
	}
	controlArguments := mainAt4975Arguments(searchMeaningQueryArguments(ctx,
		searchParameters{text: documentSearchWord, limit: searchDefaultLimit, viewer: everyProjectViewer}, queryVector(), fixture.embedder.Identity()), true)

	argumentsFor := func(tb testing.TB, binding presentMeaningBinding, set searchKinds) []any {
		switch binding {
		case presentMeaningEvery:
			return arguments(tb, set, "", nil, nil)
		case presentMeaningOne:
			return arguments(tb, set, fixture.project, nil, nil)
		case presentMeaningSeveral:
			return arguments(tb, set, "", []string{fixture.project, "OPS"}, nil)
		case presentMeaningOneUntil:
			return arguments(tb, set, fixture.project, nil, &until)
		case presentMeaningSeveralUntil:
			return arguments(tb, set, "", []string{fixture.project, "OPS"}, &until)
		}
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
	type boundKey struct {
		binding presentMeaningBinding
		set     searchKinds
	}
	type boundRead struct {
		once      sync.Once
		arguments []any
		failures  []string
		stopped   bool
	}
	var reading sync.Mutex
	read := map[boundKey]*boundRead{}
	boundFor := func(tb testing.TB, binding presentMeaningBinding, set searchKinds) []any {
		tb.Helper()
		key := boundKey{binding: binding, set: set}
		reading.Lock()
		bound, known := read[key]
		if !known {
			bound = &boundRead{}
			read[key] = bound
		}
		reading.Unlock()
		bound.once.Do(func() {
			bound.failures, bound.stopped = recordFailures(tb, func(tb testing.TB) { bound.arguments = argumentsFor(tb, binding, set) })
		})
		for _, failure := range bound.failures {
			tb.Error(failure)
		}
		if bound.stopped {
			tb.FailNow()
		}
		return bound.arguments
	}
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
	controls := []struct {
		name, text string
		arguments  func(testing.TB) []any
	}{
		{"main's meaningEvery at 497581c7", mainAt4975Statements(0).meaningEvery, func(testing.TB) []any { return controlArguments }},
		{"this build's meaningEvery reading every window of each kind", ownWindowScanControl(searchKinds(0).statements().meaningEvery),
			func(tb testing.TB) []any { return boundFor(tb, presentMeaningEvery, 0) }},
	}
	var reads []presentMeaningPlanRead
	for index, statement := range statements {
		reads = append(reads, presentMeaningPlanRead{fmt.Sprintf("present_meaning_reads_%d", index), statement.text,
			func(tb testing.TB) []any { return boundFor(tb, statement.binding, statement.set) }})
	}
	for index, control := range controls {
		reads = append(reads, presentMeaningPlanRead{fmt.Sprintf("present_meaning_reads_control_%d", index), control.text, control.arguments})
	}
	scratchPresentMeaning(t, fixture.database, reads) // SCRATCH
	plans := readPresentMeaningPlans(t, ctx, fixture.database, reads)
	plans.want(len(statements), len(reads))

	for index, statement := range statements {
		owns := ownsOf(statement.kinds)
		t.Run(statement.name, func(t *testing.T) {
			plans.want(index, min(index+plans.ahead, len(statements)))
			if strings.Contains(statement.text, "ranked_legs as (") != (len(owns) > 0) ||
				len(owns) > 0 && !strings.Contains(statement.text, searchOwnWindowCandidates) {
				t.Fatalf("%s reads own windows %t for the kinds %v, and its candidates are not %q", statement.name,
					strings.Contains(statement.text, "ranked_legs as ("), owns, searchOwnWindowCandidates)
			}
			planned := plans.take(t, index)
			for at, plan := range planned.plans {
				problems, _, owned := presentMeaningReadProblems(t, planned.trees[at], catalog)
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

	for index, control := range controls {
		planned := plans.take(t, len(statements)+index)
		for at, plan := range planned.plans {
			problems, tested, _ := presentMeaningReadProblems(t, planned.trees[at], catalog)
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

// presentMeaningPlanReaders is how many connections read the statements' plans at once. The server
// takes a few hundred milliseconds to plan one of these statements, twice for each of more than two
// hundred of them, so on one connection the plans alone take most of a minute.
const presentMeaningPlanReaders = 4

type presentMeaningPlanRead struct {
	name, text string
	arguments  func(testing.TB) []any
}

type presentMeaningPlanned struct {
	done     chan struct{}
	plans    []searchStatementPlan
	trees    []searchPlanTree
	failures []string
	stopped  bool
}

// presentMeaningPlans reads the plans of the reads it is asked for on its own goroutines, each on a
// connection of its own, and takes each read's plans and decoded trees to the test that checks them.
// want and take are called from the test's goroutine and its subtests', one at a time.
type presentMeaningPlans struct {
	reads   []presentMeaningPlanRead
	planned []presentMeaningPlanned
	wanted  []bool
	queue   chan int
	ahead   int
}

func readPresentMeaningPlans(t *testing.T, ctx context.Context, database *store.Store, reads []presentMeaningPlanRead) *presentMeaningPlans {
	t.Helper()
	readers := min(runtime.GOMAXPROCS(0), presentMeaningPlanReaders)
	plans := &presentMeaningPlans{
		reads: reads, planned: make([]presentMeaningPlanned, len(reads)), wanted: make([]bool, len(reads)),
		queue: make(chan int, len(reads)), ahead: 2 * readers,
	}
	for index := range plans.planned {
		plans.planned[index].done = make(chan struct{})
	}
	var running sync.WaitGroup
	for range readers {
		running.Go(func() {
			connection, err := database.Pool.Acquire(ctx)
			if err == nil {
				defer connection.Release()
			}
			for index := range plans.queue {
				planned := &plans.planned[index]
				if err != nil {
					planned.failures, planned.stopped = []string{fmt.Sprintf("acquire a connection for the plans: %v", err)}, true
				} else {
					planned.failures, planned.stopped = recordFailures(t, func(tb testing.TB) {
						read := plans.reads[index]
						planned.plans = presentMeaningStatementPlans(tb, ctx, connection, read.name, read.text, read.arguments(tb))
						for _, plan := range planned.plans {
							planned.trees = append(planned.trees, newSearchPlanTree(tb, plan.plan))
						}
					})
				}
				close(planned.done)
			}
		})
	}
	t.Cleanup(func() {
		close(plans.queue)
		running.Wait()
	})
	return plans
}

// want queues the reads from index first up to but not including end that are not queued yet.
func (p *presentMeaningPlans) want(first, end int) {
	for index := first; index < end; index++ {
		if !p.wanted[index] {
			p.wanted[index] = true
			p.queue <- index
		}
	}
}

// take waits for the read at index, reports what stopped or failed it on t, and hands its plans to t,
// keeping none of them.
func (p *presentMeaningPlans) take(t *testing.T, index int) presentMeaningPlanned {
	t.Helper()
	p.want(index, index+1)
	<-p.planned[index].done
	planned := p.planned[index]
	p.planned[index] = presentMeaningPlanned{done: planned.done}
	for _, failure := range planned.failures {
		t.Error(failure)
	}
	if planned.stopped {
		t.FailNow()
	}
	return planned
}

// presentMeaningStatementPlans reads the two plans searchStatementPlans reads, statement's generic
// plan and its plan with arguments' values, both under searchPlanSettings, from one prepared
// statement, so the server parses the statement once.
func presentMeaningStatementPlans(tb testing.TB, ctx context.Context, connection *pgxpool.Conn, name, statement string, arguments []any) []searchStatementPlan {
	tb.Helper()
	tx, err := connection.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin %s's transaction: %v", name, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, strings.Join(searchPlanSettings, "; ")+"; set local plan_cache_mode = force_generic_plan"); err != nil {
		tb.Fatalf("set the generic plan's settings: %v", err)
	}
	if _, err := tx.Exec(ctx, "prepare "+name+" as "+statement); err != nil {
		tb.Fatalf("prepare %s: %v", name, err)
	}
	var types []string
	if err := tx.QueryRow(ctx, "select parameter_types::text[] from pg_prepared_statements where name = $1", name).Scan(&types); err != nil {
		tb.Fatalf("name the parameter types of %s: %v", name, err)
	}
	if len(types) != len(arguments) {
		tb.Fatalf("the statement takes %d parameters and %d arguments were given", len(types), len(arguments))
	}
	execute := "explain (format json) execute " + name
	if len(types) > 0 {
		quoted := make([]string, len(types))
		for index, typeName := range types {
			quoted[index] = fmt.Sprintf("quote_nullable(($%d::%s)::text)", index+1, typeName)
		}
		var literals []string
		if err := tx.QueryRow(ctx, "select array["+strings.Join(quoted, ",")+"]", arguments...).Scan(&literals); err != nil {
			tb.Fatalf("quote the statement's parameters as %v: %v", types, err)
		}
		for index, typeName := range types {
			literals[index] += "::" + typeName
		}
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	plans := make([]searchStatementPlan, 0, 2)
	for _, mode := range []struct{ name, setting string }{{"generic", ""}, {"with values", "set local plan_cache_mode = force_custom_plan"}} {
		if mode.setting != "" {
			if _, err := tx.Exec(ctx, mode.setting); err != nil {
				tb.Fatalf("%s: %v", mode.setting, err)
			}
		}
		var raw []byte
		if err := tx.QueryRow(ctx, execute).Scan(&raw); err != nil {
			tb.Fatalf("explain %s's %s plan: %v", name, mode.name, err)
		}
		plans = append(plans, searchStatementPlan{mode.name, explaintest.OnePlan(tb, raw)})
	}
	if _, err := tx.Exec(ctx, "deallocate "+name); err != nil {
		tb.Fatalf("deallocate %s: %v", name, err)
	}
	return plans
}

// presentMeaningStop is what a recorded read panics with at a fatal failure, to end that read alone.
type presentMeaningStop struct{}

// presentMeaningFailures is the testing.TB a plan reader's goroutine hands the helpers it calls,
// since only a test's own goroutine may end it: it keeps each failure for the read's subtest to
// report, and ends the read at a fatal one.
type presentMeaningFailures struct {
	testing.TB
	failures []string
}

func (f *presentMeaningFailures) Error(args ...any) {
	f.failures = append(f.failures, fmt.Sprint(args...))
}

func (f *presentMeaningFailures) Errorf(format string, args ...any) {
	f.failures = append(f.failures, fmt.Sprintf(format, args...))
}

func (f *presentMeaningFailures) Fail() { f.Error("the read failed") }

func (f *presentMeaningFailures) Failed() bool { return len(f.failures) > 0 }

func (f *presentMeaningFailures) FailNow() { panic(presentMeaningStop{}) }

func (f *presentMeaningFailures) Fatal(args ...any) {
	f.Error(args...)
	f.FailNow()
}

func (f *presentMeaningFailures) Fatalf(format string, args ...any) {
	f.Errorf(format, args...)
	f.FailNow()
}

// recordFailures runs read with a presentMeaningFailures over tb and gives back what read reported,
// and whether a fatal failure stopped it.
func recordFailures(tb testing.TB, read func(testing.TB)) (failures []string, stopped bool) {
	recorder := &presentMeaningFailures{TB: tb}
	defer func() {
		failures = recorder.failures
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(presentMeaningStop); !ok {
				panic(recovered)
			}
			stopped = true
		}
	}()
	read(recorder)
	return recorder.failures, false
}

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

type presentMeaningStatement struct {
	name, text string
	set, kinds searchKinds
	binding    presentMeaningBinding
}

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
		{"relatedMeaningExcludingQuery", relatedMeaningExcludingQuery, 0, 0, presentMeaningRelatedExcluding},
		{"relatedMeaningScopedExcludingQuery", relatedMeaningScopedExcludingQuery, 0, 0, presentMeaningRelatedScopedExcluding},
	} {
		add(related)
	}
	if want := (len(searchStatementsByKinds)-3)*7 + 3*4 + 4; len(statements) != want {
		t.Fatalf("the present has %d distinct meaning statements, want %d: two forms share a text, or a form is missing", len(statements), want)
	}
	return statements
}

const ownWindowsGrown = 5000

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
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze embeddings"); err != nil {
		t.Fatalf("analyze embeddings: %v", err)
	}
}

func ownWindowScanControl(statement string) string {
	for _, key := range []string{"l.id", "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id"} {
		statement = strings.ReplaceAll(statement, "split_part(e.id, '#', 1) = "+key+"\n", "e.id like "+key+" || '#%'\n")
	}
	return statement
}
