package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var searchNarrowingMembers = []string{"number_project", "status", "author", "updated_since", "keywords_only"}

const (
	searchPath        = "/api/v1/search"
	searchResultsPath = "/api/v1/search/results"
)

func searchBothPaths(t *testing.T, handler http.Handler, query string) (results, old displaymodel.SearchResponse) {
	t.Helper()
	return searchResponseOn(t, handler, searchResultsPath, query),
		searchResponseOn(t, handler, searchPath, query)
}

func requireTheSameAnswer(t *testing.T, query string, results, old displaymodel.SearchResponse) {
	t.Helper()
	if got, want := searchRowsOf(old), searchRowsOf(results); !slices.Equal(got, want) {
		t.Fatalf("GET /api/v1/search?%s answered %v, want %v, the rows GET /api/v1/search/results answered",
			query, got, want)
	}
	if old.Total != results.Total || old.Reachable != results.Reachable || old.Filters != results.Filters {
		t.Fatalf("GET /api/v1/search?%s answered total=%d reachable=%d filters=%#v, want %d, %d and %#v",
			query, old.Total, old.Reachable, old.Filters, results.Total, results.Reachable, results.Filters)
	}
}

type searchResultsCorpus struct {
	survey, early string
	atlas, late   string
	twin          string
	cut           time.Time
}

func seedSearchResultsCorpus(t *testing.T, handler http.Handler, database *store.Store) searchResultsCorpus {
	t.Helper()
	ctx := context.Background()
	for _, project := range []string{"SRCH", "OTHER"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	if _, err := database.Pool.Exec(ctx,
		"update projects set next_number = 1042 where key in ('SRCH', 'OTHER')"); err != nil {
		t.Fatalf("move both projects to number 1042: %v", err)
	}

	survey := createSearchIssue(t, handler, "SRCH", "Astrolabe survey", "")
	if patch := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+survey,
		map[string]any{"status": "todo"}, "alice"); patch.Code != http.StatusOK {
		t.Fatalf("move the survey to todo: status=%d body=%s", patch.Code, patch.Body.String())
	}
	early := searchComment(t, handler, survey, "alice", "The astrolabe needs a rete.")

	var cut time.Time
	if err := database.Pool.QueryRow(ctx, "select now()").Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SRCH", "title": "Astrolabe atlas", "spec": "", "force": true,
	}, "bob")
	if created.Code != http.StatusCreated {
		t.Fatalf("create bob's issue: status=%d body=%s", created.Code, created.Body.String())
	}
	atlas := decodeBody[model.Issue](t, created).Key
	late := searchComment(t, handler, atlas, "bob", "An astrolabe reading from the atlas.")

	twin := createSearchIssue(t, handler, "OTHER", "Harbour logbook", "")
	if survey != "SRCH-1042" || atlas != "SRCH-1043" || twin != "OTHER-1042" {
		t.Fatalf("seeded issues are %q, %q and %q, want SRCH-1042, SRCH-1043 and OTHER-1042", survey, atlas, twin)
	}
	return searchResultsCorpus{survey: survey, early: early, atlas: atlas, late: late, twin: twin, cut: cut}
}

