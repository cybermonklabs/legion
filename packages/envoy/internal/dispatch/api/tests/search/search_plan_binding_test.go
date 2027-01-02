//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestASearchByMeaningKeepsANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	for _, row := range []struct {
		name string
		arms bool
	}{{"issues and asks", false}, {"every arm on", true}} {
		t.Run(row.name, func(t *testing.T) { requireNowPrivatePlanBindingKept(t, row.arms) })
	}
}

func requireNowPrivatePlanBindingKept(t *testing.T, arms bool) {
	t.Helper()
	const query, unshared, meant = "orrery", "planetarium", "Lantern keeping"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		query: apitest.QueryVector(), unshared: apitest.QueryVector(), apitest.IssueEmbeddingText(meant, ""): apitest.AngledVector(0.9, 2),
	}}
	options := testserver.TestServerOptions{Settle: time.Hour, Embedder: embedder}
	if arms {
		options.MeaningVectorArms = core.MeaningVectorArmsAll
	}
	rig := testserver.NewPrivateProjectRig(t, options)
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	producer := rig.Issue(t, apitest.PrivateTestProject, "First producer", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "Second producer", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Assembly plan", nil)
	byMeaning := rig.Issue(t, apitest.BrokerTestProject, meant, nil)
	testserver.CreateIssueDocument(t, rig.Handler, producer, "plan.md",
		":::plan_task{#hidden-input role=\"implementer\"}\nPrepare the first input.\n:::\n")
	testserver.CreateIssueDocument(t, rig.Handler, public, "plan.md",
		":::plan_task{#public-input role=\"implementer\"}\nPrepare the second input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-hidden-input"
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-input"
	const prose = "ledger before assembly."
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md",
		":::plan_task{#assemble role=\"implementer\" needs=\""+privateRef+" "+publicRef+"\"}\nRecord the orrery "+prose+"\n:::\n")
	testserver.SettleServed(t, rig.Served)
	testserver.WindowOwedOwners(t, rig.Deps)
	apitest.EmbedWindowsAs(t, rig.Database, embedder, "document_block", plan.ID, apitest.AngledVector(0.95, 3))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	testserver.RefreshTermStats(t, rig.Database, apitest.BrokerTestProject)
	graphs(t, rig.Database)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.FillTextVersionsPast(t, rig.Database, cut)

	get := func(t *testing.T, token, path string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodGet, path, token, nil)
		request.Header.Set("Dispatch-Trees", "1")
		response := rig.Serve(request)
		apitest.RequireTaken(t, "read "+path, response, http.StatusOK)
		return response
	}
	check := func(t *testing.T, token string) {
		t.Helper()
		requireSnippet := func(name, snippet, tree string) {
			t.Helper()
			for part, text := range map[string]string{"snippet": snippet, "snippet tree": tree} {
				for _, typed := range []string{prose, publicRef, privateRef} {
					if !strings.Contains(text, typed) {
						t.Errorf("%s: the %s lost %q, which the plan's author typed: %s", name, part, typed, text)
					}
				}
			}
		}
		searched := func(path string) (*httptest.ResponseRecorder, displaymodel.SearchResponse) {
			t.Helper()
			response := get(t, token, path)
			found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			api.ServerDetachedForTest(rig.Served).Wait()
			requireMeaningQueueRan(t, path, oneSearchRecord(t, rig.Database, "id = $1::uuid", found.SearchID).Shape)
			return response, found
		}
		const results = "/api/v1/search/results?q="
		response, found := searched(results + query)
		hit := apitest.SearchResultOf(found, "document", plan.ID)
		if hit == nil || apitest.SearchResultOf(found, "issue", byMeaning) == nil || found.Degraded != "" {
			t.Fatalf("the search answered no plan %s beside the issue %s found by meaning: %s", plan.ID, byMeaning, response.Body)
		}
		requireSnippet("the search", hit.Snippet, string(hit.SnippetTree))

		response, found = searched(testserver.WithAsOf(t, results+query, cut))
		hit = apitest.SearchResultOf(found, "document", plan.ID)
		if hit == nil || apitest.SearchResultOf(found, "issue", byMeaning) == nil || found.Degraded != "" {
			t.Fatalf("the search at the cut answered no plan %s beside the issue %s found by meaning: %s", plan.ID, byMeaning, response.Body)
		}
		requireSnippet("the search at the cut", hit.Snippet, string(hit.SnippetTree))

		response, found = searched(results + unshared)
		hit = apitest.SearchResultOf(found, "document", plan.ID)
		if (hit != nil) != arms || found.Degraded != "" {
			t.Fatalf("the search that shares no word with the plan %s finds it: %t, want %t: %s", plan.ID, hit != nil, arms, response.Body)
		}
		if hit != nil {
			requireSnippet("the search by meaning alone", hit.Snippet, string(hit.SnippetTree))
		}

		request := rig.Caller.Presenting(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/related-searches", token, map[string]any{"title": query})
		request.Header.Set("Dispatch-Trees", "1")
		response = rig.Serve(request)
		apitest.RequireTaken(t, "the related check", response, http.StatusOK)
		related := apitest.DecodeBody[displaymodel.Suggestions](t, response)
		at := slices.IndexFunc(related.Related, func(item displaymodel.WriteSuggestion) bool {
			return item.Kind == "document" && item.ID == plan.ID
		})
		if at < 0 || related.Search != searchkit.RelatedMeaningAndKeywords {
			t.Fatalf("the related check did not find the plan %s with its meaning stage: %s", plan.ID, response.Body)
		}
		requireSnippet("the related check", related.Related[at].Snippet, string(related.Related[at].SnippetTree))
	}
	t.Run("before-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken) })
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { check(t, apitest.NamingToken) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken) })
}
