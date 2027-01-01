//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

// TestTheKeywordMatchProbesTheWordIndexOnEveryRun runs the check's keyword match as a check runs it
// (relatedMatchKeywords on the server's pool) over the plan corpus, where one project of 3,000
// issues and sixty smaller ones make Postgres price a project it is not told of at a sixty-first of
// the rows (seedNearCopyPlanCorpus), and holds the match's plan on every run to reading search_items
// only by probes of its word index (requireSearchItemsReadByWordProbes).
// Each spec's 16 filler words keep about nine rows of search_items a page, near the
// production-sized seed's 9.8: a generic plan of a match that joins its words to the rows reads so
// dense a table whole. The pool prepares every statement it sends, and Postgres may run a prepared
// statement's sixth and later runs under the generic plan it keeps: so one connection runs the match
// seven times as the server's pool does, and one keeps generic plans whatever they cost.
//
// Negative control: the match where no bitmap scan may run reads search_items another way and fails
// the check.
func TestTheKeywordMatchProbesTheWordIndexOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedNearCopyPlanCorpus(t, database, 3000)
	picked := searchkit.RelatedTermsForTest{}
	quoted := make([]string, 0, 4)
	for k := range 4 {
		lexeme := apitest.NearCopyPlanWord(k)
		picked.Terms = append(picked.Terms, searchkit.RelatedTermForTest{Lexeme: lexeme, IDF: 2 + 1/float64(k+3)})
		quoted = append(quoted, "'"+lexeme+"'")
	}
	picked.TSQuery = strings.Join(quoted, " | ")

	matches := func(t *testing.T, runs int, settings ...string) []json.RawMessage {
		t.Helper()
		plans := &apitest.ReportedPlans{Sent: apitest.SentAs(searchkit.RelatedKeywordMatchesQueryForTest)}
		explaining := apitest.ExplainedStore(t, ctx, database, plans.Notice, settings...)
		ran := make([]json.RawMessage, 0, runs)
		for run := 1; run <= runs; run++ {
			found, err := searchkit.RelatedMatchKeywordsForTest(ctx, explaining.Pool, apitest.NearCopyPlanProject, apitest.EveryProjectViewer, picked)
			if err != nil {
				t.Fatalf("run %d of the match: %v", run, err)
			}
			if len(*searchkit.RelatedMatchesIdsForTest(&found)) == 0 {
				t.Fatalf("run %d of the match found no row, so its plan reads nothing the check could judge", run)
			}
			reported := plans.Take(t)
			if len(reported) != 1 {
				t.Fatalf("run %d reported %d plans of the match, want the one it ran", run, len(reported))
			}
			ran = append(ran, reported[0])
		}
		return ran
	}
	unprobed := matches(t, 1, "set enable_bitmapscan = off")[0]
	explaintest.RequireControlFails(t, "the match planned with bitmap scans off", "the control",
		"a run that probes the word index from one that reads search_items another way", unprobed, func(tb testing.TB) {
			apitest.RequireSearchItemsReadByWordProbes(tb, "the plan with bitmap scans off", unprobed)
		})
	for run, plan := range matches(t, 7) {
		apitest.RequireSearchItemsReadByWordProbes(t, fmt.Sprintf("run %d of the match on a connection as the server's pool keeps it", run+1), plan)
	}
	generic := matches(t, 1, "set plan_cache_mode = force_generic_plan")[0]
	apitest.RequireSearchItemsReadByWordProbes(t, "the match on a connection whose cached plans are generic", generic)
}
