package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// A search whose condition negates (an exclusion, `-word`) reads each kind's ordered scan: its words
// are no bound on the rows it meets, so the words scan reads nothing (searchBM25ConditionCandidates),
// the gate fails (searchBM25ConditionGate), and the read answers as the read without condition-first
// rows does. The two hold one rule, searchBM25ConditionBounded: were the gate to let a negation
// through while the words scan refused it, the gate would count no candidates, pass, and answer each
// kind's empty condition-first rows, so the read would answer nothing and report no error.
//
// Control: the read with the negation dropped from its gate alone answers no comment.
// If this test fails because it is brittle, delete it.
func TestAConditionThatNegatesReadsTheOrderedScans(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDNOT", 3)
	ctx := context.Background()
	parameters := conditionSearch("lantern keeper -harbour")
	drainSearchItems(t, ctx, w.database)
	engine, err := readSearchEngine(ctx, w.database.Pool, parameters.text)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(engine.conditions, "!") {
		t.Fatalf("the search's condition %q negates nothing, so this test checks nothing of a negation", engine.conditions)
	}
	kinds := parameters.kinds.candidateKinds()
	read := bm25ReadOn(parameters, searchBM25Narrow)
	answer := func(read string) []string {
		return bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, read, searchBM25Narrow, parameters))
	}
	want := answer(bm25ReadWithoutConditionFirst(t, kinds, searchBM25ProductionDepths))
	if len(want) < 23 {
		t.Fatalf("the read without condition-first rows answers %d rows, want the 23 comments that hold the words: %v", len(want), want)
	}
	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
	requireOrderedBody(t, "the read of a negation", plan, "comment")
	if got := bm25ConditionCandidatesRead(t, plan); got != 0 {
		t.Errorf("the read of a negation reads %v candidates of its words, want none", got)
	}
	// requireNoWords fails tb where plan ran the words function.
	requireNoWords := func(tb testing.TB, name string, plan json.RawMessage) {
		tb.Helper()
		for _, node := range explaintest.Nodes(tb, plan) {
			if node.Type == "Function Scan" && node.FunctionName == searchConditionWordsFunction && node.Loops > 0 {
				tb.Errorf("%s runs %s %v times, want never: its bound is a literal Postgres folds to false", name, searchConditionWordsFunction, node.Loops)
			}
		}
	}
	requireNoWords(t, "the read of a negation", plan)
	if got := answer(read); !slices.Equal(got, want) {
		t.Errorf("the read of a negation answers %v, want the read without condition-first rows' %v", got, want)
	}

	must := searchParam(searchBM25ReadParams(searchSince).must)
	bound := " and strpos(" + must + ", '!') = 0 and (select count(*) <= "
	drifted := strings.ReplaceAll(read, bound, " and (select count(*) <= ")
	if drifted == read {
		t.Fatalf("the read's gate holds no %q to drop the negation from:\n%s", bound, read)
	}
	// The control's gate and words both drop the negation's bound, so its gate reads the words.
	unbounded := strings.Replace(drifted, "   where "+searchBM25ConditionBounded(must)+")", "   where true)", 1)
	if unbounded == drifted {
		t.Fatal("the read's candidates hold no bound the control knows, so the control plants nothing")
	}
	unboundedPlan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", unbounded, searchBM25Narrow, parameters)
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
