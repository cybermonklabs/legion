//go:build testhooks

package search_test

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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unindexedKindsAnswer struct {
	hits             map[string][]string
	degraded         string
	record           string
	total, reachable int
}

func searchUnindexedKinds(t *testing.T, handler http.Handler, target string) unindexedKindsAnswer {
	t.Helper()
	return unindexedKindsAnswerOf(t, target, apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", "")))
}

func unindexedKindsAnswerOf(t *testing.T, target string, response *httptest.ResponseRecorder) unindexedKindsAnswer {
	t.Helper()
	answer := unindexedKindsAnswer{hits: map[string][]string{}, record: apitest.SearchIDOf(t, target, response)}
	kinds, ids := answeredResults(t, target, response)
	for index, kind := range kinds {
		answer.hits[kind] = append(answer.hits[kind], ids[index])
	}
	body := apitest.DecodeBody[struct {
		Degraded  string `json:"degraded"`
		Total     int    `json:"total"`
		Reachable int    `json:"reachable"`
	}](t, response)
	answer.degraded, answer.total, answer.reachable = body.Degraded, body.Total, body.Reachable
	return answer
}

// If this test fails because it is brittle, delete it.
func TestAMeaningSearchOfThePresentFindsNoCommentOrDocumentByMeaning(t *testing.T) {
	t.Parallel()
	const project, title, spec = "UNIX", "Rig the schooner", "The rigging plan."
	w := newSearchAtCutWorld(t, project, title, spec)
	w.embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = apitest.AngledVector(0.8, 2)
	comment := w.Comment(t, "The keel needs fresh varnish.")
	w.embedPost(t, "comment", comment, apitest.AngledVector(0.95, 3))
	notes := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides.\n")
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "document_block", notes.ID, apitest.AngledVector(0.95, 4))
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.8, 5))
	message := w.MovedPost(t, "The mast needs new rope.")
	w.embedPost(t, "comment", message, apitest.AngledVector(0.95, 6))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)

	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	main := apitest.ReadStatementAnswer(t, t.Context(), w.database, searchkit.SearchStatementsMeaningEveryForTest(mainAt4975Statements(0)),
		apitest.MainAt4975Arguments(searchkit.SearchMeaningQueryArgumentsForTest(t.Context(), parameters, apitest.QueryVector(), w.embedder.Identity()), true),
		searchkit.SearchScanSettingsForTest((*searchkit.SearchMeaningScanForTest), searchkit.SearchStatementBoundForTest))
	for _, item := range []string{"comment/" + comment, "comment/" + message, "document/" + notes.ID} {
		if !slices.Contains(main.Items, item) {
			t.Fatalf("main's frozen meaning statement misses %s: %v; the omitted-arm control has no matching window", item, main.Items)
		}
	}

	want := map[string][]string{"issue": {w.issue}, "ask": {ask}}
	end := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	v1 := func(query url.Values) string { return "/api/v1/search/results?" + query.Encode() }
	v2 := func(query url.Values) string { return "/api/v2/search-results?" + query.Encode() }
	several := []string{project, "OTHER"}
	for _, row := range []struct {
		name, target, shape string
	}{
		{"every project", v1(url.Values{"q": {searchAtCutQuery}}), searchkit.SearchShapeMeaningEveryForTest},
		{"one project", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}}), searchkit.SearchShapeMeaningScopedForTest},
		{"one project, narrowed by an author", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}, "author": {"alice"}}), searchkit.SearchShapeMeaningJoinedForTest},
		{"several projects", v2(url.Values{"q": {searchAtCutQuery}, "project": several}), searchkit.SearchShapeMeaningScopedForTest},
		{"several projects, narrowed by an author", v2(url.Values{"q": {searchAtCutQuery}, "project": several, "author": {"alice"}}), searchkit.SearchShapeMeaningJoinedForTest},
		{"one project to a date window's end", v2(url.Values{"q": {searchAtCutQuery}, "project": {project}, "to": {end}}), searchkit.SearchShapeMeaningJoinedForTest},
		{"several projects to a date window's end", v2(url.Values{"q": {searchAtCutQuery}, "project": several, "to": {end}}), searchkit.SearchShapeMeaningJoinedForTest},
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
			api.ServerDetachedForTest(w.served).Wait()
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

	w.Fill(t, cut)
	at := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut answered degraded %q: its meaning statement did not answer", at.Degraded)
	}
	for _, hit := range [][2]string{{"issue", w.issue}, {"ask", ask}} {
		if at.hit(hit[0], hit[1]) == nil {
			t.Errorf("the mixed search at the cut misses the %s %s by meaning: %+v", hit[0], hit[1], at.Results)
		}
	}
	for _, hit := range [][2]string{{"comment", comment}, {"comment", message}, {"document", notes.ID}} {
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

func TestASearchOfCommentsOrDocumentsAloneAnswersByKeywordsWhileEverySlotIsHeld(t *testing.T) {
	t.Parallel()
	seeding := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	seed, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: seeding}})
	corpus := seedKindSearchCorpus(t, seed, "BUSY", "Astrolabe survey")
	held := newHeldSearchEmbedder()
	held.pass, held.Vectors["astrolabe"] = "astrolabe", apitest.QueryVector()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Clock: clocktest.Held(),
		SearchTestOptions: apitest.SearchTestOptions{Embedder: held, SlotWait: busySlotWait},
	})
	testcleanup.Add(t, sync.OnceFunc(func() { close(held.release) }))
	startHeldSearches(t, handler, held, make(chan *httptest.ResponseRecorder, 5))
	comments := slices.Sorted(slices.Values([]string{corpus.commentID, corpus.messageID}))
	for _, row := range []struct {
		target string
		want   map[string][]string
	}{
		{"/api/v1/search/results?q=astrolabe&kind=comment", map[string][]string{"comment": comments}},
		{"/api/v1/search?q=astrolabe&kind=document", map[string][]string{"document": {corpus.primaryArtifactID}}},
		{"/api/v2/search-results?q=astrolabe&kind=comment&kind=document",
			map[string][]string{"comment": comments, "document": {corpus.primaryArtifactID}}},
	} {
		answer := searchUnindexedKinds(t, handler, row.target)
		slices.Sort(answer.hits["comment"])
		if answer.degraded != "" || !maps.EqualFunc(answer.hits, row.want, slices.Equal[[]string]) {
			t.Errorf("%s, every meaning slot held, answered %v, degraded %q, want %v and no mark", row.target, answer.hits, answer.degraded, row.want)
		}
		select {
		case text := <-held.entered:
			t.Errorf("%s, every meaning slot held, asked the embedder for %q, want no embedding call", row.target, text)
		default:
		}
		record := testwait.Until(t, row.target+"'s own search record (the records of its id)", func() ([]testserver.StoredSearchRecord, bool) {
			records := testserver.SearchRecordsWhere(t, database, "id = $1::uuid", answer.record)
			return records, len(records) == 1
		})[0]
		if record.Shape != searchkit.SearchShapeKeywordForTest {
			t.Errorf("%s ran the shape %q, want %q", row.target, record.Shape, searchkit.SearchShapeKeywordForTest)
		}
	}
	for _, result := range apitest.SearchResponseOn(t, handler, "/api/v1/search/results", "q=astrolabe&kind=comment&kind=document").Results {
		if result.BlockID != nil {
			t.Errorf("the %s %s names the block %s while every slot is held, want none: its keyword statement reads no window", result.Kind, result.ID, *result.BlockID)
		}
	}
	const control = "a search naming no kind, every meaning slot held"
	busy := apitest.SearchRequest(t, handler, "q=astrolabe")
	if busy.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, want 200 with its keyword hits", control, busy.Code, busy.Body)
	}
	busyID := apitest.SearchIDOf(t, control, busy)
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, busy)
	if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable ||
		!slices.ContainsFunc(answer.Results, func(r displaymodel.SearchResult) bool { return r.Kind == "issue" && r.ID == corpus.issueKey }) {
		t.Errorf("%s answered %+v degraded %q, want the keyword hit %s marked %q",
			control, answer.Results, answer.Degraded, corpus.issueKey, contracts.SearchDegradedEmbedderUnavailable)
	}
	requireNoEmbedding(t, held, control, "astrolabe")
	requireKeywordBusyRecord(t, served, database, control, busyID, core.SearchOutcomeOKForTest)
}

