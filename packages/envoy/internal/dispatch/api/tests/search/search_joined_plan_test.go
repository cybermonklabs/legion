//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestJoinedMeaningPlansKeepOwnerLookupsBounded(t *testing.T) {
	t.Parallel()
	fixture := newSearchResultsFixture(t)
	ctx := context.Background()
	vectors, err := fixture.embedder.Embed(ctx, []string{"wombat"}, embed.InputQuery)
	if err != nil {
		t.Fatal(err)
	}
	for _, author := range []string{"", "alice"} {
		for _, mode := range []string{"custom", "generic"} {
			t.Run("author="+author+"/"+mode, func(t *testing.T) {
				parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "wombat", Project: fixture.projects[0], Author: author, Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
				statement := searchkit.SearchStatementsMeaningJoinedForTest(searchkit.SearchKindsStatementsForTest((*searchkit.SearchParametersKindsForTest(&parameters))))
				arguments := testserver.PresentMeaningArguments(t, ctx, fixture.database, parameters, vectors[0], fixture.embedder.Identity())
				settings := searchkit.SearchScanSettingsForTest((*searchkit.SearchMeaningScanForTest), searchkit.SearchStatementBoundForTest)
				var plan json.RawMessage
				if mode == "generic" {
					connection, err := fixture.database.Pool.Acquire(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer connection.Release()
					types, literals := apitest.StatementLiterals(t, connection, statement, arguments)
					plan = explaintest.AnalyzedGenericPlan(t, ctx, connection, "joined_owner_lookup", statement, types, literals, settings...)
				} else {
					if author == "" {
						statement = `
select joined.*
  from (` + statement + `) as joined
 where (select count(*)
          from (values (0), (1), (2)) as owner_reads(skipped)
          cross join lateral (select 1 from embeddings offset owner_reads.skipped) as repeated_windows) > 0`
					}
					plan = explaintest.AnalyzedPlanUnder(t, ctx, fixture.database.Pool, statement, settings, arguments...)
				}
				const bound = 10 * searchResultsItems
				readWindows := false
				for _, node := range explaintest.Nodes(t, plan) {
					if rejected := node.RowsRemovedByJoinFilter * node.Loops; rejected > bound {
						t.Errorf("%s rejected %.0f owner/window pairs, want at most %d", node.String(), rejected, bound)
					}
					if node.Relation == "embeddings" && node.Loops > 0 {
						readWindows = true
						if read := node.Rows * node.Loops; read > bound {
							t.Errorf("%s read %.0f windows, want at most %d", node.String(), read, bound)
						}
					}
				}
				if !readWindows {
					t.Fatal("the analyzed joined statement read no embeddings")
				}
			})
		}
	}
}
