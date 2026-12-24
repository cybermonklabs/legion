package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestAConditionThatNegatesReadsTheOrderedScans(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDNOT", 3)
	ctx := context.Background()
	parameters := conditionSearch("lantern keeper -harbour")
	drainSearchItems(t, ctx, w.database)
	engine, err := readSearchEngine(ctx, w.database.Pool, parameters.Text)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(engine.Conditions, "!") {
		t.Fatalf("the search's condition %q negates nothing, so this test checks nothing of a negation", engine.Conditions)
	}
	kinds := parameters.Kinds.CandidateKinds()
	read := bm25ReadOn(parameters, searchroutes.SearchBM25Narrow)
	answer := func(read string) []string {
		return bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, read, searchroutes.SearchBM25Narrow, parameters))
	}
	want := answer(bm25ReadWithoutConditionFirst(t, kinds, searchroutes.SearchBM25ProductionDepths))
	if len(want) < 23 {
		t.Fatalf("the read without condition-first rows answers %d rows, want the 23 comments that hold the words: %v", len(want), want)
	}
	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchroutes.SearchBM25Narrow, parameters)
	requireOrderedBody(t, "the read of a negation", plan, "comment")
	if got := bm25ConditionCandidatesRead(t, plan); got != 0 {
		t.Errorf("the read of a negation reads %v candidates of its words, want none", got)
	}
	requireNoWords := func(tb testing.TB, name string, plan json.RawMessage) {
		tb.Helper()
		for _, node := range explaintest.Nodes(tb, plan) {
			if node.Type == "Function Scan" && node.FunctionName == searchroutes.SearchConditionWordsFunction && node.Loops > 0 {
				tb.Errorf("%s runs %s %v times, want never: its bound is a literal Postgres folds to false", name, searchroutes.SearchConditionWordsFunction, node.Loops)
			}
		}
	}
	requireNoWords(t, "the read of a negation", plan)
	if got := answer(read); !slices.Equal(got, want) {
		t.Errorf("the read of a negation answers %v, want the read without condition-first rows' %v", got, want)
	}

	must := searchroutes.SearchParam(searchroutes.SearchBM25ReadParams(searchroutes.SearchSince).Must)
	bound := " and strpos(" + must + ", '!') = 0 and (select count(*) <= "
	drifted := strings.ReplaceAll(read, bound, " and (select count(*) <= ")
	if drifted == read {
		t.Fatalf("the read's gate holds no %q to drop the negation from:\n%s", bound, read)
	}
	unbounded := strings.Replace(drifted, "   where "+searchroutes.SearchBM25ConditionBounded(must)+")", "   where true)", 1)
	if unbounded == drifted {
		t.Fatal("the read's candidates hold no bound the control knows, so the control plants nothing")
	}
	unboundedPlan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", unbounded, searchroutes.SearchBM25Narrow, parameters)
	explaintest.RequireControlFails(t, "the read whose gate and candidates drop their bound", "the control",
		"a read that never runs the words function from one that runs it", unboundedPlan,
		func(tb testing.TB) { requireNoWords(tb, "the control", unboundedPlan) })
	explaintest.RequireControlFails(t, "the read with the negation dropped from its gate alone", "the control",
		"a read whose gate and words scan hold one rule from one whose gate lets a negation through",
		json.RawMessage(drifted), func(tb testing.TB) {
			if got := answer(drifted); !slices.Equal(got, want) {
				tb.Errorf("the control answers %v, want %v", got, want)
			}
		})
}