// If this test fails because it is brittle, delete it.
func TestASearchOfCommentsOrDocumentsAloneWaitsOnASlowEmbedderUnderItsSlot(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, queryEmbeddingCalls)
	embedder := &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){
		"astrolabe": embeddingSignals(entered),
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder, EmbedBudget: searchkit.SearchEmbedBudgetForTest}})
	corpus := seedKindSearchCorpus(t, handler, "SLOW", "Astrolabe survey")
	apitest.ProcessAllPending(t, database, embedder)
	target := "/api/v1/search/results?q=astrolabe&kind=comment"
	answered := make(chan *httptest.ResponseRecorder, 1)
	started := time.Now()
	go func() { answered <- apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", "")) }()
	testwait.Receive(t, "the search's embedding to start", entered)
	slots := api.ServerMeaningSearchSlotsForTest(served)
	if core.MeaningSlotsSharedForTest(&slots).TryAcquire(core.DefaultMeaningSlots) {
		core.MeaningSlotsSharedForTest(&slots).Release(core.DefaultMeaningSlots)
		t.Errorf("%s holds no meaning slot while it waits on the embedder: its embedding calls are bounded by nothing", target)
	}
	answer := unindexedKindsAnswerOf(t, target, testwait.Receive(t, "the search's answer", answered))
	if waited := time.Since(started); waited < searchkit.SearchEmbedBudgetForTest {
		t.Errorf("%s answered after %v, want no sooner than its wait for the embedding, %v", target, waited, searchkit.SearchEmbedBudgetForTest)
	}
	slices.Sort(answer.hits["comment"])
	if want := map[string][]string{"comment": slices.Sorted(slices.Values([]string{corpus.commentID, corpus.messageID}))}; answer.degraded != contracts.SearchDegradedEmbedderUnavailable ||
		!maps.EqualFunc(answer.hits, want, slices.Equal[[]string]) {
		t.Errorf("%s answered %v, degraded %q, want %v marked %q", target, answer.hits, answer.degraded, want, contracts.SearchDegradedEmbedderUnavailable)
	}
	api.ServerDetachedForTest(served).Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", answer.record); core.DerefForTest(record.FallbackReason) != searchkit.SearchFallbackEmbedTimeoutForTest {
		t.Errorf("%s records the fallback reason %q, want %q", target, core.DerefForTest(record.FallbackReason), searchkit.SearchFallbackEmbedTimeoutForTest)
	}
}

