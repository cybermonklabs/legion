//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func relatedWrites(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, table := range []string{"issues", "asks", "write_suggestions", "related_checks"} {
		var count int
		if err := database.Pool.QueryRow(context.Background(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		counts[table] = count
	}
	return counts
}

func expectNothingWritten(t *testing.T, database *store.Store, before map[string]int) {
	t.Helper()
	if after := relatedWrites(t, database); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("row counts went from %v to %v, want the no-write route to write nothing", before, after)
	}
}

func TestRelatedRouteWithATitleFindsTheRareWordMatchAndWritesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "RGET")
	for index := range 30 {
		apitest.CreateSearchIssue(t, handler, "RGET", fmt.Sprintf("Dashboard tile quo%c%cvex", 'a'+index/26, 'a'+index%26), "")
	}
	target := apitest.CreateSearchIssue(t, handler, "RGET", "Dashboard ledger for zymurgy batches", "")
	before := relatedWrites(t, database)

	suggestions := apitest.RelatedSearch(t, handler, "RGET", map[string]any{"title": "Zymurgy ledger totals are wrong on the dashboard"})
	if suggestions.Outcome != "found" || !slices.Equal(apitest.RelatedOwners(suggestions), []string{target}) {
		t.Fatalf("suggestions = %+v, want %s alone, found", suggestions, target)
	}
	if suggestions.Search != "keywords_only" || suggestions.SearchNote != "meaning search is off on this server" {
		t.Fatalf("suggestions = %+v, want keywords only, meaning search being off", suggestions)
	}
	expectNothingWritten(t, database, before)
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestRelatedSuggestionPreservesANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	const privateTask = "hidden-input"
	producer := testserver.PrivatePlanProducer(t, rig, privateTask)
	public := rig.Issue(t, apitest.BrokerTestProject, "Second producer", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Assembly plan", nil)
	testserver.CreateIssueDocument(t, rig.Handler, public, "plan.md",
		":::plan_task{#public-input role=\"implementer\"}\nPrepare the second input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-" + privateTask
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-input"
	const publicProse = "ledger before assembly."
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "plan.md",
		":::plan_task{#assemble role=\"implementer\" needs=\""+privateRef+" "+publicRef+"\" issue=\"dispatch://"+producer+"\"}\n"+
			"Record the orrery "+publicProse+"\n:::\n")
	testserver.SettleServed(t, rig.Served)
	testserver.RefreshTermStats(t, rig.Database, apitest.BrokerTestProject)

	producerPath := "/api/v1/issues/" + producer
	path := "/api/v2/projects/" + apitest.BrokerTestProject + "/related-searches"
	check := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodPost, path, token, map[string]any{"title": "orrery", "keywords_only": true})
		request.Header.Set("Dispatch-Trees", "1")
		response := rig.Serve(request)
		apitest.RequireTaken(t, "find the public plan by its prose", response, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.Suggestions](t, response)
		i := slices.IndexFunc(answer.Related, func(item displaymodel.WriteSuggestion) bool {
			return item.Kind == "document" && item.ID == plan.ID && item.Owner.Key == consumer
		})
		if answer.Outcome != searchkit.RelatedFoundForTest || answer.Search != searchkit.RelatedKeywordsOnlyForTest || i < 0 {
			t.Fatalf("related check did not find public plan %s by its prose: %s", plan.ID, response.Body)
		}
		item := answer.Related[i]
		for _, part := range []struct{ name, text string }{
			{"snippet", item.Snippet}, {"snippet_tree", string(item.SnippetTree)},
		} {
			if !strings.Contains(part.text, publicProse) || !strings.Contains(part.text, publicRef) {
				t.Errorf("%s lost the public prose or visible binding %q: %s", part.name, publicRef, part.text)
			}
			if !strings.Contains(part.text, privateRef) {
				t.Errorf("%s lost the typed binding %q: %s", part.name, privateRef, part.text)
			}
			if !strings.Contains(html.UnescapeString(part.text), "dispatch://"+producer+`"`) {
				t.Errorf("%s lost the typed issue attribute: %s", part.name, part.text)
			}
		}
		testserver.AssertPrivatePlanDetailsHidden(t, response.Body.String(), seesPrivate)
	}

	apitest.RequireTaken(t, "outsider can initially read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusOK)
	if !t.Run("before-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken, true) }) {
		t.FailNow()
	}
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "outsider can no longer read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "authorized reader can still read the producer",
		rig.Send(t, apitest.NamingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	if !t.Run("authorized-after-privacy-change", func(t *testing.T) { check(t, apitest.NamingToken, true) }) {
		t.FailNow()
	}
	t.Run("outsider-after-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken, false) })
}

// If this test fails because it is brittle, delete it.
func TestRelatedRoutePostChecksALongSpec(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "RPOST")
	target := apitest.CreateSearchIssue(t, handler, "RPOST", "Brewing records", "Our zymurgy fermentation log.")
	apitest.CreateSearchIssue(t, handler, "RPOST", "Harbour crane schedule", "")
	before := relatedWrites(t, database)

	spec := strings.Repeat("Notes about the weather today. ", 300) + "The zymurgy fermentation totals drift."
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/RPOST/related", map[string]any{
		"title": "Quarterly notes", "text": spec,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("POST related: status=%d body=%s", response.Code, response.Body.String())
	}
	suggestions := apitest.DecodeBody[apitest.TestSuggestions](t, response)
	if suggestions.Outcome != "found" || !slices.Equal(apitest.RelatedOwners(suggestions), []string{target}) {
		t.Fatalf("suggestions = %+v, want %s alone, its spec holding the words at the long text's end", suggestions, target)
	}
	expectNothingWritten(t, database, before)
}

