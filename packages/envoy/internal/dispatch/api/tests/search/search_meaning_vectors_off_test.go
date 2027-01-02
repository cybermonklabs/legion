//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheArmsSettingOffDarkensTheReadSideAlone holds DISPATCH_MEANING_VECTOR_ARMS off
// (Deps.MeaningVectorArms): the server sends, for a search of documents and comments, the statement
// main sent before the arms - the set's own meaning forms, whose issue and ask arms walk
// the graphs of embeddings and whose documents and comments take the meaning of their own windows,
// named by their shape alone (runMeaningSearch adds +vectors exactly where its meaning queue runs)
// and marked nothing - for a small project and for a large one whose graphs the database records as
// read by a prewarm's pass. The world's comment and document share no word with the query, so that
// statement finds neither.
//
// With the arms off only the read side goes dark: in each off case a hiding write still deletes its
// owner's copies in its own transaction, and the maintenance pass's stale-copy sweep still deletes a
// stale copy. So a partition is current when the arms are turned on.
//
// The control is the same search on a server with every arm on: its queue reads
// the small project exactly and walks the large one's graphs, recorded read, names +vectors, and
// finds the comment and the document by meaning alone. It shows the switch took effect while the
// writes carried on.
func TestTheArmsSettingOffDarkensTheReadSideAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		arms          core.MeaningVectorArms
		bound         int64
	}{
		{"off, a small project", "VOFS", core.MeaningVectorArmsOff, 0},
		{"off, a large project", "VOFL", core.MeaningVectorArmsOff, -1},
		{"control: every arm, a small project", "VONS", core.MeaningVectorArmsAll, 0},
		{"control: every arm, a large project", "VONL", core.MeaningVectorArmsAll, -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := buildVectorArmWorld(t, row.project, testserver.TestServerOptions{MeaningVectorArms: row.arms, MeaningVectorExactWindows: row.bound})
			graphs(t, w.database)
			if row.bound < 0 {
				w.prewarm(t, row.project)
			}
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			comments, documents, shape, degraded := w.meaningMarked(t, target)
			if row.arms != core.MeaningVectorArmsOff {
				if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) ||
					shape != searchkit.SearchShapeMeaningScopedForTest+searchkit.SearchShapeVectorsForTest || degraded != "" {
					t.Fatalf("control: with every arm on the search answered the comments %v and documents %v with shape %q marked %q; want both by meaning, %q, unmarked",
						comments, documents, shape, degraded, searchkit.SearchShapeMeaningScopedForTest+searchkit.SearchShapeVectorsForTest)
				}
				return
			}
			if len(comments) != 0 || len(documents) != 0 || shape != searchkit.SearchShapeMeaningScopedForTest || degraded != "" {
				t.Errorf("with the arms off the search answered the comments %v and documents %v with shape %q marked %q; want main's statement: none, %q, unmarked",
					comments, documents, shape, degraded, searchkit.SearchShapeMeaningScopedForTest)
			}
			armsOffWritesCarryOn(t, w)
		})
	}
}

// TestTheArmsHeaderTurnsTheVectorArmsOnForItsOwnSearchAlone holds searchkit.MeaningVectorArmsHeader on
// a server whose fill is done and whose DISPATCH_MEANING_VECTOR_ARMS is off. A search without the
// header, one at a past time, and the related-item check with its leg to other projects, which sends
// it, read no slice of meaning_vectors. A search of the present that sends it does and names its shape
// +vectors. With "all" it also finds the readable document that shares no word with the query; with
// "on" it reads no slice of a document or a comment, and does not find that document.
//
// Rows of PRIV hold the vectors nearest the query. The reader who may not open PRIV is answered none
// of them, nor is a slice of PRIV read; the control is the same search by a reader who may, whom it
// answers one first. The control of the related-item check is the same check with the setting on.
// Every slice is within its kind's exact-read bound, so no search needs a graph recorded warm.
func TestTheArmsHeaderTurnsTheVectorArmsOnForItsOwnSearchAlone(t *testing.T) {
	t.Parallel()
	w := newHiddenTwinWorld(t, "the setting off", hiddenRowsArmsOff, kindLists)
	apitest.MarkMeaningVectorsFillDone(t, w.database)
	graphs(t, w.database)
	w.meaning, w.served.Hooks.BeforeMeaningItem = hiddenRowsExactSlices, w.sawItem
	(*api.ServerDepsForTest(w.served)).MeaningVectorArms = core.MeaningVectorArmsOn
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
	(*api.ServerDepsForTest(w.served)).MeaningVectorArms = core.MeaningVectorArmsOff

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
	search := func(t *testing.T, target, reader, header string) (named []string, shape string, read map[string]bool) {
		t.Helper()
		response, read := send(t, http.MethodGet, target, nil, reader, header)
		var results []displaymodel.SearchResult
		if strings.HasPrefix(target, "/api/v2/") {
			results = apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, response).Items
		} else {
			results = apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results
		}
		for _, result := range results {
			named = append(named, result.Kind+" "+result.ID)
		}
		api.ServerDetachedForTest(w.served).Wait()
		return named, oneSearchRecord(t, w.database, "id = $1::uuid", apitest.SearchIDOf(t, target, response)).Shape, read
	}
	query := fmt.Sprintf("?q=%s&limit=%d", hiddenRowsMeaningQuery, apisearch.SearchMaxLimitForTest)
	present := "/api/v1/search/results" + query
	document := "document " + w.base.document
	for _, row := range []struct {
		name, target, header string
		vectors, document    bool
	}{
		{"no header", present, "", false, false},
		{"another value", present, "off", false, false},
		{"the header", present, "on", true, false},
		{"the header on a search of documents alone", "/api/v1/search/results?q=tidewater&kind=document", "on", false, true},
		{"the header for all kinds", present, "all", true, true},
		{"the header for all kinds on the older route", "/api/v1/search" + query, "all", true, true},
		{"the header for all kinds on the v2 route", "/api/v2/search-results" + query, "all", true, true},
		{"no header at a past time", testserver.WithAsOf(t, present, cut), "", false, false},
		{"the header for all kinds at a past time", testserver.WithAsOf(t, present, cut), "all", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			named, shape, read := search(t, row.target, hiddenRowsReader, row.header)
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
		named, shape, _ := search(t, present, hiddenRowsScopedReader, "all")
		if !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) || len(named) == 0 || !w.hidden[hiddenRowsReader][named[0]] {
			t.Errorf("the search ran the shape %q and answered %s; want one ending in %s and a row of PRIV first", shape, w.labelled(named), searchkit.SearchShapeVectorsForTest)
		}
	})
	t.Run("the related-item check and its leg to other projects", func(t *testing.T) {
		response, read := send(t, http.MethodPost, related, check, hiddenRowsReader, "all")
		offered := apitest.DecodeBody[displaymodel.Suggestions](t, response)
		if len(read) != 0 {
			t.Errorf("the check read the slices %v of meaning_vectors, want none", read)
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
		if _, shape, read := search(t, present, hiddenRowsReader, "all"); strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) || len(read) != 0 {
			t.Errorf("the search ran the shape %q and read the slices %v, want main's statement", shape, read)
		}
	})
}