func TestAPastTimeCommentOnlySearchUsesWordsWithoutEmbedding(t *testing.T) {
	t.Parallel()
	const query = "theodolite recalibration"
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{SlotWait: busySlotWait}}, "ASBB", "Survey gear", "Body text.")
	w.embedder.Vectors[query] = apitest.QueryVector()
	comment := w.Comment(t, "The theodolite needs recalibration before the survey.")
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "survey.md", "# Notes\n\nThe theodolite needs recalibration before the survey.\n")
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Do the tripod legs need tightening?")
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	w.embedPost(t, "comment", comment, apitest.AngledVector(0.9, 2))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "document_block", document.ID, apitest.AngledVector(0.9, 3))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.85, 4))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)

	withoutHandler, _, _, withoutServer := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: w.database})
	for _, configuration := range []struct {
		name      string
		handler   http.Handler
		served    *api.ServerForTest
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
						w.embedder.CallsMu.Lock()
						before := w.embedder.Calls
						w.embedder.CallsMu.Unlock()
						target := testserver.WithAsOf(t, path+"?"+url.Values{"q": {query}, "kind": set.kinds}.Encode(), cut)
						response := apitest.ServeSearch(configuration.handler, apitest.SearchAs(target, "alice", ""))
						answer := unindexedKindsAnswerOf(t, target, response)
						w.embedder.CallsMu.Lock()
						calls := w.embedder.Calls - before
						w.embedder.CallsMu.Unlock()
						if calls != 0 {
							t.Errorf("%s made %d embedding calls, want none", target, calls)
						}
						if answer.degraded != "" || !maps.EqualFunc(answer.hits, set.want, slices.Equal[[]string]) {
							t.Errorf("%s answers %v, degraded %q, want %v and no mark", target, answer.hits, answer.degraded, set.want)
						}
						if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
							t.Errorf("%s names the cut %q, want %q", target, named, cut)
						}
						found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
						if want := len(set.want); found.Total != want || found.Reachable != want {
							t.Errorf("%s counts total %d, reachable %d, want %d", target, found.Total, found.Reachable, want)
						}
						for _, hit := range found.Results {
							if hit.BlockID != nil {
								t.Errorf("%s names block %q for the %s %s, want none", target, *hit.BlockID, hit.Kind, hit.ID)
							}
						}
						api.ServerDetachedForTest(configuration.served).Wait()
						record := oneSearchRecord(t, w.database, "id = $1::uuid", answer.record)
						if record.Shape != searchkit.SearchShapeKeywordForTest || record.KeywordsOnly || record.FallbackReason != nil {
							t.Errorf("%s records shape %q, keywords_only %t and fallback %v, want an unmarked implicit keyword search",
								target, record.Shape, record.KeywordsOnly, record.FallbackReason)
						}
						if record.EmbedUS != nil || record.Embedder != nil || record.TextVersion != nil {
							t.Errorf("%s records embedding data: %+v", target, record)
						}
						for _, step := range record.Steps {
							if step.Name == searchkit.SearchStepEmbedForTest || step.Name == searchkit.SearchStepMeaningSlotForTest {
								t.Errorf("%s records an unexpected %s step", target, step.Name)
							}
						}
					})
				}
			}
		})
	}

	w.embedder.CallsMu.Lock()
	before := w.embedder.Calls
	w.embedder.CallsMu.Unlock()
	mixed := w.searchAt(t, url.Values{"q": {query}, "kind": {"comment", "document", "ask"}}, cut)
	w.embedder.CallsMu.Lock()
	calls := w.embedder.Calls - before
	w.embedder.CallsMu.Unlock()
	if calls != queryEmbeddingCalls || mixed.Degraded != "" || mixed.hit("ask", ask) == nil {
		t.Fatalf("the mixed-kind control made %d embedding calls, degraded %q, hits %+v; want one query embedding, %d calls, and the ask by meaning",
			calls, mixed.Degraded, mixed.Results, queryEmbeddingCalls)
	}
	for _, hit := range [][2]string{{"comment", comment}, {"document", document.ID}} {
		if got := mixed.hit(hit[0], hit[1]); got == nil || got.BlockID != nil {
			t.Errorf("the mixed-kind control answers the %s as %+v, want its keyword hit without a block", hit[0], got)
		}
	}
	api.ServerDetachedForTest(w.served).Wait()
	if record := oneSearchRecord(t, w.database, "id = $1::uuid", mixed.SearchID); record.Shape != searchkit.SearchShapeMeaningAsOfForTest {
		t.Errorf("the mixed-kind control records shape %q, want %q", record.Shape, searchkit.SearchShapeMeaningAsOfForTest)
	}

	absentTarget := testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {query}, "kind": {"comment", "document", "ask"}}.Encode(), cut)
	absent := searchUnindexedKinds(t, withoutHandler, absentTarget)
	if absent.degraded != contracts.SearchDegradedEmbedderUnavailable || len(absent.hits["ask"]) != 0 {
		t.Errorf("the absent-embedder mixed-kind control answers %v, degraded %q, want keyword hits marked %q and no ask",
			absent.hits, absent.degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	api.ServerDetachedForTest(withoutServer).Wait()
	if record := oneSearchRecord(t, w.database, "id = $1::uuid", absent.record); record.Shape != searchkit.SearchShapeKeywordDegradedForTest {
		t.Errorf("the absent-embedder mixed-kind control records shape %q, want %q", record.Shape, searchkit.SearchShapeKeywordDegradedForTest)
	}

	t.Run("mixed kinds with every meaning slot held", func(t *testing.T) {
		defer holdEverySlot(t, w.served)()
		w.embedder.CallsMu.Lock()
		before := w.embedder.Calls
		w.embedder.CallsMu.Unlock()
		mixed := w.searchAt(t, url.Values{"q": {query}, "kind": {"comment", "document", "ask"}}, cut)
		w.embedder.CallsMu.Lock()
		calls := w.embedder.Calls - before
		w.embedder.CallsMu.Unlock()
		if calls != 0 || mixed.Degraded != contracts.SearchDegradedEmbedderUnavailable || mixed.hit("ask", ask) != nil {
			t.Errorf("the held-slot mixed-kind control made %d embedding calls, degraded %q, hits %+v; want keyword fallback marked %q and no ask",
				calls, mixed.Degraded, mixed.Results, contracts.SearchDegradedEmbedderUnavailable)
		}
		for _, hit := range [][2]string{{"comment", comment}, {"document", document.ID}} {
			if got := mixed.hit(hit[0], hit[1]); got == nil || got.BlockID != nil {
				t.Errorf("the held-slot mixed-kind control answers the %s as %+v, want its keyword hit without a block", hit[0], got)
			}
		}
		requireKeywordBusyRecord(t, w.served, w.database, "the held-slot mixed-kind control", mixed.SearchID, core.SearchOutcomeOKForTest)
	})
}

const cutMeaningStatementMarker = "meaning_ask_candidates"

func TestAPastTimeDocumentKeywordSearchReadsItsNewestVersionsDate(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASVD", "Versioned notes", "Body text.")
	owner := "/api/v1/issues/" + w.issue
	revised := apitest.AsOfUpload(t, w.handler, owner, "revised.md", "# Revised\n\nThe first draft of the tide table.\n")
	kept := apitest.AsOfUpload(t, w.handler, owner, "kept.md", "# Kept\n\nThe only draft of the current chart.\n")
	mark := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, mark.Time())
	if again := apitest.AsOfUpload(t, w.handler, owner, "revised.md", "# Revised\n\nThe second draft of the tide table.\n"); again.ID != revised.ID {
		t.Fatalf("the second upload of revised.md wrote the document %s, want a version of %s", again.ID, revised.ID)
	}
	var versions int
	if err := w.database.Pool.QueryRow(t.Context(), `
		select count(*) from artifact_versions where artifact_id = $1::uuid and created_at < $2 and number = 1`,
		revised.ID, mark.Time()).Scan(&versions); err != nil || versions != 1 {
		t.Fatalf("revised.md's first version is older than the mark %s: %d rows (%v), want 1", mark, versions, err)
	}
	cut := w.Cut(t)
	w.Fill(t, cut)

	every := w.searchAt(t, apitest.Keywords("draft"), cut)
	if every.Degraded != "" || every.hit("document", revised.ID) == nil || every.hit("document", kept.ID) == nil {
		t.Fatalf("the search at the cut, with no updated_since, answers %+v, degraded %q, want both documents by keyword", every.Results, every.Degraded)
	}
	since := apitest.Keywords("draft")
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
