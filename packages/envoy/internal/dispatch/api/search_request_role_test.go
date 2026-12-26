package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func setSearchReader(t testing.TB, ctx context.Context, tx pgx.Tx, viewer model.Viewer) {
	t.Helper()
	if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', case when $1::boolean
		then coalesce((select string_agg(key, ',') from public.projects), '') else $2 end, true),
		set_config('dispatch.viewer_person', $3, true), set_config('dispatch.viewer_session', $4, true),
		set_config('dispatch.viewer_open', case when $5::boolean then 'true' else 'false' end, true)`,
		viewer.All, strings.Join(viewer.Sees, ","), viewer.Person, viewer.Session, viewer.Open || viewer.All); err != nil {
		t.Fatalf("set the search reader: %v", err)
	}
}

func TestKeywordSearchKeepsItsIndexUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	visible := f.project(t, "INDEXOPEN")
	hidden := f.project(t, "INDEXHIDE")
	f.makePrivate(t, "INDEXHIDE")
	seedExec(t, f.database, "matching indexed titles", `update issues set title = 'Astrolabium survey' where key = any($1::text[])`, []string{visible, hidden})
	ctx := context.Background()
	drainSearchItems(t, ctx, f.database)
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		response := f.send(t, http.MethodGet, path+"?"+url.Values{"q": {"astrolabium"}, "keywords_only": {"true"}, "kind": {"issue"}}.Encode(), nil, accessFull)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body)
		}
		answer := decodeBody[struct {
			Results []displaymodel.SearchResult `json:"results"`
			Items   []displaymodel.SearchResult `json:"items"`
			Total   int                         `json:"total"`
		}](t, response)
		hits := append(answer.Results, answer.Items...)
		if !slices.ContainsFunc(hits, func(hit displaymodel.SearchResult) bool { return hit.ID == visible }) ||
			slices.ContainsFunc(hits, func(hit displaymodel.SearchResult) bool { return hit.ID == hidden }) || answer.Total != 1 {
			t.Fatalf("%s: hits %+v total %d; want only %s", path, hits, answer.Total, visible)
		}
	}
	requests, err := store.OpenRequestStore(ctx, f.database)
	if err != nil {
		t.Fatal(err)
	}
	reader := store.WithViewer(ctx, store.Viewer{Sees: []string{"INDEXOPEN"}, Person: accessFull, Open: true})
	for what, read := range map[string]struct {
		sql  string
		want []string
	}{
		"candidates": {`select id from dispatch_search_items('body', 'astrolabium', ''::tsquery, '{}'::text[], array['issue'], '', '', null, null, 'search_items_bm25_issue', 100, null, null, null)`, []string{visible}},
		"the table":  {`select id from search_items`, []string{}},
	} {
		rows, err := requests.Pool.Query(reader, read.sql)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(ids, read.want) {
			t.Fatalf("%s under the request role: %v (%v), want %v", what, ids, err, read.want)
		}
	}

	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	setSearchReader(t, ctx, tx, model.Viewer{Sees: []string{"INDEXOPEN"}, Person: accessFull, Open: true})
	var inner string
	if err := tx.QueryRow(ctx, `select public.dispatch_search_items_statement('body', 'search_items_bm25_issue', false, false)`).Scan(&inner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `prepare candidate_scan(text, tsquery, text[], text[], text, text, timestamptz, timestamptz, tid[], text[], jsonb, int) as `+inner); err != nil {
		t.Fatalf("prepare the candidate statement: %v", err)
	}
	plan := func() string {
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (format json) execute candidate_scan('astrolabium', ''::tsquery, '{}', '{issue}', '', '', null, null, null, null, null, 100)`,
			pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
			t.Fatalf("explain the candidate statement: %v", err)
		}
		return string(raw)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	if got := plan(); !strings.Contains(got, `"search_items_bm25_issue"`) {
		t.Fatalf("the candidate statement lost its keyword index: %s", got)
	}
	if _, err := tx.Exec(ctx, `set local enable_indexscan = off; set local enable_seqscan = on; set local enable_sort = on; set local plan_cache_mode = force_custom_plan`); err != nil {
		t.Fatal(err)
	}
	if got := plan(); strings.Contains(got, `"Index Name": "search_items_bm25_issue"`) {
		t.Fatalf("the control still reads the keyword index, so the check proves nothing: %s", got)
	}
}
