//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const nearCopySmallPlanProject = "OTH1"

// TestTheNearCopyGateRunsThePlanForItsValuesOnEveryRun runs the two statements of a create's
// near-copy gate as a create runs them, on connections of the server's own pool, over a corpus where
// a plan that does not probe the word index reads the whole of search_items
// (SeedNearCopyPlanCorpus). The plans it reads are the ones Postgres ran, which auto_explain reports
// on the connection, so the reading adds no run and changes no plan choice. The pool prepares every
// statement it sends, and Postgres may run a prepared statement's sixth and later runs under the
// generic plan it keeps, so a connection as the pool keeps it runs each statement seven times.
//
// The scoring statement (readDuplicateCandidates) reads search_items by its probes alone on every
// run (RequireSearchItemsReadByWordProbes), and so it does on a second connection that keeps generic
// plans whatever they cost (plan_cache_mode = force_generic_plan). The probe tests the project on
// each probed row (probed), so the generic plan, which knows neither the project nor how many terms
// were picked, probes too. Each connection runs it for the corpus's large project and for a create
// of many terms in a small one, whose rows are few enough that reading them all once looks cheaper
// than a probe for each term, though each row's vector is then decompressed for each term. The
// control is the statement planned where no bitmap scan may run, which reads search_items another
// way: it must fail the check, or the check could not tell a run that probes from one that does not.
//
// The set statement of a pick (pickRelatedTerms) does on every run what the plan for its values does
// (requireLexemeCutsReadTheirValues), read with VERBOSE, which prints the expressions each node
// computes. The control is its generic plan, which a connection that keeps generic plans runs: it
// must fail the check, or the check could not tell a run planned for its values from one that is not.
func TestTheNearCopyGateRunsThePlanForItsValuesOnEveryRun(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	triggerStates := func() string {
		t.Helper()
		var states string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(tgrelid::regclass || '.' || tgname || ' ' || tgenabled::text, ', ' order by tgrelid::regclass::text, tgname)
			from pg_catalog.pg_trigger where not tgisinternal`).Scan(&states); err != nil {
			t.Fatalf("read whether each trigger is on: %v", err)
		}
		return states
	}
	migrated := triggerStates()
	apitest.SeedNearCopyPlanCorpus(t, database, 600)
	if seeded := triggerStates(); seeded != migrated {
		t.Fatalf("the seed leaves the triggers in the states\n%s\nwant those of the migrated schema\n%s", seeded, migrated)
	}
	t.Run("the scoring statement", func(t *testing.T) { requireScoresRunThePlanForTheirValues(t, database, deps) })
	t.Run("the pick's set statement", func(t *testing.T) { requirePicksRunThePlanForTheirValues(t, database, deps) })
}

func requireScoresRunThePlanForTheirValues(t *testing.T, database *store.Store, deps core.Deps) {
	t.Helper()
	ctx := context.Background()
	title := apitest.NearCopyPlanWord(0) + " " + apitest.NearCopyPlanWord(1)
	spec := apitest.NearCopyPlanWord(2) + " " + apitest.NearCopyPlanWord(3) + "."

	tx, err := database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatalf("begin the read of the terms: %v", err)
	}
	served := testserver.DirectServer(deps)
	picked, err := api.ServerPickRelatedTermsForTest(served, ctx, tx, apitest.NearCopyPlanProject, graphkit.DuplicateGateTextForTest(title, spec), title, *searchkit.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{}),
		apitest.EveryProjectViewer, searchkit.PriceUnheldTermsForTest)
	if err != nil {
		t.Fatalf("pick the create's terms: %v", err)
	}
	keyLexemes, err := graphkit.DuplicateKeyLexemesForTest(ctx, tx, apitest.NearCopyPlanProject)
	if err != nil {
		t.Fatalf("read the project's key lexemes: %v", err)
	}
	_ = tx.Rollback(ctx)
	lexemes, weights := graphkit.NearCopyScoreTermsForTest(picked, keyLexemes)
	if len(lexemes) < graphkit.DuplicateMinTermsForTest || picked.TextLexemes <= graphkit.DuplicateMinTermsForTest {
		t.Fatalf("the create picks %v of %d lexemes, so the gate would not run the scoring statement", lexemes, picked.TextLexemes)
	}
	arguments := []any{apitest.NearCopyPlanProject, lexemes, weights, []string{}, graphkit.NearCopyDecimalForTest(graphkit.DuplicateNudgeScoreForTest), title,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(apitest.EveryProjectViewer)}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the corpus's plans: %v", err)
	}
	var raw []byte
	if err := connection.QueryRow(ctx, "explain (format json) "+graphkit.DuplicateScoreQueryForTest, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the scoring statement with its values: %v", err)
	}
	apitest.RequireSearchItemsReadByWordProbes(t, "the corpus's plan for the values", explaintest.OnePlan(t, raw))
	unprobed, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's read: %v", err)
	}
	if _, err := unprobed.Exec(ctx, "set local enable_bitmapscan = off"); err != nil {
		t.Fatalf("turn bitmap scans off for the control: %v", err)
	}
	if err := unprobed.QueryRow(ctx, "explain (format json) "+graphkit.DuplicateScoreQueryForTest, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the scoring statement with bitmap scans off: %v", err)
	}
	_ = unprobed.Rollback(ctx)
	connection.Release()
	control := explaintest.OnePlan(t, raw)
	explaintest.RequireControlFails(t, "the scoring statement planned with bitmap scans off", "the control",
		"a run that probes the word index from one that reads search_items another way", control, func(tb testing.TB) {
			apitest.RequireSearchItemsReadByWordProbes(tb, "the plan with bitmap scans off", control)
		})

	manyWords := make([]string, 0, 28)
	for k := range cap(manyWords) {
		manyWords = append(manyWords, apitest.NearCopyPlanWord(2+k))
	}
	for _, held := range []struct {
		name     string
		settings []string
		runs     int
	}{
		{"a connection as the server's pool keeps it", nil, 7},
		{"a connection whose cached plans are generic", []string{"set plan_cache_mode = force_generic_plan"}, 2},
	} {
		t.Run(held.name, func(t *testing.T) {
			plans := &apitest.ReportedPlans{Sent: apitest.SentAs(graphkit.DuplicateScoreQueryForTest)}
			heldDeps := deps
			heldDeps.Store = apitest.ExplainedStore(t, ctx, database, plans.Notice, held.settings...)
			gate := testserver.DirectServer(heldDeps)
			for _, create := range []struct{ project, spec string }{
				{apitest.NearCopyPlanProject, spec}, {nearCopySmallPlanProject, strings.Join(manyWords, " ") + "."},
			} {
				for run := 1; run <= held.runs; run++ {
					if _, err := graphkit.ServerReadDuplicateCandidatesForTest(gate.Server, core.WithHeldViewerForTest(ctx, apitest.EveryProjectViewer), model.Actor{}, create.project, title,
						create.spec, nil, time.Minute, graphkit.DuplicateNudgeScoreForTest); err != nil {
						t.Fatalf("run %d of the gate's read in %s: %v", run, create.project, err)
					}
					reported := plans.Take(t)
					if len(reported) != 1 {
						t.Fatalf("run %d in %s reported %d plans of the scoring statement, want the one it ran", run, create.project, len(reported))
					}
					apitest.RequireSearchItemsReadByWordProbes(t, fmt.Sprintf("%s, run %d of the scoring statement in %s", held.name, run, create.project), reported[0])
				}
			}
		})
	}
}

var lexemeCutPattern = regexp.MustCompile(`ts_delete\(([^,]*),`)

func requireLexemeCutsReadTheirValues(t testing.TB, what string, plan json.RawMessage) {
	t.Helper()
	var cuts, parameters []string
	for _, node := range explaintest.Nodes(t, plan) {
		for _, expression := range append([]string{node.Filter, node.JoinFilter}, node.Output...) {
			for _, cut := range lexemeCutPattern.FindAllStringSubmatch(expression, -1) {
				cuts = append(cuts, cut[0])
				if strings.Contains(cut[1], "$") {
					parameters = append(parameters, node.String()+": "+cut[0])
				}
			}
		}
	}
	if len(cuts) == 0 || len(parameters) > 0 {
		t.Errorf("%s cuts a row's lexemes to the pick's %d times, %d of them by a parameter %v, want each by the values written into the plan:\n%s",
			what, len(cuts), len(parameters), parameters, explaintest.Outline(t, plan))
	}
}

func requirePicksRunThePlanForTheirValues(t *testing.T, database *store.Store, deps core.Deps) {
	t.Helper()
	ctx := context.Background()
	words := make([]string, 0, 12)
	for k := range 12 {
		words = append(words, apitest.NearCopyPlanWord(k))
	}
	title, text := strings.Join(words[:2], " "), strings.Join(words, " ")

	picks := func(t *testing.T, runs int, settings ...string) []json.RawMessage {
		t.Helper()
		plans := &apitest.ReportedPlans{Sent: apitest.SentAs(searchkit.RelatedTermSetSQLForTest)}
		heldDeps := deps
		heldDeps.Store = apitest.ExplainedStore(t, ctx, database, plans.Notice, append([]string{"set auto_explain.log_verbose = on"}, settings...)...)
		served := testserver.DirectServer(heldDeps)
		ran := make([]json.RawMessage, 0, runs)
		for run := 1; run <= runs; run++ {
			if _, err := api.ServerPickRelatedTermsForTest(served, ctx, heldDeps.Store.Pool, apitest.NearCopyPlanProject, text, title, *searchkit.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{}),
				apitest.EveryProjectViewer, searchkit.PriceUnheldTermsForTest); err != nil {
				t.Fatalf("run %d of the pick: %v", run, err)
			}
			reported := plans.Take(t)
			if len(reported) != 1 {
				t.Fatalf("run %d reported %d plans of the set statement, want the one it ran", run, len(reported))
			}
			ran = append(ran, reported[0])
		}
		return ran
	}
	generic := picks(t, 1, "set plan_cache_mode = force_generic_plan")[0]
	explaintest.RequireControlFails(t, "the set statement's generic plan on this corpus", "the control",
		"a run planned for its values from one under the generic plan", generic, func(tb testing.TB) {
			requireLexemeCutsReadTheirValues(tb, "the generic plan", generic)
		})
	for run, plan := range picks(t, 7) {
		requireLexemeCutsReadTheirValues(t, fmt.Sprintf("run %d of the set statement on a connection as the server's pool keeps it", run+1), plan)
	}
}
