package search_test

import (
	"testing"
	"time"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The same prepared origin read takes its tree policy and cut from its arguments, with no
// transaction setup. Both search argument builders bind them after the credential and the
// caller's viewer, which q binds here as a search's own q does.
// If this test fails because it is brittle, delete it.
func TestSearchSnippetOriginsAreStatementArguments(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const text = "- [ ] <!-- -->"
	statement := `with q as (select $1::jsonb as viewer),
r as (select 'document'::text as kind, '00000000-0000-4000-8000-000000000001'::text as id),
txt as (select '` + text + `'::text as text),
src as (select txt.text from txt)
select origin.text, $3::timestamptz from q cross join r cross join txt cross join src
` + searchroutes.SearchOriginLateral(0)
	cut := asof.CutAt(time.Unix(1700000000, 0))
	for _, atCut := range []bool{false, true} {
		ctx := t.Context()
		if atCut {
			ctx = asof.WithCut(ctx, cut)
		}
		for _, trees := range []bool{false, true} {
			parameters := searchroutes.SearchParameters{Trees: trees, Viewer: sqltest.EveryProjectViewer}
			keyword := searchroutes.SearchQueryArguments(ctx, parameters)
			meaning := searchroutes.SearchMeaningQueryArguments(ctx, parameters, sqltest.QueryVector(), "origin-test")
			for _, arguments := range [][]any{keyword[searchroutes.SearchSeenParam:], meaning[searchroutes.SearchMeaningSeenParam:]} {
				var source *string
				var readCut *time.Time
				if err := database.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&source, &readCut); err != nil {
					t.Fatalf("trees=%t, atCut=%t: %v", trees, atCut, err)
				}
				if trees && (source == nil || *source != text) || !trees && source != nil {
					t.Errorf("trees=%t: origin = %v, want the source only for trees", trees, source)
				}
				if atCut && (readCut == nil || !readCut.Equal(cut.Time())) || !atCut && readCut != nil {
					t.Errorf("atCut=%t: cut = %v, want the request's cut or null", atCut, readCut)
				}
			}
		}
	}
}