// If this test fails because it is brittle, delete it.
func TestRelatedRouteExcludeIssueLeavesItsOwnItemsOut(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "REXCL")
	apitest.CreateSuggestionProject(t, handler, "ROTHER")
	excluded := apitest.CreateSearchIssue(t, handler, "REXCL", "Zymurgy ledger drifts", "")
	addIssueComment(t, handler, excluded, "The zymurgy ledger drifted again.")
	other := apitest.CreateSearchIssue(t, handler, "REXCL", "Zymurgy ledger totals", "")
	elsewhere := apitest.CreateSearchIssue(t, handler, "ROTHER", "Unrelated", "")
	before := relatedWrites(t, database)

	check := map[string]any{"title": "Zymurgy ledger"}
	if owners := apitest.RelatedOwners(apitest.RelatedSearch(t, handler, "REXCL", check)); !slices.Contains(owners, excluded) {
		t.Fatalf("related owners without exclude_issue = %v, want %s among them", owners, excluded)
	}
	check["exclude_issue"] = excluded
	suggestions := apitest.RelatedSearch(t, handler, "REXCL", check)
	for _, item := range suggestions.Related {
		if item.Owner.Key == excluded || item.ID == excluded {
			t.Fatalf("related = %+v, want nothing of %s", suggestions.Related, excluded)
		}
	}
	if !slices.Contains(apitest.RelatedOwners(suggestions), other) {
		t.Fatalf("related owners = %v, want %s", apitest.RelatedOwners(suggestions), other)
	}
	expectNothingWritten(t, database, before)

	for _, key := range []string{elsewhere, "REXCL-99", "not-a-key"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/REXCL/related", map[string]any{
			"title": "Zymurgy ledger", "exclude_issue": key,
		}, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"EXCLUDE_ISSUE_INPUT"`) {
			t.Fatalf("exclude_issue %s: status=%d body=%s, want 400 EXCLUDE_ISSUE_INPUT", key, response.Code, response.Body.String())
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestRelatedRouteKeywordsOnlySkipsMeaning(t *testing.T) {
	t.Parallel()
	const title, text = "Nightly backups overrun their window", "Nightly snapshots finish late"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(title, ""): apitest.AngledVector(0.9, 2),
		text:                                  apitest.QueryVector(),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, RelatedBound: apitest.MeaningVerdictBound(t)})
	apitest.CreateSuggestionProject(t, handler, "RKEY")
	key := apitest.CreateSearchIssue(t, handler, "RKEY", title, "")
	apitest.ProcessAllPending(t, database, embedder)
	before := relatedWrites(t, database)

	if meaning := apitest.RelatedSearch(t, handler, "RKEY", map[string]any{"title": text}); meaning.Search != "meaning_and_keywords" {
		t.Fatalf("suggestions without keywords_only = %+v, want the meaning search to answer", meaning)
	}
	embedder.CallsMu.Lock()
	calls := embedder.Calls
	embedder.CallsMu.Unlock()
	suggestions := apitest.RelatedSearch(t, handler, "RKEY", map[string]any{"title": text, "keywords_only": true})
	if suggestions.Outcome != "found" || suggestions.Search != "keywords_only" || suggestions.SearchNote != "keywords only was asked for" ||
		!slices.Contains(apitest.RelatedOwners(suggestions), key) {
		t.Fatalf("suggestions = %+v, want %s found by keywords only, as asked", suggestions, key)
	}
	embedder.CallsMu.Lock()
	defer embedder.CallsMu.Unlock()
	if embedder.Calls != calls {
		t.Fatalf("the embedder was called %d times for a keywords-only check, want none", embedder.Calls-calls)
	}
	expectNothingWritten(t, database, before)
}

// If this test fails because it is brittle, delete it.
func TestRelatedRouteBlankTextIsNotMadeAndAnUnknownProjectIs404(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "RBARE")
	apitest.CreateSearchIssue(t, handler, "RBARE", "Zymurgy ledger drifts", "")
	before := relatedWrites(t, database)

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/RBARE/related-searches", map[string]any{"title": ""}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("a blank check: status=%d body=%s", response.Code, response.Body.String())
	}
	if body := response.Body.String(); !strings.Contains(body, `"related":[]`) {
		t.Fatalf("a blank check's body = %s, want related as an empty array", body)
	}
	suggestions := apitest.DecodeBody[apitest.TestSuggestions](t, response)
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the text holds no word to search for" || suggestions.Search != "" {
		t.Fatalf("a blank check = %+v, want not made for a blank text", suggestions)
	}
	expectNothingWritten(t, database, before)

	for _, target := range []string{"/api/v1/projects/NOPE/related", "/api/v2/projects/NOPE/related-searches"} {
		missing := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]string{"title": "Zymurgy"}, "alice")
		if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"PROJECT_NOT_FOUND"`) {
			t.Fatalf("%s of an unknown project: status=%d body=%s, want 404 PROJECT_NOT_FOUND", target, missing.Code, missing.Body.String())
		}
	}
}

