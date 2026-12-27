package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheSearchCoverageRouteRefusesAViewerWhoMayNotReadEveryProject(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "COVEROPEN")
	f.project(t, "COVERHIDE")
	f.makePrivate(t, "COVERHIDE")
	for _, stage := range []string{"before the first fill", "after the first fill"} {
		if stage == "after the first fill" {
			fillCoverageCounts(t, f.database)
		}
		for _, path := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
			response := f.send(t, http.MethodGet, path, nil, accessFull)
			wantAccess(t, stage+", an incomplete viewer's report", response, http.StatusNotFound, apicode.NotFound)
			if !strings.Contains(response.Body.String(),
				"no search coverage report is this credential's to read: the report counts the items of every project, and this credential may not read every project") {
				t.Errorf("%s: the refusal changed main's message: %s", stage, response.Body.String())
			}
			if stage == "after the first fill" {
				wantAccess(t, "a complete viewer's report", f.send(t, http.MethodGet, path, nil, accessOwner), http.StatusOK, apicode.Code{})
			}
		}
	}
	requests, err := store.OpenRequestStore(t.Context(), f.database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithViewer(context.Background(), store.Viewer{Sees: []string{"COVEROPEN"}, Person: accessFull, Open: true})
	report, err := embedqueue.Coverage(ctx, requests, "")
	if err != nil || report.Kinds.Issue.Items != 1 {
		t.Fatalf("direct protected report: %+v (%v), want the one visible project's issue", report.Kinds.Issue, err)
	}
}

func TestCoverageCountersPassOnlyTheProjectsTheViewerSees(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "COUNTOPEN")
	f.project(t, "COUNTHIDE")
	createSearchIssue(t, f.handler, "COUNTHIDE", "Another hidden coverage item", "")
	f.makePrivate(t, "COUNTHIDE")
	fillCoverageCounts(t, f.database)
	requests, err := store.OpenRequestStore(t.Context(), f.database)
	if err != nil {
		t.Fatal(err)
	}
	type projectCount struct {
		Project string
		Items   int64
	}
	for _, tc := range []struct {
		name   string
		viewer store.Viewer
		want   []projectCount
		total  int64
	}{
		{"open project", store.Viewer{Sees: []string{"COUNTOPEN"}, Person: accessFull, Open: true}, []projectCount{{"COUNTOPEN", 1}}, 1},
		{"hidden project granted", store.Viewer{Sees: []string{"COUNTHIDE"}, Person: accessRestricted}, []projectCount{{"COUNTHIDE", 2}}, 2},
		{"both projects", store.Viewer{Sees: []string{"COUNTOPEN", "COUNTHIDE"}, Person: accessOwner, Open: true}, []projectCount{{"COUNTHIDE", 2}, {"COUNTOPEN", 1}}, 3},
		{"no viewer", store.Viewer{}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := store.WithViewer(t.Context(), tc.viewer)
			rows, err := requests.Pool.Query(ctx, `
				select project_key, count(*) from search_coverage_issues
				where has_text group by project_key order by project_key`)
			if err != nil {
				t.Fatal(err)
			}
			var got []projectCount
			for rows.Next() {
				var count projectCount
				if err := rows.Scan(&count.Project, &count.Items); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				got = append(got, count)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("request-role project counters %+v, want %+v", got, tc.want)
			}
			var total int64
			if err := requests.Pool.QueryRow(ctx, `select count(*) from search_coverage_issues where has_text`).Scan(&total); err != nil {
				t.Fatal(err)
			}
			if total != tc.total {
				t.Errorf("request-role coverage sum %d, want %d", total, tc.total)
			}
		})
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"COUNTOPEN", "COUNTHIDE"}, Person: accessOwner, Open: true})
	tx, err := requests.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var role string
	if err := tx.QueryRow(ctx, `select current_user`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("counter reader role %q: %v, want %q", role, err, store.RequestRole)
	}
	for _, table := range []string{"search_coverage_counts", "search_coverage_deltas"} {
		requireClosedToRequest(t, ctx, tx, table)
	}
}
