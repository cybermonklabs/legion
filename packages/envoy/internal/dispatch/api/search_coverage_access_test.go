package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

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
	fillCoverageCounts(t, f.database)
	for _, path := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
		wantAccess(t, "a complete viewer's report", f.send(t, http.MethodGet, path, nil, accessOwner), http.StatusOK, apicode.Code{})
		wantAccess(t, "an incomplete viewer's report", f.send(t, http.MethodGet, path, nil, accessFull), http.StatusNotFound, apicode.NotFound)
	}
	requests, err := store.OpenRequestStore(t.Context(), f.database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithViewer(context.Background(), store.Viewer{Sees: []string{"COVEROPEN"}, Person: accessFull, Open: true})
	if _, err := embedqueue.Coverage(ctx, requests, ""); err != embedqueue.ErrCoverageOutOfReach {
		t.Fatalf("direct protected report: %v, want incomplete-viewer refusal", err)
	}
}

func TestCoverageCountersPassOnlyTheProjectsTheViewerSees(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "COUNTEROPEN")
	f.project(t, "COUNTERHIDE")
	createSearchIssue(t, f.handler, "COUNTERHIDE", "Another hidden coverage item", "")
	f.makePrivate(t, "COUNTERHIDE")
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
		{"open project", store.Viewer{Sees: []string{"COUNTEROPEN"}, Person: accessFull, Open: true}, []projectCount{{"COUNTEROPEN", 1}}, 1},
		{"hidden project granted", store.Viewer{Sees: []string{"COUNTERHIDE"}, Person: accessRestricted}, []projectCount{{"COUNTERHIDE", 2}}, 2},
		{"both projects", store.Viewer{Sees: []string{"COUNTEROPEN", "COUNTERHIDE"}, Person: accessOwner, Open: true}, []projectCount{{"COUNTERHIDE", 2}, {"COUNTEROPEN", 1}}, 3},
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
	ctx := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"COUNTEROPEN", "COUNTERHIDE"}, Person: accessOwner, Open: true})
	tx, err := requests.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var role string
	if err := tx.QueryRow(ctx, `select current_user`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("counter reader role %q: %v, want %q", role, err, store.RequestRole)
	}
	rows, err := tx.Query(ctx, `select items from search_coverage_counts union all select items from search_coverage_deltas`)
	if err != nil {
		t.Fatal(err)
	}
	global, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(global) != 0 {
		t.Fatalf("unguarded global counters %v: %v, want no rows even for a complete viewer", global, err)
	}
}
