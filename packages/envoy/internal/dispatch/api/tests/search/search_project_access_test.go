//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireVaultWalkCrowd(t *testing.T, database *store.Store) {
	t.Helper()
	var crowd int
	var unlabelled bool
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from embeddings where kind = 'issue' and project_key = 'VAULT' and id like 'VAULT-9%'),
		       (select project_key is null from embeddings where kind = 'issue' and id = 'VAULT-1')
	`).Scan(&crowd, &unlabelled); err != nil {
		t.Fatalf("read VAULT's crowd: %v", err)
	}
	if crowd != apitest.ProjectAccessCrowd || !unlabelled {
		t.Fatalf("VAULT holds %d crowd vectors and VAULT-1's vector unlabelled %t, want %d and true", crowd, unlabelled, apitest.ProjectAccessCrowd)
	}
}

func suggestionItems(suggestions displaymodel.Suggestions) []string {
	var items []string
	for _, item := range append(slices.Clone(suggestions.Related), suggestions.OtherProjects...) {
		items = append(items, item.Kind+" "+item.ID+" "+item.Owner.Project)
	}
	return items
}

func namesVault(names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(name, "VAULT") })
}

// TestPastTimeSearchUsesCurrentProjectAccess changes project access on either side of a cut.
// A nonmember can read the private-at-the-cut project once it is public, and cannot read the
// public-at-the-cut project after it becomes private, and neither can an agent of theirs or an agent of the owner whose
// token names another project. The owner is a positive control in both. A search of every project, at the cut while VAULT
// was public and at one after it became private, answers a nonmember as where VAULT was never written, each hit at its rank.
func TestPastTimeSearchUsesCurrentProjectAccess(t *testing.T) {
	t.Parallel()
	f, absent := testserver.SeedProjectAccess(t, true), testserver.SeedProjectAccess(t, false)
	privateCut := f.Cut
	// WHARF comes behind VAULT among the projects that number an issue 1, so a VAULT-1 that is counted shifts its rank.
	for _, world := range []testserver.ProjectAccessFixture{f, absent} {
		apitest.CreateInteractionIssue(t, world.Handler, "WHARF", "Notes of WHARF", "Notes on the quay.")
	}
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)

	check := func(cut asof.Cut, reader string, want bool) {
		t.Helper()
		for _, suffix := range []string{"", "&keywords_only=true"} {
			target := testserver.WithAsOf(t, "/api/v1/search/results?q="+url.QueryEscape(apitest.ProjectAccessWord)+"&project=VAULT"+suffix, cut)
			got := f.Search(t, target, reader)
			if !want {
				if len(got.Hits) != 0 || got.Total != 0 || got.Reachable != 0 || namesVault(got.Named) {
					t.Errorf("%s reads VAULT at %s: hits %v, total %d, reachable %d, names %v", reader, target, got.Hits, got.Total, got.Reachable, got.Named)
				}
				continue
			}
			for _, item := range f.Items["VAULT"] {
				if !slices.Contains(got.Hits, item) {
					t.Errorf("%s reads %v at %s, want %s", reader, got.Hits, target, item)
				}
			}
		}
	}
	check(privateCut, "bob", true)
	check(privateCut, "alice", true)

	cutOf := func(world testserver.ProjectAccessFixture) asof.Cut {
		testserver.AwaitBackgroundWrites(t, world.Served)
		apitest.DrainSearchItems(t, t.Context(), world.Database)
		testserver.SafeHorizon(t, world.Served)
		cut := apitest.DatabaseCut(t, world.Database)
		apitest.FillTextVersionsPast(t, world.Database, cut)
		return cut
	}
	publicCut, absentCut := cutOf(f), cutOf(absent)
	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	for _, reader := range privateProjectOutsiders {
		check(publicCut, reader, false)
	}
	check(publicCut, "alice", true)

	word := url.QueryEscape(apitest.ProjectAccessWord)
	for _, at := range []struct {
		name string
		cut  asof.Cut
	}{{"while VAULT was public", publicCut}, {"after it became private", cutOf(f)}} {
		for _, query := range []string{word, word + "&keywords_only=true", "1"} {
			t.Run(at.name+" q="+query, func(t *testing.T) {
				route := "/api/v1/search/results?q=" + query
				target := testserver.WithAsOf(t, route, at.cut)
				never := absent.Search(t, testserver.WithAsOf(t, route, absentCut), "bob")
				if query == "1" && !slices.Contains(never.Hits, "issue WHARF-1") {
					t.Errorf("bob reads %v at %s where VAULT was never written, want WHARF-1, the hit whose rank a counted VAULT-1 would shift", never.Hits, route)
				}
				for _, reader := range privateProjectOutsiders {
					got := f.Search(t, target, reader)
					requireAsNeverWritten(t, f, reader, target, "bob where VAULT was never written", got, never)
					requirePublicHit(t, reader, target, got)
				}
				if got := f.Search(t, target, "alice"); !slices.Contains(got.Hits, "issue VAULT-1") {
					t.Errorf("alice reads %v at %s, want VAULT-1", got.Hits, target)
				}
			})
		}
	}
}

type accessTransitionResult struct {
	hits []going.Hit
	err  error
}

type accessTransitionAnswerer struct {
	first, second chan accessTransitionResult
	resume        chan struct{}
}

func (a *accessTransitionAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	found, err := request.Search(ctx, apitest.ProjectAccessWord)
	a.first <- accessTransitionResult{hits: found.Hits, err: err}
	if err != nil {
		return err
	}
	select {
	case <-a.resume:
	case <-ctx.Done():
		return ctx.Err()
	}
	found, err = request.Search(ctx, apitest.ProjectAccessWord)
	a.second <- accessTransitionResult{hits: found.Hits, err: err}
	if err != nil {
		return err
	}
	return emit(going.End(0, 0))
}

// TestAnswererUsesCurrentProjectAccessBetweenSearches changes the asker's access while one
// detached answer run is in progress. The first search is the positive control. Where the run is of
// the project the asker loses, its second search runs no step: it reads the asker's access again, and
// not what the run read at its start.
func TestAnswererUsesCurrentProjectAccessBetweenSearches(t *testing.T) {
	t.Parallel()
	for name, project := range map[string]string{"every project": "", "the project alone": "VAULT"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answerer := &accessTransitionAnswerer{
				first: make(chan accessTransitionResult, 1), second: make(chan accessTransitionResult, 1), resume: make(chan struct{}, 1),
			}
			f := testserver.SeedProjectAccessWithAnswerer(t, true, answerer)
			testserver.SetVaultVisibility(t, f, model.ProjectPublic)
			defer close(answerer.resume)
			response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v2/going-requests",
				map[string]any{"words": apitest.ProjectAccessQuestion, "project": project}, "bob")
			if response.Code != http.StatusCreated {
				t.Fatalf("ask answerer: status=%d body=%s", response.Code, response.Body.String())
			}
			first := testwait.Receive(t, "the first answerer search", answerer.first)
			if first.err != nil {
				t.Fatalf("first answerer search: %v", first.err)
			}
			for _, item := range f.Items["VAULT"] {
				if !slices.ContainsFunc(first.hits, func(hit going.Hit) bool { return hit.Kind+" "+hit.ID == item }) {
					t.Errorf("first search returned %v, want %s while VAULT is public", first.hits, item)
				}
			}
			testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
			answerer.resume <- struct{}{}
			second := testwait.Receive(t, "the second answerer search", answerer.second)
			if second.err != nil {
				t.Fatalf("second answerer search: %v", second.err)
			}
			for _, hit := range second.hits {
				if slices.Contains(f.Items["VAULT"], hit.Kind+" "+hit.ID) || strings.Contains(hit.Href, "VAULT") {
					t.Errorf("second search returned %s %s at %s after VAULT became private", hit.Kind, hit.ID, hit.Href)
				}
			}
			api.ServerDetachedForTest(f.Served).Wait()
			testserver.AwaitBackgroundWrites(t, f.Served)
			records := testserver.SearchRecordsWhere(t, f.Database, "words = $1", apitest.ProjectAccessWord)
			if len(records) < 2 {
				t.Fatalf("%d searches of the run are on record, want both", len(records))
			}
			if steps := records[len(records)-1].Steps; (len(steps) == 0) != (project != "") {
				t.Errorf("the second search of %s runs the steps %+v, want none for the project alone, and some for every project", name, steps)
			}
		})
	}
}

// TestSearchRefusesAnUnresolvedViewer holds the statement entry points to an explicit error
// before they read the database. A resolved restricted reader who sees no projects is valid:
// empty permissions must not be confused with a viewer that was never resolved.
func TestSearchRefusesAnUnresolvedViewer(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	ctx := context.Background()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=quillwortage", nil)
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: apitest.ProjectAccessWord, Limit: searchkit.SearchDefaultLimitForTest})
	empty := &api.ServerForTest{Server: &core.Server{}}
	tests := []struct {
		name string
		run  func() error
	}{
		{"search", func() error {
			_, err := api.ServerRunSearchForTest(empty, ctx, searchorigin.ForAnswerRun(request), parameters)
			return err
		}},
		{"keyword", func() error {
			_, err := api.ServerRunKeywordSearchForTest(empty, ctx, parameters, searchkit.SearchStatementBoundForTest)
			return err
		}},
		{"meaning", func() error {
			_, err := api.ServerRunMeaningSearchForTest(empty, ctx, parameters, searchkit.ReadyEmbeddingForTest(apitest.QueryVector()))
			return err
		}},
		{"related match", func() error {
			_, err := searchkit.RelatedMatchKeywordsForTest(ctx, nil, "OPEN", model.Viewer{}, searchkit.RelatedTermsForTest{TSQuery: "'quillwortage'"})
			return err
		}},
		{"related", func() error {
			_, err := api.ServerRelatedSearchForTest(empty, ctx, nil, searchkit.RelatedKeywordStatementForTest, "OPEN",
				model.Viewer{}, searchkit.RelatedTermsForTest{TSQuery: "'quillwortage'"}, searchkit.RelatedMatchesForTest{}, nil, false, nil)
			return err
		}},
		{"other projects", func() error {
			_, err := api.ServerRelatedOtherProjectsForTest(empty, ctx, apitest.QueryVector(), "OPEN", api.ServerDepsForTest(f.Served).Embedder.Identity(), model.Viewer{}, nil)
			return err
		}},
	}
	for _, test := range tests {
		if err := test.run(); !errors.Is(err, searchkit.ErrSearchWithoutViewerForTest) {
			t.Errorf("%s with no viewer: got %v, want the unresolved-viewer error", test.name, err)
		}
	}
	for _, viewer := range []func(context.Context) (model.Viewer, error){nil, search.FixedRelatedViewerForTest(model.Viewer{})} {
		check, _ := api.ServerRunRelatedCheckForTest(f.Served, ctx, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "OPEN", Text: apitest.ProjectAccessWord, Viewer: viewer}), time.Now())
		if check.Outcome != searchkit.RelatedNotMadeForTest || check.Missing != searchkit.RelatedSearchFailedMissingForTest {
			t.Errorf("related check with no viewer: got %+v, want not made because search failed", check)
		}
	}
	apitest.SeedExec(t, f.Database, "a restricted member with no project", `insert into people (email, member_kind) values ('nobody@example.com', 'restricted')`)
	viewer, err := access.Resolve(ctx, f.Database.Pool, model.BrowserActor("nobody@example.com"))
	if err != nil || len(viewer.Sees) != 0 || !viewer.Restricted {
		t.Fatalf("resolve the restricted reader with no projects: viewer=%+v error=%v", viewer, err)
	}
	(*searchkit.SearchParametersViewerForTest(&parameters)) = viewer
	found, err := api.ServerRunKeywordSearchForTest(f.Served, core.WithRequestViewerForTest(ctx, model.BrowserActor("nobody@example.com")), parameters, searchkit.SearchStatementBoundForTest)
	if err != nil || found.Total != 0 {
		t.Errorf("resolved reader of no projects: answer=%+v error=%v", found, err)
	}
}

func TestHiddenNumericIssueKeysChangeNoPublishedRank(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	visible := apitest.CreateInteractionIssue(t, handler, "ZULU", "Visible roster", "Crew notes.")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	fixture := testserver.ProjectAccessFixture{Handler: handler, Database: database, Served: served}
	targets := []string{
		"/api/v1/search?q=1&kind=issue&keywords_only=true",
		"/api/v2/search-results?q=1&kind=issue&keywords_only=true",
	}
	before := make([]apitest.ProjectAccessAnswer, len(targets))
	for index, target := range targets {
		before[index] = fixture.Search(t, target, "bob")
		if !slices.Equal(before[index].Hits, []string{"issue " + visible.Key}) ||
			!slices.Equal(before[index].Ranks, []string{"issue " + visible.Key + " 1.500000000"}) ||
			before[index].Total != 1 || before[index].Reachable != 1 {
			t.Fatalf("%s before the hidden issue: %+v; want only %s at rank 1.5, total 1, reachable 1",
				target, before[index], visible.Key)
		}
	}

	hidden := apitest.CreateInteractionIssue(t, handler, "ALPHA", "Hidden roster", "Other crew notes.")
	apitest.AccessWrite(t, database, "hide the earlier numeric key", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "ALPHA", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "ALPHA", model.ProjectPrivate, by)
		return err
	})
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	for index, target := range targets {
		got := fixture.Search(t, target, "bob")
		if !slices.Equal(got.Hits, before[index].Hits) || !slices.Equal(got.Named, before[index].Named) ||
			!slices.Equal(got.Ranks, before[index].Ranks) || got.Total != before[index].Total ||
			got.Reachable != before[index].Reachable || got.Degraded != before[index].Degraded {
			t.Errorf("%s changes after the hidden issue: before=%+v after=%+v", target, before[index], got)
		}
		owner := fixture.Search(t, target, "alice")
		if !slices.Equal(owner.Hits, []string{"issue " + hidden.Key, "issue " + visible.Key}) ||
			!slices.Equal(owner.Ranks, []string{"issue " + hidden.Key + " 1.500000000", "issue " + visible.Key + " 1.333333333"}) ||
			owner.Total != 2 || owner.Reachable != 2 {
			t.Errorf("%s as the owner: %+v; want %s then %s at ranks 1.5 and 1.333333333, total 2, reachable 2",
				target, owner, hidden.Key, visible.Key)
		}
	}
}

func TestNumericIssueKeysKeepExplicitPrecedenceAndProjectNarrowing(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "ZULU", "1 visible roster", "Crew notes.")
	apitest.CreateInteractionIssue(t, handler, "BRAVO", "1 harbour roster", "Dock notes.")
	apitest.CreateInteractionIssue(t, handler, "ZULU2", "1 hidden roster", "Other crew notes.")
	apitest.SeedExec(t, database, "the longer explicit key", `update projects set next_number = 21 where key = 'ZULU'`)
	if key := apitest.CreateSearchIssue(t, handler, "ZULU", "Numbered roster", "Survey notes."); key != "ZULU-21" {
		t.Fatalf("created %s, want ZULU-21", key)
	}
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	apitest.AccessWrite(t, database, "hide the first compact key", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "ZULU2", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "ZULU2", model.ProjectPrivate, by)
		return err
	})
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)

	cases := []struct {
		name  string
		query string
		login string
		ids   []string
		ranks []string
	}{
		{"readable project order", "q=1", "bob",
			[]string{"BRAVO-1", "ZULU-1"}, []string{"1.500000000", "1.333333333"}},
		{"number context keeps other projects", "q=1&number_project=ZULU", "bob",
			[]string{"ZULU-1", "BRAVO-1"}, []string{"1.500000000", ""}},
		{"project filter", "q=1&project=BRAVO", "bob",
			[]string{"BRAVO-1"}, []string{"1.500000000"}},
		{"project overrides number context", "q=1&project=BRAVO&number_project=ZULU", "bob",
			[]string{"BRAVO-1"}, []string{"1.500000000"}},
		{"explicit key overrides number context", "q=bravo1&number_project=ZULU", "bob",
			[]string{"BRAVO-1"}, []string{"1.500000000"}},
		{"hidden compact key keeps its position", "q=zulu21", "bob",
			[]string{"ZULU-21"}, []string{"1.333333333"}},
		{"authorized compact key order", "q=zulu21", "alice",
			[]string{"ZULU2-1", "ZULU-21"}, []string{"1.500000000", "1.333333333"}},
		{"project filter keeps explicit positions", "q=zulu21&project=ZULU&number_project=BRAVO", "alice",
			[]string{"ZULU-21"}, []string{"1.333333333"}},
	}
	for _, route := range []string{"/api/v1/search", "/api/v2/search-results"} {
		for _, test := range cases {
			t.Run(route+"/"+test.name, func(t *testing.T) {
				target := route + "?" + test.query + "&kind=issue&keywords_only=true"
				response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, test.login)
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: status=%d body=%s", target, test.login, response.Code, response.Body.String())
				}
				var results []displaymodel.SearchResult
				var total, reachable int
				if route == "/api/v2/search-results" {
					page := apitest.DecodeBody[search.SearchResultsV2ForTest](t, response)
					results, total, reachable = page.Items, page.Total, page.Reachable
				} else {
					page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
					results, total, reachable = page.Results, page.Total, page.Reachable
				}
				if len(results) != len(test.ids) || total != len(test.ids) || reachable != len(test.ids) {
					t.Fatalf("results=%+v total=%d reachable=%d; want %v, total %d, reachable %d",
						results, total, reachable, test.ids, len(test.ids), len(test.ids))
				}
				for index, result := range results {
					if result.Kind != "issue" || result.ID != test.ids[index] {
						t.Errorf("result %d = %s %s, want issue %s", index, result.Kind, result.ID, test.ids[index])
					}
					if want := test.ranks[index]; want != "" {
						if got := fmt.Sprintf("%.9f", result.Rank); got != want {
							t.Errorf("%s rank = %s, want %s", result.ID, got, want)
						}
					} else if !(result.Rank > 0 && result.Rank < 1) {
						t.Errorf("%s rank = %g, want an ordinary keyword rank between 0 and 1", result.ID, result.Rank)
					}
				}
			})
		}
	}
	t.Run("a numeric text match with no numbered issue", func(t *testing.T) {
		comment := apitest.CreateThreadComment(t, handler, "ZULU-1", map[string]any{"body": "Manifest 47291 arrived."}, "alice")
		testserver.AwaitBackgroundWrites(t, served)
		apitest.DrainSearchItems(t, t.Context(), database)
		for _, route := range []string{"/api/v1/search", "/api/v2/search-results"} {
			target := route + "?q=47291&keywords_only=true"
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			var results []displaymodel.SearchResult
			var total, reachable int
			if route == "/api/v2/search-results" {
				page := apitest.DecodeBody[search.SearchResultsV2ForTest](t, response)
				results, total, reachable = page.Items, page.Total, page.Reachable
			} else {
				page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				results, total, reachable = page.Results, page.Total, page.Reachable
			}
			if len(results) != 1 || total != 1 || reachable != 1 {
				t.Fatalf("%s: results=%+v total=%d reachable=%d; want only comment %s, total=1, reachable=1",
					target, results, total, reachable, comment.ID)
			}
			if result := results[0]; result.Kind != "comment" || result.ID != comment.ID || result.Owner.Key != "ZULU-1" {
				t.Errorf("%s: result=%+v; want actual comment %s on ZULU-1, not a named issue", target, result, comment.ID)
			}
		}
	})
}

type vaultRead struct {
	name           string
	target         string
	absentTarget   string
	everyVaultItem bool
	excludesVault  bool
	public         bool
}

func vaultReads(t *testing.T, held, absent testserver.ProjectAccessFixture) []vaultRead {
	t.Helper()
	word := url.QueryEscape(apitest.ProjectAccessWord)
	reads := []vaultRead{
		{name: "/api/v1/search the word", target: "/api/v1/search?q=" + word, everyVaultItem: true, public: true},
		{name: "/api/v1/search conditions alone, keywords only", target: "/api/v1/search?q=the+-ferryboat&keywords_only=true", everyVaultItem: true, public: true},
		{name: "/api/v1/search the word, keywords only", target: "/api/v1/search?q=" + word + "&keywords_only=true", public: true},
		{name: "/api/v1/search within VAULT", target: "/api/v1/search?q=" + word + "&project=VAULT"},
		{name: "/api/v1/search within VAULT, keywords only", target: "/api/v1/search?q=" + word + "&project=VAULT&keywords_only=true"},
		{name: "/api/v1/search within OPEN", target: "/api/v1/search?q=" + word + "&project=OPEN", excludesVault: true, public: true},
		{name: "/api/v1/search the word in triage", target: "/api/v1/search?q=" + word + "&status=triage", public: true},
		{name: "/api/v1/search asks and messages alone", target: "/api/v1/search?q=" + word + "&kind=ask&kind=message", public: true},
		{name: "/api/v1/search VAULT's issue key", target: "/api/v1/search?q=VAULT-1"},
		{name: "/api/v1/search a bare number", target: "/api/v1/search?q=1", public: true},
		{name: "/api/v1/search/results the word", target: "/api/v1/search/results?q=" + word, public: true},
		{name: "/api/v1/search/results the word, keywords only", target: "/api/v1/search/results?q=" + word + "&keywords_only=true", public: true},
		{name: "/api/v2/search-results the word", target: "/api/v2/search-results?q=" + word, everyVaultItem: true, public: true},
		{name: "/api/v2/search-results the word, keywords only", target: "/api/v2/search-results?q=" + word + "&keywords_only=true", public: true},
		{name: "/api/v2/search-results within VAULT", target: "/api/v2/search-results?q=" + word + "&project=VAULT"},
		{name: "/api/v2/search-results within VAULT, a page of one", target: "/api/v2/search-results?q=" + word + "&project=VAULT&limit=1"},
		{name: "/api/v2/search-results within OPEN and VAULT", target: "/api/v2/search-results?q=" + word + "&project=OPEN&project=VAULT", public: true},
		{name: "/api/v2/search-results within OPEN and VAULT, keywords only", target: "/api/v2/search-results?q=" + word + "&project=OPEN&project=VAULT&keywords_only=true", public: true},
		{name: "/api/v2/search-results within VAULT and a project of no item", target: "/api/v2/search-results?q=" + word + "&project=VAULT&project=NONE"},
		{name: "/api/v2/search-results within VAULT and a project of no item, keywords only", target: "/api/v2/search-results?q=" + word + "&project=VAULT&project=NONE&keywords_only=true"},
		{name: "/api/v2/search-results in a window of time", target: "/api/v2/search-results?q=" + word + "&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z", public: true},
	}
	for index := range reads {
		reads[index].absentTarget = reads[index].target
	}
	past := []vaultRead{
		{name: "at the cut: /api/v1/search/results the word", target: "/api/v1/search/results?q=" + word, everyVaultItem: true, public: true},
		{name: "at the cut: /api/v1/search/results the word, keywords only", target: "/api/v1/search/results?q=" + word + "&keywords_only=true", public: true},
		{name: "at the cut: /api/v1/search/results within VAULT", target: "/api/v1/search/results?q=" + word + "&project=VAULT"},
		{name: "at the cut: /api/v1/search/results the word in triage", target: "/api/v1/search/results?q=" + word + "&status=triage", public: true},
		{name: "at the cut: /api/v1/search/results VAULT's issue key", target: "/api/v1/search/results?q=VAULT-1"},
	}
	for _, read := range past {
		read.absentTarget = testserver.WithAsOf(t, read.target, absent.Cut)
		read.target = testserver.WithAsOf(t, read.target, held.Cut)
		reads = append(reads, read)
	}
	return reads
}

func requireNoReadAnswersVault(t *testing.T, held, absent testserver.ProjectAccessFixture, readers ...string) {
	t.Helper()
	for _, read := range vaultReads(t, held, absent) {
		// Not parallel: a parallel read waits behind the binary's other tests, and the time of this test counts the wait.
		t.Run(read.name, func(t *testing.T) {
			never := absent.Search(t, read.absentTarget, "bob")
			for _, reader := range readers {
				got := held.Search(t, read.target, reader)
				requireAsNeverWritten(t, held, reader, read.target, "bob where VAULT was never written", got, never)
				if read.public {
					requirePublicHit(t, reader, read.target, got)
				}
			}
			if read.excludesVault {
				return
			}
			alice := held.Search(t, read.target, "alice")
			if alice.Total <= never.Total || alice.Degraded != "" || !namesVault(alice.Named) {
				t.Errorf("alice reads %v, a total of %d, degraded %q, and bob %d: want VAULT's items found and counted in a full read for the person who may read them",
					alice.Hits, alice.Total, alice.Degraded, never.Total)
			}
			if read.everyVaultItem {
				for _, item := range held.Items["VAULT"] {
					if !slices.Contains(alice.Hits, item) {
						t.Errorf("alice reads %v, want VAULT's %s among them", alice.Hits, item)
					}
				}
			}
		})
	}
}

// TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead: search, past-time search, the
// related-item check and the answerer hold every item to the projects their caller may read now
// (access.Resolve over the request's credential), before any candidate limit, count or rank.
// VAULT is private and alice's, and each of its items matches every search below. bob, a full
// member, reads no VAULT item in any route form or statement shape, no hit names VAULT, every
// count he reads, and each hit with its rank and snippet, is what he reads where VAULT was never
// written, in a full read, with a hit of OPEN where the search finds one; alice reads VAULT's items
// in a full read, which is what shows each read can see them. alice's personal token, whose list
// names no project, reads each search and past-time search as bob does. So does carol, a restricted
// member of OPEN, on /api/v1/search and on /api/v2/search-results.
// If this test fails because it is brittle, delete it.
func TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead(t *testing.T) {
	t.Parallel()
	noSearchAnswersAnItemOfVault(t, kindLists)
}

// TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotReadOnTheOneKeywordList reads the same searches
// with DISPATCH_SEARCH_KEYWORD_LIST=one, and with DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED=one, without
// which carol's would read a list for each kind.
func TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotReadOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	noSearchAnswersAnItemOfVault(t, oneList)
}

func noSearchAnswersAnItemOfVault(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	searching := serverOnLists(lists).SearchTestOptions
	held := testserver.SeedProjectAccessOn(t, true, searching)
	absent := testserver.SeedProjectAccessOn(t, false, searching)
	vault := held.Items["VAULT"]
	requireVaultWalkCrowd(t, held.Database)

	t.Run("reads", func(t *testing.T) {
		requireNoReadAnswersVault(t, held, absent, "bob", "token")
	})

	t.Run("the reads of a restricted member of OPEN", func(t *testing.T) {
		const carol = "carol@example.com"
		testserver.SeedMember(t, held.Database, *api.ServerDepsForTest(held.Served), carol, "restricted", "OPEN")
		for _, route := range []string{"/api/v1/search", "/api/v2/search-results"} {
			target := route + "?q=" + url.QueryEscape(apitest.ProjectAccessWord)
			got := held.Search(t, target, carol)
			requireAsNeverWritten(t, held, carol, target, "bob where VAULT was never written", got, absent.Search(t, target, "bob"))
			requirePublicHit(t, carol, target, got)
		}
	})

	t.Run("the filtered branch no route sends", func(t *testing.T) {
		ctx := context.Background()
		bob := model.Actor{Kind: "user", ID: "bob"}
		answer := func(fixture testserver.ProjectAccessFixture, project string, scoped bool) apitest.StatementAnswer {
			t.Helper()
			viewer, err := access.Resolve(ctx, fixture.Database.Pool, model.BrowserActor("bob"))
			if err != nil {
				t.Fatalf("resolve what bob may read: %v", err)
			}
			parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: apitest.ProjectAccessWord, Project: project, Status: "triage",
				Limit: search.SearchMaxLimitForTest, Who: bob, Viewer: viewer})
			statement := searchkit.SearchStatementsMeaningEveryForTest(searchkit.SearchKindsStatementsForTest((*searchkit.SearchParametersKindsForTest(&parameters))))
			if scoped {
				statement = searchkit.SearchStatementsMeaningScopedForTest(searchkit.SearchKindsStatementsForTest((*searchkit.SearchParametersKindsForTest(&parameters))))
			}
			arguments := testserver.PresentMeaningArguments(t, ctx, fixture.Database, parameters, apitest.QueryVector(), api.ServerDepsForTest(fixture.Served).Embedder.Identity())
			return apitest.ReadStatementAnswer(t, ctx, fixture.Database, statement, arguments, nil)
		}
		vaultItems := make([]string, 0, len(vault))
		for _, item := range vault {
			vaultItems = append(vaultItems, strings.Replace(item, " ", "/", 1))
		}
		every, never := answer(held, "", false), answer(absent, "", false)
		if leaked := slices.DeleteFunc(slices.Clone(every.Items), func(item string) bool { return !slices.Contains(vaultItems, item) }); len(leaked) > 0 {
			t.Errorf("the statement of every project, filtered by status, answers bob VAULT's %v", leaked)
		}
		if every.Total != never.Total || every.Reachable != never.Reachable || len(every.Items) != len(never.Items) {
			t.Errorf("the statement of every project, filtered by status, answers bob %d items, total %d, reachable %d; where VAULT was never written %d, %d, %d",
				len(every.Items), every.Total, every.Reachable, len(never.Items), never.Total, never.Reachable)
		}
		if scoped := answer(held, "VAULT", true); len(scoped.Items) != 0 || scoped.Total != 0 {
			t.Errorf("the statement of VAULT, filtered by status, answers bob %v, total %d, want nothing", scoped.Items, scoped.Total)
		}
	})

	t.Run("any query word", func(t *testing.T) {
		open := apitest.CreateSearchIssue(t, held.Handler, "OPEN", "grelk", "")
		secret := apitest.CreateSearchIssue(t, held.Handler, "VAULT", "zarvex", "")
		target := "/api/v1/search?q=zarvex+grelk&keywords_only=true"
		bob, alice := held.Search(t, target, "bob"), held.Search(t, target, "alice")
		if !slices.Contains(bob.Hits, "issue "+open) || slices.Contains(bob.Hits, "issue "+secret) || namesVault(bob.Named) {
			t.Errorf("bob's BM25 answer = %+v; want OPEN's matching issue and no VAULT item", bob)
		}
		if !slices.Contains(alice.Hits, "issue "+open) || !slices.Contains(alice.Hits, "issue "+secret) || alice.Total <= bob.Total {
			t.Errorf("alice's BM25 answer = %+v, bob's = %+v; want both issues and a greater total", alice, bob)
		}
	})

	t.Run("search coverage", func(t *testing.T) {
		for _, target := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
			if refused := apitest.DispatchRequest(t, held.Handler, http.MethodGet, target, nil, "bob"); refused.Code != http.StatusNotFound ||
				!strings.Contains(refused.Body.String(), `"code":"NOT_FOUND"`) {
				t.Errorf("bob reads %s: status=%d body=%s, want 404 NOT_FOUND", target, refused.Code, refused.Body.String())
			}
			if answered := apitest.DispatchRequest(t, held.Handler, http.MethodGet, target, nil, "alice"); answered.Code != http.StatusOK {
				t.Errorf("alice reads %s: status=%d body=%s, want 200", target, answered.Code, answered.Body.String())
			}
			if answered := apitest.DispatchRequest(t, absent.Handler, http.MethodGet, target, nil, "bob"); answered.Code != http.StatusOK {
				t.Errorf("bob reads %s where no project is private: status=%d body=%s, want 200", target, answered.Code, answered.Body.String())
			}
		}
	})

	for _, route := range []string{"GET v1", "POST v1", "POST v2"} {
		t.Run("related "+route, func(t *testing.T) {
			refused, nobody := held.Related(t, route, "VAULT", "bob"), held.Related(t, route, "NOSUCH", "bob")
			if refused.Code != http.StatusNotFound || refused.Code != nobody.Code || refused.Body.String() != nobody.Body.String() {
				t.Errorf("bob's check of VAULT answers %d %s; of a project nobody holds %d %s",
					refused.Code, refused.Body.String(), nobody.Code, nobody.Body.String())
			}
			if own := held.Related(t, route, "VAULT", "alice"); own.Code != http.StatusOK {
				t.Errorf("alice's check of VAULT: status=%d body=%s", own.Code, own.Body.String())
			} else if items := suggestionItems(apitest.DecodeBody[displaymodel.Suggestions](t, own)); !namesVault(items) {
				t.Errorf("alice's check of VAULT offers %v, want VAULT's items", items)
			}
			bob := held.Related(t, route, "OPEN", "bob")
			if bob.Code != http.StatusOK {
				t.Fatalf("bob's check of OPEN: status=%d body=%s", bob.Code, bob.Body.String())
			}
			offered := apitest.DecodeBody[displaymodel.Suggestions](t, bob)
			if items := suggestionItems(offered); namesVault(items) {
				t.Errorf("bob's check of OPEN offers %v, which names VAULT", items)
			}
			if never := apitest.DecodeBody[displaymodel.Suggestions](t, absent.Related(t, route, "OPEN", "bob")); len(offered.Related) != len(never.Related) ||
				len(offered.OtherProjects) != len(never.OtherProjects) || offered.Search != never.Search {
				t.Errorf("bob's check of OPEN offers %v by %s; where VAULT was never written %v by %s",
					suggestionItems(offered), offered.Search, suggestionItems(never), never.Search)
			}
			if route == "GET v1" {
				return
			}
			alice := apitest.DecodeBody[displaymodel.Suggestions](t, held.Related(t, route, "OPEN", "alice"))
			if !slices.ContainsFunc(alice.OtherProjects, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Project == "VAULT" }) {
				t.Errorf("alice's check of OPEN offers the other projects' %v by %s, want VAULT's answered question",
					suggestionItems(alice), alice.Search)
			}
		})
	}

	t.Run("answerer", func(t *testing.T) {
		never := absent.Asked(t, "bob")
		for _, reader := range []string{"bob", "token"} {
			hits := held.Asked(t, reader)
			if len(hits) != len(never) {
				t.Errorf("the answerer's search for %s finds %d hits; where VAULT was never written %d", reader, len(hits), len(never))
			}
			for _, hit := range hits {
				if slices.Contains(vault, hit.Kind+" "+hit.ID) || strings.Contains(hit.Href, "VAULT") {
					t.Errorf("the answerer's search for %s finds VAULT's %s %s at %s", reader, hit.Kind, hit.ID, hit.Href)
				}
			}
		}
		alice := held.Asked(t, "alice")
		for _, item := range vault {
			if !slices.ContainsFunc(alice, func(hit going.Hit) bool { return hit.Kind+" "+hit.ID == item }) {
				t.Errorf("the answerer's search for alice finds %v, want VAULT's %s among them", alice, item)
			}
		}
	})

	t.Run("an ask's check", func(t *testing.T) {
		for _, writer := range []string{"bob", "alice"} {
			response := apitest.DispatchRequest(t, held.Handler, http.MethodPost, "/api/v1/issues/OPEN-1/asks",
				map[string]any{"question": apitest.ProjectAccessWord}, writer)
			if response.Code != http.StatusCreated {
				t.Fatalf("%s asks on OPEN-1: status=%d body=%s", writer, response.Code, response.Body.String())
			}
			offered := apitest.DecodeBody[struct {
				Advice struct {
					Suggestions displaymodel.Suggestions `json:"suggestions"`
				} `json:"advice"`
			}](t, response).Advice.Suggestions
			if vaultOffered := namesVault(suggestionItems(offered)); vaultOffered != (writer == "alice") {
				t.Errorf("%s's ask on OPEN is offered %v by %s; want VAULT's answered question offered to alice alone",
					writer, suggestionItems(offered), offered.Search)
			}
		}
	})
	t.Run("an ask block's check", func(t *testing.T) {
		spec := strings.TrimPrefix(held.Items["OPEN"][1], "document ")
		for _, writer := range []string{"bob", "alice"} {
			response := apitest.DispatchRequest(t, held.Handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits",
				apitest.InsertAtEnd(":::ask{#asked-by-"+writer+"}\n"+apitest.ProjectAccessWord+"\n:::"), writer)
			if response.Code != http.StatusOK {
				t.Fatalf("%s adds an ask block to OPEN-1's spec: status=%d body=%s", writer, response.Code, response.Body.String())
			}
			checks, present := apitest.DecisionBlockChecksOf(t, response)
			if !present || len(checks) != 1 || checks[0].Suggestions == nil {
				t.Fatalf("%s's edit answers decision_block_checks %+v (present %t), want one with its suggestions", writer, checks, present)
			}
			offered := *checks[0].Suggestions
			if vaultOffered := namesVault(suggestionItems(offered)); vaultOffered != (writer == "alice") {
				t.Errorf("%s's ask block on OPEN-1's spec is offered %v by %s; want VAULT's answered question offered to alice alone",
					writer, suggestionItems(offered), offered.Search)
			}
		}
	})
	requireOnlyTheOneKeywordListRead(t, lists, held, absent)
}

// TestASearchReadsARowOfNoProjectByItsOwnersRule: a comment on an agent conversation's file belongs
// to no project, and a keyword search answers it by its owner's rule (searchOwnedReadable,
// access.OwnedRowClause): to the conversation's own session whatever project is private, to an open
// reader while no project is private (nothing then ties the session to a project), and never to a
// restricted member whom no party of the conversation names. The session reads it through a token
// the broker proved for that session, before HOME is made private and after.
func TestASearchReadsARowOfNoProjectByItsOwnersRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	handler, database, deps := rig.Handler, rig.Database, rig.Deps
	apitest.CreateInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	const carol = "carol@example.com"
	testserver.SeedMember(t, database, deps, carol, "restricted", "HOME")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	by := model.Actor{Kind: "user", ID: "alice"}
	fileComment := apitest.SeedConversationFileComment(t, database)
	caller := testserver.NewBrokerCaller(t)
	const sessionToken = "a-token-the-broker-proved-for-the-conversations-session"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Session = "alice", apitest.ConversationSession
	rig.Broker.Says(sessionToken, answer)
	reads := func(reader, target, kind, id string) bool {
		t.Helper()
		response := httptest.NewRecorder()
		if reader == "the session" {
			handler.ServeHTTP(response, caller.Presenting(t, http.MethodGet, target, sessionToken, nil))
		} else {
			response = apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("search as %s: status=%d body=%s", reader, response.Code, response.Body.String())
		}
		return slices.ContainsFunc(apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results, func(result displaymodel.SearchResult) bool {
			return result.Kind == kind && result.ID == id
		})
	}
	check := func(state string, rows []struct {
		reader string
		want   bool
	}) {
		t.Helper()
		for _, row := range rows {
			if got := reads(row.reader, "/api/v1/search?q=zebraquill&keywords_only=true", "comment", fileComment); got != row.want {
				t.Errorf("%s, %s reads the comment on the conversation's file: %t, want %t", state, row.reader, got, row.want)
			}
		}
	}
	check("while no project is private", []struct {
		reader string
		want   bool
	}{{"the session", true}, {"bob", true}, {carol, false}})
	apitest.AccessWrite(t, database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HOME", model.ProjectPrivate, by)
		return err
	})
	check("once HOME is private", []struct {
		reader string
		want   bool
	}{{"the session", true}, {"bob", false}, {carol, false}})
}

// TestTheOtherProjectsLegOffersNoQuestionReservedForItsAuthor: the related-item check's
// cross-project leg reads its questions as the check's other statements read their rows, as a
// credential that proves no author (refs.VisibleKind, relatedSearch), so an answered question of
// another project that its author keeps to herself is offered to nobody, her included, beside one
// every reader of its project reads, which is offered.
func TestTheOtherProjectsLegOffersNoQuestionReservedForItsAuthor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{apitest.ProjectAccessWord: apitest.QueryVector()}}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, RelatedBound: apitest.MeaningVerdictBound(t)})
	apitest.CreateInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	side := apitest.CreateInteractionIssue(t, handler, "SIDE", "Side notes", "Notes on the side.")
	shared := apitest.CreateSearchAsk(t, handler, side.Key, "Where is the "+apitest.ProjectAccessWord+" kept?", "North shed", "South shed")
	apitest.AnswerSearchAsk(t, handler, shared, map[string]any{"text": "In the north shed."})
	reserved := apitest.CreateSearchAsk(t, handler, side.Key, "When was the "+apitest.ProjectAccessWord+" moved?", "Spring", "Autumn")
	apitest.AnswerSearchAsk(t, handler, reserved, map[string]any{"text": "In the spring."})
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+shared, apitest.AngledVector(0.9, 2))
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+reserved, apitest.AngledVector(0.9, 3))
	apitest.ProcessAllPending(t, database, embedder)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reserved question's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: graphstore.KindAsk, ID: reserved, Supertag: graphstore.KindAsk, State: graphstore.StateLive,
		MadeAt: time.Now(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("keep alice's question to herself: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reserved question's write: %v", err)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/HOME/related", map[string]any{"title": apitest.ProjectAccessWord}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("alice's check of HOME: status=%d body=%s", response.Code, response.Body.String())
	}
	offered := apitest.DecodeBody[displaymodel.Suggestions](t, response)
	var asks []string
	for _, item := range offered.OtherProjects {
		asks = append(asks, item.ID)
	}
	if !slices.Contains(asks, shared) {
		t.Fatalf("the check offers the other projects' %v by %s, want SIDE's shared question %s among them", asks, offered.Search, shared)
	}
	if slices.Contains(asks, reserved) {
		t.Errorf("the check offers %s, a question its author keeps to herself, among %v", reserved, asks)
	}
}

// TestAWritesCheckReadsItsCallersAccessWithinItsAllowance: a write's related-item check reads its
// writer's access as its own first read, under the check's allowance and inside its time
// (relatedInput.viewer), so a read of that access that waits on a lock past the allowance
// answers the check not made, for time, and records it so, rather than holding the write's answer
// for as long as the lock is held.
func TestAWritesCheckReadsItsCallersAccessWithinItsAllowance(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "SLOWACC")
	source := apitest.CreateSearchIssue(t, handler, "SLOWACC", "Zymurgy ledger totals drift", "")
	srv := testserver.DirectServer(deps)
	(*api.ServerSuggestionTimeoutForTest(srv)) = 500 * time.Millisecond
	clk := clocktest.New(apitest.FakeClockEpoch)
	api.ServerDepsForTest(srv).Clock = clk

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table people in access exclusive mode"); err != nil {
		t.Fatalf("lock people: %v", err)
	}
	writer := context.WithValue(t.Context(), core.AdmittedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.BrowserActor("alice"), Human: true}))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", nil).WithContext(writer)
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		suggestions, _ := api.ServerRelatedCheckOfForTest(srv, request, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
			Project: "SLOWACC", Text: "Zymurgy ledger totals drift",
			Source: *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "issue", IssueKey: source, Actor: model.Actor{Kind: "user", ID: "alice"}}),
			Record: true,
		}))
		answered <- suggestions
	}()
	apitest.WaitForDatabaseLocks(t, lockTx, 1)
	moveToRelatedAllowance(t, clk, (*api.ServerSuggestionTimeoutForTest(srv)))
	suggestions := testwait.Receive(t, "the check's answer once its allowance ran out", answered)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if want := searchkit.RelatedAccessTimedOutForTest + "500ms"; suggestions.Outcome != searchkit.RelatedNotMadeForTest || suggestions.Missing != want {
		t.Fatalf("suggestions = %+v, want not made, missing %q", suggestions, want)
	}
	rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and reason = 'timeout'", source)
	if len(rows) != 1 || rows[0].TotalMS < 500 {
		t.Fatalf("related_checks timeout rows for %s = %+v, want one that took the 500ms allowance", source, rows)
	}
}

// TestAnUnlabelledVectorOfAProjectTheCallerMayNotReadTakesNoCandidatePlace: the issue arm's walk
// takes labelled vectors of the projects its caller may read, and the vectors that name no project
// are read through their issue before a limit of their own (meaning_issue_unlabelled),
// so 101 issues of VAULT whose vectors are nearer the query than OPEN's issue and carry no label
// push nothing out of bob's answer: bob reads the same items and the same total with them
// unlabelled as with them labelled, OPEN-1 among them, in a generic plan and in a custom one.
func TestAnUnlabelledVectorOfAProjectTheCallerMayNotReadTakesNoCandidatePlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	held := testserver.SeedProjectAccess(t, true)
	apitest.SeedExec(t, held.Database, "VAULT's crowd as real issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'VAULT-' || (9000 + n), 'VAULT', 9000 + n, 'A private routine issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, $1) n`, apitest.ProjectAccessCrowd)
	viewer, err := access.Resolve(ctx, held.Database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve what bob may read: %v", err)
	}
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "nonmatchingprojectword", Limit: search.SearchMaxLimitForTest, Who: model.Actor{Kind: "user", ID: "bob"}, Viewer: viewer})
	arguments := testserver.PresentMeaningArguments(t, ctx, held.Database, parameters, apitest.QueryVector(), api.ServerDepsForTest(held.Served).Embedder.Identity())
	for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
		settings := []string{"set local plan_cache_mode = " + mode}
		apitest.SeedExec(t, held.Database, "label VAULT's crowd", `update embeddings set project_key = 'VAULT' where kind = 'issue' and id like 'VAULT-9%'`)
		labelled := apitest.ReadStatementAnswer(t, ctx, held.Database, searchkit.SearchStatementsMeaningEveryForTest(searchkit.SearchKindsStatementsForTest(searchkit.SearchKindsForTest(0))), arguments, settings)
		apitest.SeedExec(t, held.Database, "unlabel VAULT's crowd", `update embeddings set project_key = null where kind = 'issue' and id like 'VAULT-9%'`)
		unlabelled := apitest.ReadStatementAnswer(t, ctx, held.Database, searchkit.SearchStatementsMeaningEveryForTest(searchkit.SearchKindsStatementsForTest(searchkit.SearchKindsForTest(0))), arguments, settings)
		if !slices.Contains(labelled.Items, "issue/OPEN-1") {
			t.Fatalf("%s: bob reads %v with VAULT's crowd labelled, want issue/OPEN-1 among them, which the comparison needs", mode, labelled.Items)
		}
		if !slices.Equal(unlabelled.Items, labelled.Items) || unlabelled.Total != labelled.Total {
			t.Errorf("%s: bob reads %v, total %d, with VAULT's crowd unlabelled; %v, total %d, with it labelled",
				mode, unlabelled.Items, unlabelled.Total, labelled.Items, labelled.Total)
		}
	}
}
