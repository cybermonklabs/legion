//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheArmsHeaderFindsEveryKindForItsOwnSearchAlone holds searchkit.MeaningVectorArmsHeader on a
// server whose fill is done. Each search of the present reads slices of meaning_vectors and names its
// shape +vectors. With "all" it also reads slices of documents and comments and finds the readable
// document that shares no word with the query; with no header, with "on" or with another value it reads
// no slice of a document or a comment, and does not find that document. A search at a past time reads no
// slice, with the header or without it, and the related-item check with its leg to other projects reads
// slices of issues and asks alone, whatever the header says.
//
// Rows of PRIV hold the vectors nearest the query. The reader who may not open PRIV is answered none
// of them, nor is a slice of PRIV read; the control is the same search by a reader who may, whom it
// answers one first. Every slice is within its kind's exact-read bound, so no search needs a graph
// recorded warm. Once the fill is recorded not done, the search with "all" answers by its words alone,
// marked embedder_unavailable, and reads no slice.
func TestTheArmsHeaderFindsEveryKindForItsOwnSearchAlone(t *testing.T) {
	t.Parallel()
	w := newHiddenTwinWorld(t, "the header", hiddenRowsNoMeaningReads, kindLists)
	apitest.MarkMeaningVectorsFillDone(t, w.database)
	graphs(t, w.database)
	w.meaning, w.served.Hooks.BeforeMeaningItem = hiddenRowsExactSlices, w.sawItem
	hiddenRowsMeaningBounds(t, w)
	w.addRowsOfAnotherProject(t)
	w.settle(t)
	w.requireAddedVectors(t, false)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	testserver.SafeHorizon(t, w.served)
	cut := apitest.DatabaseCut(t, w.database)
	apitest.FillTextVersionsPast(t, w.database, cut)

	check := map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}
	const related = "/api/v1/projects/HOME/related"
	w.relatedAnswer(t, related, false, check, hiddenRowsReader)

	send := func(t *testing.T, method, target string, body any, reader, header string) (*httptest.ResponseRecorder, map[string]bool) {
		t.Helper()
		request := apitest.NewDispatchRequest(t, method, target, body, reader)
		if header != "" {
			request.Header.Set(searchkit.MeaningVectorArmsHeader, header)
		}
		w.takeRead()
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		return apitest.WantStatus(t, method+" "+target+" as "+reader, response, http.StatusOK), w.takeRead()
	}
	search := func(t *testing.T, target, reader, header string) (named []string, shape, degraded string, read map[string]bool) {
		t.Helper()
		response, read := send(t, http.MethodGet, target, nil, reader, header)
		var results []displaymodel.SearchResult
		if strings.HasPrefix(target, "/api/v2/") {
			page := apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, response)
			results, degraded = page.Items, page.Degraded
		} else {
			page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			results, degraded = page.Results, page.Degraded
		}
		for _, result := range results {
			named = append(named, result.Kind+" "+result.ID)
		}
		api.ServerDetachedForTest(w.served).Wait()
		return named, oneSearchRecord(t, w.database, "id = $1::uuid", apitest.SearchIDOf(t, target, response)).Shape, degraded, read
	}
	query := fmt.Sprintf("?q=%s&limit=%d", hiddenRowsMeaningQuery, apisearch.SearchMaxLimitForTest)
	present := "/api/v1/search/results" + query
	document := "document " + w.base.document
	for _, row := range []struct {
		name, target, header string
		vectors, document    bool
	}{
		{"no header", present, "", true, false},
		{"another value", present, "off", true, false},
		{"the header for issues and asks", present, "on", true, false},
		{"the header for all kinds", present, "all", true, true},
		{"the header for all kinds on the older route", "/api/v1/search" + query, "all", true, true},
		{"the header for all kinds on the v2 route", "/api/v2/search-results" + query, "all", true, true},
		{"no header at a past time", testserver.WithAsOf(t, present, cut), "", false, false},
		{"the header for all kinds at a past time", testserver.WithAsOf(t, present, cut), "all", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			named, shape, _, read := search(t, row.target, hiddenRowsReader, row.header)
			if got := strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest); got != row.vectors || (len(read) > 0) != row.vectors || slices.Contains(named, document) != row.document {
				t.Errorf("the search ran the shape %q, read the slices %v and answered %s; want the vector arms run: %t, and the document found: %t",
					shape, read, w.labelled(named), row.vectors, row.document)
			}
			if len(named) == 0 {
				t.Error("the search answered nothing, so it shows no hidden row left out")
			}
			for _, item := range named {
				if w.hidden[hiddenRowsReader][item] {
					t.Errorf("the search answered %s, which %s may not read", w.label(item), hiddenRowsReader)
				}
			}
			for slice := range read {
				if strings.HasSuffix(slice, " of PRIV") {
					t.Errorf("the search read the slice %s, whose project %s may not open", slice, hiddenRowsReader)
				}
				if !row.document && (strings.HasPrefix(slice, "document ") || strings.HasPrefix(slice, "comment ")) {
					t.Errorf("the search read the slice %s, want slices of issues and asks alone", slice)
				}
			}
		})
	}
	t.Run("control: the header from a reader of PRIV", func(t *testing.T) {
		named, shape, _, _ := search(t, present, hiddenRowsScopedReader, "all")
		if !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) || len(named) == 0 || !w.hidden[hiddenRowsReader][named[0]] {
			t.Errorf("the search ran the shape %q and answered %s; want one ending in %s and a row of PRIV first", shape, w.labelled(named), searchkit.SearchShapeVectorsForTest)
		}
	})
	t.Run("the related-item check and its leg to other projects", func(t *testing.T) {
		response, read := send(t, http.MethodPost, related, check, hiddenRowsReader, "all")
		offered := apitest.DecodeBody[displaymodel.Suggestions](t, response)
		if !read["issue of HOME"] {
			t.Errorf("the check read the slices %v of meaning_vectors, want HOME's issues among them", read)
		}
		for slice := range read {
			if strings.HasPrefix(slice, "document ") || strings.HasPrefix(slice, "comment ") || strings.HasSuffix(slice, " of PRIV") {
				t.Errorf("the check read the slice %s, want slices of issues and asks of projects %s may open alone", slice, hiddenRowsReader)
			}
		}
		if offered.Search != searchkit.RelatedMeaningAndKeywords || len(offered.Related) == 0 || len(offered.OtherProjects) == 0 {
			t.Errorf("the check searched by %s and offers %d related items and %d questions of other projects, want both by meaning and keywords",
				offered.Search, len(offered.Related), len(offered.OtherProjects))
		}
	})
	t.Run("the header before the fill is done", func(t *testing.T) {
		apitest.SeedExec(t, w.database, "the meaning vector fill not done", `update meaning_vectors_fill set done = false`)
		core.FillRecordReadLastForTest(&w.served.MeaningVectorsFill).Store(int32(core.FillNotDone))
		core.FillRecordReadRereadAtForTest(&w.served.MeaningVectorsFill).Store(0)
		if _, shape, degraded, read := search(t, present, hiddenRowsReader, "all"); strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) || len(read) != 0 || degraded != contracts.SearchDegradedEmbedderUnavailable {
			t.Errorf("the search ran the shape %q, read the slices %v and was marked %q, want its words alone, marked %q", shape, read, degraded, contracts.SearchDegradedEmbedderUnavailable)
		}
	})
}

