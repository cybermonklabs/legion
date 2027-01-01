//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestTheRelatedCheckReachesItsNearestIssueAtItsOneProjectDepth(t *testing.T) {
	t.Parallel()
	const project = "HOME"
	query := (search.RelatedRequest{Title: walkTwinCheckTitle, Text: walkTwinCheckText}).CheckText()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Embedder: embedder, MeaningVectorArms: true, MeaningVectorExactWindows: 1,
	})
	apitest.CreateSuggestionProject(t, handler, project)
	served.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		if kind.Key == "issue" {
			kind.L, kind.D, kind.OneProjectDepth = 5, 5, 15
		}
		return kind
	}
	for n := range 10 {
		title := fmt.Sprintf("Meridian gauge %d", n+1)
		embedder.Vectors[apitest.IssueEmbeddingText(title, "")] = walkTwinDecoy(0.6+float64(n)/1000, 2+n, 1500+n)
		apitest.CreateSearchIssue(t, handler, project, title, "")
	}
	const title = "Sextant calibration record"
	embedder.Vectors[apitest.IssueEmbeddingText(title, "")] = apitest.AngledVector(0.8, 40)
	nearest := apitest.CreateSearchIssue(t, handler, project, title, "")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(served)))
	apitest.ProcessAllPending(t, database, embedder)
	buildWalkTwinGraphs(t, database, project)

	response := apitest.WantStatus(t, "the related-item check of HOME", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/projects/HOME/related", map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, "alice"), http.StatusOK)
	offered := apitest.DecodeBody[displaymodel.Suggestions](t, response)
	if !slices.ContainsFunc(offered.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == nearest }) {
		t.Errorf("the related-item check of HOME offered %v without %s, the nearest issue by its full vector, which its walk reaches only at the one-project depth (search %s)",
			offered.Related, nearest, offered.Search)
	}

	exactOptions := testserver.TestServerOptions{Store: database, Embedder: embedder, MeaningVectorArms: true, MeaningVectorExactWindows: 1 << 30}
	exact, _, _, _ := testserver.NewRegisteredTestServer(t, exactOptions)
	reference := apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, "the exact related-item check of HOME",
		apitest.DispatchRequest(t, exact, http.MethodPost, "/api/v1/projects/HOME/related",
			map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, "alice"), http.StatusOK))
	if !slices.ContainsFunc(reference.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == nearest }) {
		t.Fatalf("the exact related-item check offered %v without its nearest issue %s", reference.Related, nearest)
	}
}

func relatedQueueOptions(embedder embed.Embedder) testserver.TestServerOptions {
	return testserver.TestServerOptions{Embedder: embedder, MeaningVectorArms: true, Clock: clocktest.Held()}
}

func failTheReachRead(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "make the reach unavailable", `alter table public.meaning_vectors_residency rename to unavailable_residency`)
}

func loseTheFillRecord(t *testing.T, database *store.Store, served *api.ServerForTest) (restore func()) {
	t.Helper()
	forget := func() {
		core.FillRecordReadLastForTest(&served.MeaningVectorsFill).Store(int32(core.FillNotDoneForTest))
		core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
	}
	apitest.SeedExec(t, database, "take the fill's record away", `alter table public.meaning_vectors_fill rename to meaning_vectors_fill_away`)
	forget()
	return func() {
		t.Helper()
		apitest.SeedExec(t, database, "bring the fill's record back", `alter table public.meaning_vectors_fill_away rename to meaning_vectors_fill`)
		forget()
	}
}

// A related-item check whose meaning queue left slices out answers by keywords and says that meaning
// search failed, since its contract has no word for a part of the meaning half. So does one that
// cannot read whether the vector fill is done, which must not read the graphs of every project
// instead. The same check with the queue whole says meaning and keywords, the control.
func TestARelatedCheckWhoseMeaningQueueLeftSlicesOutAnswersByKeywords(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, relatedQueueOptions(&apitest.FakeEmbedder{}))
	apitest.CreateSuggestionProject(t, handler, "HOME")
	key := apitest.CreateSearchIssue(t, handler, "HOME", "Zeppelin hangar planning", "")
	check := func(what string) displaymodel.Suggestions {
		t.Helper()
		return apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, what, apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v1/projects/HOME/related", map[string]any{"title": "Zeppelin hangar"}, "alice"), http.StatusOK))
	}
	if whole := check("control: the check with its queue whole"); whole.Search != searchkit.RelatedMeaningAndKeywords || whole.SearchNote != "" {
		t.Fatalf("control: the check with its queue whole says %q, %q, want %q and no note", whole.Search, whole.SearchNote, searchkit.RelatedMeaningAndKeywords)
	}
	byKeywords := func(what string) {
		t.Helper()
		partial := check(what)
		if note := searchkit.RelatedKeywordsOnlyNoteForTest(searchkit.RelatedReasonMeaningFailed, ""); partial.Search != searchkit.RelatedKeywordsOnly || partial.SearchNote != note {
			t.Errorf("%s says %q, %q, want %q, %q", what, partial.Search, partial.SearchNote, searchkit.RelatedKeywordsOnly, note)
		}
		if !slices.ContainsFunc(partial.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == key }) {
			t.Errorf("%s offers %+v, want %s", what, partial.Related, key)
		}
	}
	restore := loseTheFillRecord(t, database, served)
	byKeywords("the check that cannot read the fill's record")
	restore()
	failTheReachRead(t, database)
	byKeywords("the check whose queue left slices out")
}

// A cross-project leg whose meaning queue left slices out fails, so the check drops it as a failed
// read, as crossProjectDropReason names it, and so does one that cannot read whether the vector fill
// is done. The same leg with the queue whole offers the other
// project's answered question, the control.
func TestACrossProjectLegWhoseMeaningQueueLeftSlicesOutFails(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, relatedQueueOptions(embedder))
	apitest.CreateSuggestionProject(t, handler, "HOME")
	apitest.CreateSuggestionProject(t, handler, "OTHER")
	owner := apitest.CreateSearchIssue(t, handler, "OTHER", "Backlog runbook", "What to do when the backlog grows.")
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)
	ctx := core.WithHeldViewer(t.Context(), apitest.EveryProjectViewer)
	leg := func() ([]displaymodel.SearchResult, error) {
		return api.ServerRelatedOtherProjectsForTest(served, ctx, apitest.QueryVector(), "HOME", embedder.Identity(), apitest.EveryProjectViewer, nil)
	}
	if whole, err := leg(); err != nil || !slices.ContainsFunc(whole, func(result displaymodel.SearchResult) bool { return result.ID == offered }) {
		t.Fatalf("control: the leg with its queue whole answers %+v, %v, want the answered question %s", whole, err, offered)
	}
	fails := func(what string) {
		t.Helper()
		if partial, err := leg(); err == nil || searchkit.CrossProjectDropReasonForTest(ctx, err) != searchkit.CrossProjectReadFailed {
			t.Errorf("%s answers %d questions and the error %v, want a failed read", what, len(partial), err)
		}
	}
	restore := loseTheFillRecord(t, database, served)
	fails("the leg that cannot read the fill's record")
	restore()
	failTheReachRead(t, database)
	fails("the leg whose meaning queue left slices out")
}
