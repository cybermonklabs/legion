//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestAConditionThatNegatesReadsItsRequiredWordsFirst(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDNOT", 3)
	excluded := []string{
		"comment " + w.Comment(t, "lantern keeper harbour "+bm25Padding(17)),
		"comment " + w.Comment(t, "the harbour keeper lit a lantern"),
	}
	requireExcluded := func(tb testing.TB, name string, answer []string) {
		tb.Helper()
		for _, item := range excluded {
			if slices.Contains(answer, item) {
				tb.Errorf("%s answers %s, which holds harbour: %v", name, item, answer)
			}
		}
	}
	ctx := context.Background()
	parameters := conditionSearch("lantern keeper -harbour")
	apitest.DrainSearchItems(t, ctx, w.database)
	engine, err := searchkit.ReadSearchEngineForTest(ctx, w.database.Pool, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(searchkit.SearchEngineConditionsForTest(&engine), "!") {
		t.Fatalf("the search's condition %q negates nothing, so this test checks nothing of a negation", searchkit.SearchEngineConditionsForTest(&engine))
	}
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	read := testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest)
	answer := func(read string) []string {
		return bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, read, searchkit.SearchBM25NarrowForTest, parameters))
	}
	want := answer(bm25ReadWithoutConditionFirst(t, kinds, searchkit.SearchBM25ProductionDepthsForTest))
	if len(want) < 23 {
		t.Fatalf("the read without condition-first rows answers %d rows, want the 23 comments that hold the words and not harbour: %v", len(want), want)
	}
	requireExcluded(t, "the read without condition-first rows", want)
	if t.Failed() {
		t.FailNow()
	}
	var bound int
	if err := w.database.Pool.QueryRow(ctx, `select count(*) from search_items where search @@ 'lantern & keeper'::tsquery`).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchkit.SearchBM25NarrowForTest, parameters)
	requireWordsReadByTheFunction(t, "the read of a negation", plan)
	requireConditionFirstByCtid(t, "the read of a negation", plan, kinds)
	if got := bm25ConditionCandidatesRead(t, plan); got != float64(bound) {
		t.Errorf("the read of a negation reads %v candidates of its words, want the %d rows that hold lantern and keeper", got, bound)
	}
	got := answer(read)
	if !slices.Equal(got, want) {
		t.Errorf("the read of a negation answers %v, want the read without condition-first rows' %v", got, want)
	}
	requireExcluded(t, "the read of a negation", got)
	planted := append(slices.Clone(got), excluded[0])
	explaintest.RequireControlFails(t, "an answer that holds an excluded comment", "the control",
		"an answer that keeps the excluded comments out from one that holds one", json.RawMessage(strings.Join(planted, "\n")),
		func(tb testing.TB) { requireExcluded(tb, "the control", planted) })

	must := searchkit.SearchParamForTest(searchkit.SearchBM25ParamsMustOfForTest(searchkit.SearchBM25ReadParamsForTest(searchkit.SearchSinceForTest)))
	control := strings.ReplaceAll(read, searchkit.SearchBM25ConditionBoundedForTest(must), fmt.Sprintf(`%[1]s <> '' and strpos(%[1]s, '!') = 0`, must))
	if control == read {
		t.Fatalf("the read holds no bound %q to plant the control in:\n%s", searchkit.SearchBM25ConditionBoundedForTest(must), read)
	}
	controlPlan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", control, searchkit.SearchBM25NarrowForTest, parameters)
	explaintest.RequireControlFails(t, "the read whose bound lets no negation through", "the control",
		"a read that reads a negation's required words first from one that never reads them", controlPlan,
		func(tb testing.TB) { requireWordsReadByTheFunction(tb, "the control", controlPlan) })
}
func TestAConditionWithNoRequiredWordRunsNoWordsScan(t *testing.T) {
	t.Parallel()
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	must := store.QuoteLiteral(`'lantern' | !'harbour'`)
	statement := "with " + searchkit.SearchBM25ConditionCandidatesForTest(must, 10) + "\nselect count(*) from " + searchkit.SearchBM25ConditionCandidatesNameForTest
	requireNoWordsScan(t, "the bound of a condition with no required word",
		explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, nil))
	control := strings.Replace(statement, searchkit.SearchBM25ConditionBoundedForTest(must), must+" <> ''", 1)
	if control == statement {
		t.Fatalf("the candidates hold no bound %q to plant the control in:\n%s", searchkit.SearchBM25ConditionBoundedForTest(must), statement)
	}
	controlPlan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, control, nil)
	explaintest.RequireControlFails(t, "the bound without its querytree test", "the control",
		"a bound that runs no words scan of a condition with no required word from one that runs it", controlPlan,
		func(tb testing.TB) { requireNoWordsScan(tb, "the control", controlPlan) })
}

func requireNoWordsScan(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	for _, node := range explaintest.Nodes(tb, plan) {
		if node.Type == "Function Scan" && node.FunctionName == searchkit.SearchConditionWordsFunctionForTest && node.Loops > 0 {
			tb.Errorf("%s runs %s %v times, want never: its bound is a literal Postgres folds to false", name, searchkit.SearchConditionWordsFunctionForTest, node.Loops)
		}
	}
}