// TestTheArmsSettingOnAnswersCommentsAndDocumentsByTheirOwnWindows holds a search with
// DISPATCH_MEANING_VECTOR_ARMS on: it reads no vector of a comment or a document, and the comment and the
// document that hold the query's word each answer with the block of their own window. The issue beside
// them, which shares no word with the query, comes from meaning_vectors.
//
// One comment and one document hold the query's word, and another of each is nearer to it by meaning.
// The control is the search with every arm on, where the nearer ones take the one place that an arm's
// list has here, so those with the word rank behind their rank with the setting on.
func TestTheArmsSettingOnAnswersCommentsAndDocumentsByTheirOwnWindows(t *testing.T) {
	t.Parallel()
	const project, word, title, spec = "ONTW", "barnacle", "Rig the schooner", "The rigging plan."
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{ForceMeaningVectorWalk: true, MeaningGraphTuning: func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		if kind.Key == "document" || kind.Key == "comment" {
			kind.L, kind.D, kind.OneProjectDepth = 1, 1, 1
		}
		return kind
	}}, project, title, spec)
	w.embedder.Vectors[word] = apitest.QueryVector()
	w.embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = apitest.AngledVector(0.8, 2)
	upload := func(name, text string) string {
		return apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, name, text).ID
	}
	comment, nearComment := w.Comment(t, "The barnacle count is in."), w.Comment(t, "The keel needs fresh varnish.")
	document, nearDocument := upload("count.md", "The barnacle count by plank.\n"), upload("tides.md", "The almanac lists the tides.\n")
	deps := api.ServerDepsForTest(w.served)
	testserver.WindowOwedOwners(t, *deps)
	for id, vector := range map[string][]float32{comment: apitest.AngledVector(0.9, 3), nearComment: apitest.QueryVector()} {
		w.embedPost(t, "comment", id, vector)
	}
	for id, vector := range map[string][]float32{document: apitest.AngledVector(0.9, 4), nearDocument: apitest.QueryVector()} {
		apitest.EmbedWindowsAs(t, w.database, w.embedder, "document_block", id, vector)
	}
	apitest.ProcessAllPending(t, w.database, w.embedder)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	buildWalkTwinGraphs(t, w.database, project)
	var graphsRead []string
	w.served.Hooks.MeaningArmsInline = true
	w.served.Hooks.BeforeMeaningItem = func(_ context.Context, item core.MeaningItemSeen) []string {
		graphsRead = append(graphsRead, core.MeaningItemSeenGraphForTest(&item))
		return nil
	}
	search := func(t *testing.T, arms core.MeaningVectorArms, query string) (answer displaymodel.SearchResponse, unindexed []displaymodel.SearchResult, shape string) {
		t.Helper()
		deps.MeaningVectorArms, graphsRead = arms, nil
		answer = apitest.SearchResponseOn(t, w.handler, "/api/v1/search/results", "q="+word+query)
		if answer.Degraded != "" {
			t.Fatalf("the search is marked %q, want no mark", answer.Degraded)
		}
		for _, result := range answer.Results {
			if result.Kind == "comment" || result.Kind == "document" {
				unindexed = append(unindexed, result)
			}
		}
		return answer, unindexed, searchShapeOf(t, w.served, w.database, answer.SearchID)
	}
	for _, query := range []string{"", "&kind=comment&kind=document"} {
		t.Run("q="+word+query, func(t *testing.T) {
			onAnswer, on, onShape := search(t, core.MeaningVectorArmsOn, query)
			if len(on) != 2 || apitest.SearchResultOf(onAnswer, "comment", comment) == nil || apitest.SearchResultOf(onAnswer, "document", document) == nil {
				t.Fatalf("with the setting on the search answers the comments and documents %+v, want %s and %s, which hold the word", on, comment, document)
			}
			for _, found := range on {
				if found.BlockID == nil {
					t.Errorf("with the setting on the search answers the %s %s without a block, want the block of its own window", found.Kind, found.ID)
				}
			}
			if slices.Contains(graphsRead, "comment") || slices.Contains(graphsRead, "document") {
				t.Errorf("with the setting on the search read vectors of the kinds %v, want none of comments or documents", graphsRead)
			}
			wantShape := searchkit.SearchShapeMeaningEveryForTest
			if query == "" {
				wantShape += searchkit.SearchShapeVectorsForTest
				if apitest.SearchResultOf(onAnswer, "issue", w.issue) == nil || !slices.Contains(graphsRead, "issue") {
					t.Errorf("with the setting on the search read vectors of the kinds %v and answers %+v, want the issue %s from meaning_vectors", graphsRead, onAnswer.Results, w.issue)
				}
			}
			if onShape != wantShape {
				t.Errorf("with the setting on the search ran as %q, want %q", onShape, wantShape)
			}
			allAnswer, _, _ := search(t, core.MeaningVectorArmsAll, query)
			for kind, ids := range map[string][2]string{"comment": {comment, nearComment}, "document": {document, nearDocument}} {
				before, after := apitest.SearchResultOf(onAnswer, kind, ids[0]), apitest.SearchResultOf(allAnswer, kind, ids[0])
				if after == nil || after.Rank >= before.Rank || apitest.SearchResultOf(allAnswer, kind, ids[1]) == nil {
					t.Errorf("control: with every arm on the search answers the %s with the word as %+v and the nearer one: %t; want it below its rank %v with the setting on, and the nearer one found",
						kind, after, apitest.SearchResultOf(allAnswer, kind, ids[1]) != nil, before.Rank)
				}
			}
		})
	}
}
