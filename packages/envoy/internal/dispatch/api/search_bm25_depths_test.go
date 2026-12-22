package api

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// The reads the server builds (searchStatements.build) carry each of the read's depths where it
// belongs (searchBM25ProductionDepths): on the narrow paths the condition's candidates to one past
// searchBM25ConditionCandidateLimit and the gate at that limit, and each kind's condition-first rows
// to one past searchBM25ConditionCutoff and their answer at that cut-off; and on the wide and
// narrow-rescored paths the first searchBM25RescoreDepth of each kind's scan scored from text. The
// depths are whole numbers of one type, so a build that passed one in another's place would
// compile. The cut-off and the candidate limit swapped throughout would let a condition of more
// than 100 candidates no condition-first rows, a cost and not a wrong answer; swapped at the
// candidates' CTE alone, the candidates would stop at 101 while the gate passed up to the limit,
// and each kind would read its rows from a list cut short and answer wrong.
//
// Control: the reads built with the cut-off and the candidate limit swapped fail the check.
func TestTheReadsTheServerBuildsHoldEachDepthWhereItBelongs(t *testing.T) {
	t.Parallel()
	built := searchKinds(0).statements()
	for path, reads := range map[searchBM25Path][]string{
		searchBM25Narrow: {built.bm25Read[searchBM25Narrow], built.bm25ReadSeveral[searchBM25Narrow],
			built.bm25ReadUntil[searchBM25Narrow], built.bm25ReadSeveralUntil[searchBM25Narrow]},
		searchBM25NarrowRescored: {built.bm25Read[searchBM25NarrowRescored], built.bm25ReadSeveral[searchBM25NarrowRescored],
			built.bm25ReadUntil[searchBM25NarrowRescored], built.bm25ReadSeveralUntil[searchBM25NarrowRescored]},
		searchBM25Wide: {built.bm25Read[searchBM25Wide], built.bm25ReadSeveral[searchBM25Wide],
			built.bm25ReadUntil[searchBM25Wide], built.bm25ReadSeveralUntil[searchBM25Wide]},
	} {
		for form, read := range reads {
			requireTheReadsDepths(t, fmt.Sprintf("the %s read of form %d", path, form), read, path, searchBM25ProductionDepths)
		}
	}

	swapped := searchBM25ProductionDepths
	swapped.cutoff, swapped.candidates = swapped.candidates, swapped.cutoff
	read, _ := searchBM25ReadSQL(searchOneProject, searchSince, searchKinds(0).candidateKinds(), 0, searchBM25Narrow, swapped)
	explaintest.RequireControlFails(t, "the narrow read built with the cut-off and the candidate limit swapped", "the control",
		"a read whose depths are where they belong from one whose cut-off and candidate limit are swapped",
		json.RawMessage(read), func(tb testing.TB) {
			requireTheReadsDepths(tb, "the control", read, searchBM25Narrow, searchBM25ProductionDepths)
		})
}

// A search whose condition negates (an exclusion, `-word`) reads each kind's ordered scan: its words
// are no bound on the rows it meets, so the words scan reads nothing (searchBM25ConditionCandidates),
// the gate fails (searchBM25ConditionGate), and the read answers as the read without condition-first
// rows does. The two hold one rule, searchBM25ConditionBounded: were the gate to let a negation
// through while the words scan refused it, the gate would count no candidates, pass, and answer each
// kind's empty condition-first rows, so the read would answer nothing and report no error.
//
// Control: the read with the negation dropped from its gate alone answers no comment.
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

// requireTheReadsDepths holds read, a bm25 read on path, to depths: on the narrow paths its words
// function reads the condition's candidates to one past depths.candidates, its gate compares with
// depths.candidates, and each kind's condition-first CTE ends at one past depths.cutoff and is
// answered at depths.cutoff; on the wide and narrow-rescored paths each kind's first
// depths.rescore rows are rescored.
func requireTheReadsDepths(tb testing.TB, name, read string, path searchBM25Path, depths searchBM25Depths) {
	tb.Helper()
	if path != searchBM25Narrow {
		rescore := fmt.Sprintf("<= %d\n", depths.rescore)
		if !strings.Contains(read, rescore) {
			tb.Errorf("%s rescores no kind's first %d rows (no %q):\n%s", name, depths.rescore, strings.TrimSpace(rescore), read)
		}
	}
	if path == searchBM25Wide {
		return
	}
	// limit is the limit that ends the CTE name, the first `limit N)` line after its header.
	limit := func(name string) string {
		got := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(name) + ` as materialized \(.*?\n   limit (\d+)\)`).FindStringSubmatch(read)
		if got == nil {
			return "none"
		}
		return got[1]
	}
	candidates := regexp.MustCompile(regexp.QuoteMeta(searchConditionWordsFunction) + `\(.*, (\d+), ` + regexp.QuoteMeta(searchConditionWordsBudgetLiteral) + `\) w\n`).FindStringSubmatch(read)
	if candidates == nil || candidates[1] != fmt.Sprint(depths.candidates+1) {
		tb.Errorf("%s holds the condition's candidates to %v, want one past %d", name, candidates, depths.candidates)
	}
	if !strings.Contains(read, fmt.Sprintf("count(*) <= %d and count(*) = count(c.kind) from %s c)", depths.candidates, searchBM25ConditionCandidatesName)) {
		tb.Errorf("%s's gate does not compare the candidates with %d", name, depths.candidates)
	}
	for _, kind := range searchIndexedKinds {
		name := name + "'s " + kind + " rows"
		if got := limit("condition_" + kind); got != fmt.Sprint(depths.cutoff+1) {
			tb.Errorf("%s are held to %s, want one past %d", name, got, depths.cutoff)
		}
		if !strings.Contains(read, fmt.Sprintf("from condition_%s) <= %d", kind, depths.cutoff)) {
			tb.Errorf("%s are not answered at %d", name, depths.cutoff)
		}
	}
}