// Each of the five members, applied on GET /api/v1/search/results and answered exactly the same
// on GET /api/v1/search. The first half is the new path carrying the contract; the second is
// what keeps a page served by an earlier release correct, and it fails the moment anyone takes
// the reads out of the handler because the declaration moved.
func TestSearchResultsRouteAppliesEveryMemberAndTheOldPathAnswersTheSame(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	corpus := seedSearchResultsCorpus(t, handler, database)
	processAllPending(t, database, embedder)

	unfiltered, _ := searchBothPaths(t, handler, "q=astrolabe")
	for _, want := range []struct{ kind, id string }{
		{"issue", corpus.survey}, {"issue", corpus.atlas},
		{"comment", corpus.early}, {"comment", corpus.late},
	} {
		if searchResultOf(unfiltered, want.kind, want.id) == nil {
			t.Fatalf("unfiltered results = %#v, want the %s %s, or the members below decide nothing",
				unfiltered.Results, want.kind, want.id)
		}
	}

	t.Run("status", func(t *testing.T) {
		query := url.Values{"q": {"astrolabe"}, "status": {"todo"}}.Encode()
		results, old := searchBothPaths(t, handler, query)
		if searchResultOf(results, "issue", corpus.survey) == nil ||
			searchResultOf(results, "comment", corpus.early) == nil {
			t.Fatalf("results = %#v, want the todo issue %s and its comment %s", results.Results, corpus.survey, corpus.early)
		}
		for _, result := range results.Results {
			if result.Owner.Kind != "issue" || result.Owner.Key != corpus.survey {
				t.Fatalf("result = %#v, want only rows of %s, the one issue in todo", result, corpus.survey)
			}
		}
		requireTheSameAnswer(t, query, results, old)
	})

	t.Run("author", func(t *testing.T) {
		query := url.Values{"q": {"astrolabe"}, "author": {"bob"}}.Encode()
		results, old := searchBothPaths(t, handler, query)
		if searchResultOf(results, "issue", corpus.atlas) == nil ||
			searchResultOf(results, "comment", corpus.late) == nil {
			t.Fatalf("results = %#v, want bob's issue %s and comment %s", results.Results, corpus.atlas, corpus.late)
		}
		for _, gone := range []struct{ kind, id string }{
			{"issue", corpus.survey}, {"comment", corpus.early},
		} {
			if searchResultOf(results, gone.kind, gone.id) != nil {
				t.Fatalf("results = %#v, want nothing of alice's %s %s", results.Results, gone.kind, gone.id)
			}
		}
		requireTheSameAnswer(t, query, results, old)
	})

	t.Run("updated_since", func(t *testing.T) {
		query := url.Values{
			"q": {"astrolabe"}, "updated_since": {corpus.cut.Format(time.RFC3339Nano)},
		}.Encode()
		results, old := searchBothPaths(t, handler, query)
		if searchResultOf(results, "issue", corpus.atlas) == nil ||
			searchResultOf(results, "comment", corpus.late) == nil {
			t.Fatalf("results = %#v, want the issue %s and the comment %s, both written after the watermark",
				results.Results, corpus.atlas, corpus.late)
		}
		if searchResultOf(results, "comment", corpus.early) != nil {
			t.Fatalf("results = %#v, want nothing of the comment %s, written before the watermark",
				results.Results, corpus.early)
		}
		requireTheSameAnswer(t, query, results, old)
	})

	t.Run("number_project", func(t *testing.T) {
		without, _ := searchBothPaths(t, handler, url.Values{"q": {"1042"}}.Encode())
		if len(without.Results) == 0 || without.Results[0].ID != corpus.twin {
			t.Fatalf("results = %#v, want %s first with no context, or the context below decides nothing",
				without.Results, corpus.twin)
		}
		query := url.Values{"q": {"1042"}, "number_project": {"SRCH"}}.Encode()
		results, old := searchBothPaths(t, handler, query)
		if len(results.Results) == 0 || results.Results[0].ID != corpus.survey {
			t.Fatalf("results = %#v, want %s first: the page's project is what the number names",
				results.Results, corpus.survey)
		}
		if searchResultOf(results, "issue", corpus.twin) == nil {
			t.Fatalf("results = %#v, want %s too: the context narrows nothing", results.Results, corpus.twin)
		}
		requireTheSameAnswer(t, query, results, old)
	})

	t.Run("keywords_only", func(t *testing.T) {
		query := url.Values{"q": {"astrolabe"}, "keywords_only": {"true"}}.Encode()
		answers := map[string]displaymodel.SearchResponse{}
		for _, path := range []string{searchResultsPath, searchPath} {
			before := embedderCalls(embedder)
			answers[path] = searchResponseOn(t, handler, path, query)
			if made := embedderCalls(embedder) - before; made != 0 {
				t.Fatalf("a keywords_only search of %s made %d embedding calls, want 0", path, made)
			}
		}
		hybrid := url.Values{"q": {"astrolabe"}}.Encode()
		for _, path := range []string{searchResultsPath, searchPath} {
			before := embedderCalls(embedder)
			searchResponseOn(t, handler, path, hybrid)
			if made := embedderCalls(embedder) - before; made != 1 {
				t.Fatalf("a search of %s without keywords_only made %d embedding calls, want exactly 1", path, made)
			}
		}
		requireTheSameAnswer(t, query, answers[searchResultsPath], answers[searchPath])
	})
}

// The committed document is what every generated client is written from, so this reads it rather
// than the emitted bytes (committedOpenAPI, openapi_test.go). The five members are offered on
// GET /api/v1/search/results and on no other search operation: this fails if anyone puts one
// back on the old route's declared contract, where an older build would drop it and answer
// unnarrowed rows 200.
func TestTheCommittedDocumentOffersTheFiveMembersOnTheResultsRouteAlone(t *testing.T) {
	t.Parallel()
	var document struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name string `json:"name"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(committedOpenAPI(t), &document); err != nil {
		t.Fatalf("read the committed document: %v", err)
	}

	operations := 0
	for route, methods := range document.Paths {
		if route != searchPath && !strings.HasPrefix(route, searchPath+"/") {
			continue
		}
		for method, operation := range methods {
			operations++
			offered := make([]string, 0, len(operation.Parameters))
			for _, parameter := range operation.Parameters {
				offered = append(offered, parameter.Name)
			}
			onTheResultsRoute := route == searchResultsPath && method == "get"
			for _, member := range searchNarrowingMembers {
				switch {
				case onTheResultsRoute && !slices.Contains(offered, member):
					t.Errorf("%s %s offers %v, want %s among them", method, route, offered, member)
				case !onTheResultsRoute && slices.Contains(offered, member):
					t.Errorf("%s %s offers %s; the five members belong to GET /api/v1/search/results alone",
						method, route, member)
				}
			}
		}
	}
	if operations < 3 {
		t.Fatalf("the committed document holds %d operations under /api/v1/search, want the three the table mounts: "+
			"search, its results and its coverage", operations)
	}
}