func TestRelatedItemsListOpenIssuesBeforeAnyOtherItem(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateSuggestionProject(t, handler, "RORDER")
	const subject = "zymurgy ledger reconciliation drifts after a gnomon reseat"
	byTitle := apitest.CreateSearchIssue(t, handler, "RORDER", "The "+subject, "")
	bySpec := apitest.CreateSearchIssue(t, handler, "RORDER", "Ledger tail", "The "+subject+" every night.")
	byComment := apitest.CreateSearchIssue(t, handler, "RORDER", "Ledger notes", "")
	addIssueComment(t, handler, byComment, "Seen again: the "+subject+".")
	closed := apitest.CreateSearchIssue(t, handler, "RORDER", "Closed: the "+subject, "")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]string{
		"status": "done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}
	document := testserver.UploadProjectDocument(t, handler, "RORDER", "ledger-notes.md",
		"# Ledger notes\n\nThe "+subject+", every night, for a week.\n")
	ask := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks", map[string]any{
		"question": "Does the " + subject + " matter for the quarter?",
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("open the document ask: status=%d body=%s", ask.Code, ask.Body.String())
	}

	suggestions := apitest.RelatedSearch(t, handler, "RORDER", map[string]any{"title": "The " + subject})
	owners := apitest.RelatedOwners(suggestions)
	if len(owners) != searchkit.SuggestionRelatedCountForTest {
		t.Fatalf("related owners = %v, want %d of them", owners, searchkit.SuggestionRelatedCountForTest)
	}
	for _, key := range []string{byTitle, bySpec, byComment} {
		if !slices.Contains(owners, key) {
			t.Fatalf("related owners = %v, want the open issue %s among them", owners, key)
		}
	}
	if slices.Contains(owners, closed) {
		t.Fatalf("related owners = %v, want the done issue %s after every open one", owners, closed)
	}
	for _, item := range suggestions.Related {
		if item.Owner.Kind != "issue" {
			t.Fatalf("related = %+v, want nothing a project document holds before an open issue", suggestions.Related)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestRelatedRouteExcludeIssuesLeavesEveryNamedIssueOut(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "REXCLS")
	const subject = "zymurgy ledger reconciliation drifts"
	parent := apitest.CreateSearchIssue(t, handler, "REXCLS", "The "+subject, "")
	child := apitest.CreateSearchIssue(t, handler, "REXCLS", "The "+subject+" nightly", "")
	keeper := apitest.CreateSearchIssue(t, handler, "REXCLS", "The "+subject+" at the quarter", "")
	before := relatedWrites(t, database)

	check := map[string]any{"title": "The " + subject}
	if owners := apitest.RelatedOwners(apitest.RelatedSearch(t, handler, "REXCLS", check)); len(owners) != 3 {
		t.Fatalf("related owners without an exclusion = %v, want all three", owners)
	}
	check["exclude_issues"] = []string{parent, child}
	suggestions := apitest.RelatedSearch(t, handler, "REXCLS", check)
	if owners := apitest.RelatedOwners(suggestions); !slices.Equal(owners, []string{keeper}) {
		t.Fatalf("related owners = %v, want only %s", owners, keeper)
	}
	expectNothingWritten(t, database, before)

	single := apitest.RelatedSearch(t, handler, "REXCLS", map[string]any{"title": "The " + subject, "exclude_issue": parent})
	if owners := apitest.RelatedOwners(single); slices.Contains(owners, parent) {
		t.Fatalf("related owners = %v, want nothing of %s", owners, parent)
	}

	body := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/REXCLS/related", map[string]any{
		"title": "The " + subject, "exclude_issues": []string{parent, child},
	}, "alice")
	if body.Code != http.StatusOK {
		t.Fatalf("POST with exclude_issues: status=%d body=%s", body.Code, body.Body.String())
	}
	if owners := apitest.RelatedOwners(apitest.DecodeBody[apitest.TestSuggestions](t, body)); !slices.Equal(owners, []string{keeper}) {
		t.Fatalf("POST related owners = %v, want only %s", owners, keeper)
	}
	tooMany := make([]string, search.RelatedExcludeLimitForTest+1)
	for index := range tooMany {
		tooMany[index] = keeper
	}
	for _, list := range [][]string{{"REXCLS-99"}, {"not-a-key"}, tooMany} {
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/REXCLS/related", map[string]any{
			"title": "The " + subject, "exclude_issues": list,
		}, "alice")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"EXCLUDE_ISSUE_INPUT"`) {
			t.Fatalf("exclude_issues %d keys: status=%d body=%s, want 400 EXCLUDE_ISSUE_INPUT",
				len(list), refused.Code, refused.Body.String())
		}
	}
}

func TestRelatedRouteExcludedIssuesLeaveTheSearchWindowNotJustItsResults(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "RWIN")
	const keeperWord = "zymurgy"
	keeper := apitest.CreateSearchIssue(t, handler, "RWIN", "Ledger totals in "+keeperWord, "")
	words := []string{keeperWord}
	excluded := make([]string, 0, searchkit.SuggestionSearchDepthForTest+1)
	for index := range searchkit.SuggestionSearchDepthForTest + 1 {
		first, second := fmt.Sprintf("quo%cvex", 'a'+index), fmt.Sprintf("pli%czor", 'a'+index)
		words = append(words, first, second)
		excluded = append(excluded, apitest.CreateSearchIssue(t, handler, "RWIN",
			fmt.Sprintf("Ledger totals in %s and %s", first, second), ""))
	}
	before := relatedWrites(t, database)

	check := map[string]any{"title": "Ledger totals in " + strings.Join(words, " ")}
	if owners := apitest.RelatedOwners(apitest.RelatedSearch(t, handler, "RWIN", check)); slices.Contains(owners, keeper) {
		t.Fatalf("related owners without an exclusion = %v, want %s below the window the %d excluded issues fill",
			owners, keeper, len(excluded))
	}
	check["exclude_issues"] = excluded
	suggestions := apitest.RelatedSearch(t, handler, "RWIN", check)
	if suggestions.Outcome != "found" || !slices.Equal(apitest.RelatedOwners(suggestions), []string{keeper}) {
		t.Fatalf("suggestions = %+v, want %s alone, found: the excluded issues leave the window rather than its results",
			suggestions, keeper)
	}
	expectNothingWritten(t, database, before)
}
