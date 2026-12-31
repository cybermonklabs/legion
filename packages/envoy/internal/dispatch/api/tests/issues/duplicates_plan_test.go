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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const nearCopySmallPlanProject = "OTH1"

// TestTheNearCopyGateScoresWithThePlanForItsValuesOnEveryRun runs the near-copy gate's read as a
// create runs it (readDuplicateCandidates) on one connection of the server's own pool, on a
// corpus where a plan that does not probe the word index reads the whole of search_items
// (seedNearCopyPlanCorpus), and holds the scoring statement's plan on every run to reading
// search_items by its probes alone (requireSearchItemsReadByWordProbes). The plans are the ones
// Postgres ran, which auto_explain reports on the connection, so the reading adds no run and
// changes no plan choice.
//
// The pool prepares every statement it sends, and Postgres may run a prepared statement's sixth
// and later runs under the generic plan it keeps: so the first connection runs the gate seven
// times as the server's pool does, and the second keeps generic plans whatever they cost
// (plan_cache_mode = force_generic_plan), as a connection that has taken one does. The probe
// tests the project on each probed row (probed), so the generic plan, which knows neither the
// project nor how many terms were picked, probes too. Each connection runs it for the corpus's
// large project and for a create of many terms in a small one, whose rows are few enough that
// reading them all once looks cheaper than a probe for each term, though each row's vector is
// then decompressed for each term. The control is the statement planned where
// no bitmap scan may run, which reads search_items another way: it must fail the check, or the
// check could not tell a run that probes from one that does not.
func TestTheNearCopyGateScoresWithThePlanForItsValuesOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedNearCopyPlanCorpus(t, database, 16)
	title := apitest.NearCopyPlanWord(0) + " " + apitest.NearCopyPlanWord(1)
	spec := apitest.NearCopyPlanWord(2) + " " + apitest.NearCopyPlanWord(3) + "."

	tx, err := database.Pool.BeginTx(ctx, core.RelatedTermReadOptionsForTest)
	if err != nil {
		t.Fatalf("begin the read of the terms: %v", err)
	}
	served := testserver.DirectServer(deps)
	picked, err := api.ServerPickRelatedTermsForTest(served, ctx, tx, apitest.NearCopyPlanProject, core.DuplicateGateTextForTest(title, spec), title, *core.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{}),
		model.Actor{}, apitest.EveryProjectViewer, core.PriceUnheldTermsForTest)
	if err != nil {
		t.Fatalf("pick the create's terms: %v", err)
	}
	keyLexemes, err := core.DuplicateKeyLexemesForTest(ctx, tx, apitest.NearCopyPlanProject)
	if err != nil {
		t.Fatalf("read the project's key lexemes: %v", err)
	}
	_ = tx.Rollback(ctx)
	lexemes, weights := core.NearCopyScoreTermsForTest(picked, keyLexemes)
	if len(lexemes) < core.DuplicateMinTermsForTest || picked.TextLexemes <= core.DuplicateMinTermsForTest {
		t.Fatalf("the create picks %v of %d lexemes, so the gate would not run the scoring statement", lexemes, picked.TextLexemes)
	}
	arguments := []any{apitest.NearCopyPlanProject, lexemes, weights, []string{}, core.NearCopyDecimalForTest(core.DuplicateNudgeScoreForTest), title,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(apitest.EveryProjectViewer)}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the corpus's plans: %v", err)
	}
	var raw []byte
	if err := connection.QueryRow(ctx, "explain (format json) "+core.DuplicateScoreQueryForTest, arguments...).Scan(&raw); err != nil {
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
	if err := unprobed.QueryRow(ctx, "explain (format json) "+core.DuplicateScoreQueryForTest, arguments...).Scan(&raw); err != nil {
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
			plans := &apitest.ReportedPlans{Sent: apitest.SentAs(core.DuplicateScoreQueryForTest)}
			heldDeps := deps
			heldDeps.Store = apitest.ExplainedStore(t, ctx, database, plans.Notice, held.settings...)
			gate := testserver.DirectServer(heldDeps)
			for _, create := range []struct{ project, spec string }{
				{apitest.NearCopyPlanProject, spec}, {nearCopySmallPlanProject, strings.Join(manyWords, " ") + "."},
			} {
				for run := 1; run <= held.runs; run++ {
					if _, err := core.ServerReadDuplicateCandidatesForTest(gate.Server, core.WithHeldViewerForTest(ctx, apitest.EveryProjectViewer), model.Actor{}, create.project, title,
						create.spec, nil, time.Minute, core.DuplicateNudgeScoreForTest); err != nil {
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

// TestThePicksSetStatementRunsThePlanForItsValuesOnEveryRun runs a pick as a create's gate and
// check run it (pickRelatedTerms on the server's pool) seven times on one connection, over the plan
// corpus's rows of GATE (seedNearCopyPlanCorpus). It holds the set statement's plan on every run to
// what the plan for its values does (requireLexemeCutsReadTheirValues), read with VERBOSE, which
// prints the expressions each node computes. The pool prepares every statement it sends, and
// Postgres may run a prepared statement's sixth and later runs under the generic plan it keeps.
// The control is that generic plan, which a connection that keeps generic plans (plan_cache_mode
// = force_generic_plan) runs: it must fail the check, or the check could not tell a run planned
// for its values from one that is not.
func TestThePicksSetStatementRunsThePlanForItsValuesOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedNearCopyPlanCorpus(t, database, 40)
	words := make([]string, 0, 12)
	for k := range 12 {
		words = append(words, apitest.NearCopyPlanWord(k))
	}
	title, text := strings.Join(words[:2], " "), strings.Join(words, " ")

	picks := func(t *testing.T, runs int, settings ...string) []json.RawMessage {
		t.Helper()
		plans := &apitest.ReportedPlans{Sent: apitest.SentAs(core.RelatedTermSetSQLForTest)}
		heldDeps := deps
		heldDeps.Store = apitest.ExplainedStore(t, ctx, database, plans.Notice, append([]string{"set auto_explain.log_verbose = on"}, settings...)...)
		served := testserver.DirectServer(heldDeps)
		ran := make([]json.RawMessage, 0, runs)
		for run := 1; run <= runs; run++ {
			if _, err := api.ServerPickRelatedTermsForTest(served, ctx, heldDeps.Store.Pool, apitest.NearCopyPlanProject, text, title, *core.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{}),
				model.Actor{}, apitest.EveryProjectViewer, core.PriceUnheldTermsForTest); err != nil {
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

func TestTheTwoSeedsAreAlike(t *testing.T) {
	for _, filler := range []int{16, 40} {
		t.Run(fmt.Sprint(filler), func(t *testing.T) {
			t.Parallel()
			read := func(seed func(*testing.T, *store.Store, int)) map[string]string {
				_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
				began := time.Now()
				seed(t, database, filler)
				t.Logf("filler %d: the seed took %s", filler, time.Since(began).Round(time.Millisecond))
				found := map[string]string{}
				for name, query := range map[string]string{
					"search_items": `select format('%s rows, %s', count(*), md5(string_agg(line, chr(10) order by line))) from (
						select regexp_replace(replace(to_jsonb(s)::text, coalesce(a.id::text, '~'), 'the spec of ' || coalesce(a.issue_key, '~')), '"written_at": "[^"]*"', '') as line
						  from search_items s left join artifacts a on a.id::text = s.id) l`,
					"search_word_counts":   `select format('%s rows, %s', count(*), md5(string_agg(to_jsonb(c)::text, chr(10) order by to_jsonb(c)::text))) from search_word_counts c`,
					"search_word_projects": `select format('%s rows, %s', count(*), md5(string_agg(concat_ws(' ', project_key, items, listed), chr(10) order by project_key))) from search_word_projects`,
					"document_search":      `select format('%s rows, %s', count(*), md5(string_agg(concat_ws(' ', a.issue_key, d.number, d.search, d.project_key, d.owner, d.parties), chr(10) order by a.issue_key))) from document_search d join artifacts a on a.id = d.artifact_id`,
					"issues":               `select format('%s rows, %s', count(*), md5(string_agg(concat_ws(' ', key, title, status, search), chr(10) order by key))) from issues`,
					"queue":                `select count(*)::text from search_items_queue`,
					"sizes":                `select string_agg(format('%s %s pages %s rows', relname, relpages, reltuples), '; ' order by relname) from pg_class where relkind in ('r', 'i') and relnamespace = 'public'::regnamespace and (relname like 'search_items%' or relname like 'search_word%' or relname in ('issues', 'artifacts', 'artifact_versions', 'document_search', 'projects'))`,
				} {
					var value string
					if err := database.Pool.QueryRow(t.Context(), query).Scan(&value); err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					found[name] = value
				}
				return found
			}
			before, after := read(apitest.SeedNearCopyPlanCorpusOld), read(apitest.SeedNearCopyPlanCorpus)
			for name, was := range before {
				t.Logf("filler %d, %s\n  old: %s\n  new: %s", filler, name, was, after[name])
				if was != after[name] && name != "sizes" {
					t.Errorf("filler %d: %s differs", filler, name)
				}
			}
		})
	}
}