// TestTheArmsSettingOnAnswersCommentsAndDocumentsAsOffDoes holds a search with
// DISPATCH_MEANING_VECTOR_ARMS on to the comments and documents of the same search with it off: the
// same ones, each with the rank and the block that its own windows give it. The issue beside them,
// which shares no word with the query, comes from meaning_vectors.
//
// One comment and one document hold the query's word, and another of each is nearer to it by meaning.
// The control is the search with every arm on, where the nearer ones take the one place that an arm's
// list has here, so those with the word rank behind them by meaning.
func TestTheArmsSettingOnAnswersCommentsAndDocumentsAsOffDoes(t *testing.T) {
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
			offAnswer, off, offShape := search(t, core.MeaningVectorArmsOff, query)
			if len(off) != 2 || apitest.SearchResultOf(offAnswer, "comment", comment) == nil || apitest.SearchResultOf(offAnswer, "document", document) == nil {
				t.Fatalf("with the setting off the search answers the comments and documents %+v, want %s and %s, which hold the word", off, comment, document)
			}
			onAnswer, on, onShape := search(t, core.MeaningVectorArmsOn, query)
			if !reflect.DeepEqual(on, off) {
				t.Errorf("with the setting on the search answers the comments and documents\n%+v, want them as with the setting off,\n%+v", on, off)
			}
			if onAnswer.Total != offAnswer.Total || onAnswer.Reachable != offAnswer.Reachable {
				t.Errorf("with the setting on the search counts %d and reaches %d, want %d and %d as with the setting off", onAnswer.Total, onAnswer.Reachable, offAnswer.Total, offAnswer.Reachable)
			}
			if slices.Contains(graphsRead, "comment") || slices.Contains(graphsRead, "document") {
				t.Errorf("with the setting on the search read vectors of the kinds %v, want none of comments or documents", graphsRead)
			}
			wantShape := offShape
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
				before, after := apitest.SearchResultOf(offAnswer, kind, ids[0]), apitest.SearchResultOf(allAnswer, kind, ids[0])
				if after == nil || after.Rank >= before.Rank || apitest.SearchResultOf(allAnswer, kind, ids[1]) == nil {
					t.Errorf("control: with every arm on the search answers the %s with the word as %+v and the nearer one: %t; want it below its rank %v with the setting off, and the nearer one found",
						kind, after, apitest.SearchResultOf(allAnswer, kind, ids[1]) != nil, before.Rank)
				}
			}
		})
	}
}

func armsOffWritesCarryOn(t *testing.T, w *vectorArmWorld) {
	t.Helper()
	ctx := context.Background()
	count := func(sql string, arguments ...any) int {
		t.Helper()
		var n int
		if err := w.database.Pool.QueryRow(ctx, sql, arguments...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	copiesOf := func(owner string) int {
		t.Helper()
		return count(`select count(*) from meaning_vectors where project_key = $1 and owner_id = $2`, w.project, owner)
	}
	if n := copiesOf(w.comment); n == 0 {
		t.Fatal("the comment has no copy before its delete, so the hide reads nothing")
	}
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+w.comment, nil, "alice")
	if n := copiesOf(w.comment); n != 0 {
		t.Errorf("with the arms off the comment's delete left %d copies in %s, want none", n, w.project)
	}
	const stale = "5c5c5c5c-5c5c-45c5-85c5-5c5c5c5c5c5c"
	apitest.SeedExec(t, w.database, "plant a stale copy", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select project_key, kind, $2 || '#b1', $2, author_kind, model, embedding from meaning_vectors
		 where project_key = $1 and kind = 'document_block' limit 1`, w.project, stale)
	if n := copiesOf(stale); n != 1 {
		t.Fatalf("the planted stale copy stands %d times, want once", n)
	}
	usecases.MaintenancePassForTest(ctx, w.database.Pool)
	if n := copiesOf(stale); n != 0 {
		t.Errorf("with the arms off the maintenance pass left the stale copy (%d), want it deleted", n)
	}
}
