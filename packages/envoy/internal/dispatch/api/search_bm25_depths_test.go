package api

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The reads the server builds (searchStatements.build) carry each of the read's depths where it
// belongs (searchBM25ProductionDepths): the condition's candidates to one past
// searchBM25ConditionCandidateLimit and the gate at that limit, each kind's condition-first rows to
// one past searchBM25ConditionCutoff and their answer at that cut-off, and on the wide path the first
// searchBM25RescoreDepth of each kind's scan scored from text. The depths are whole numbers of one
// type, so a build that passed one in another's place would compile. The cut-off and the candidate
// limit swapped throughout would let a condition of more than 100 candidates no condition-first
// rows, a cost and not a wrong answer; swapped at the candidates' CTE alone, the candidates would
// stop at 101 while the gate passed up to the limit, and each kind would read its rows from a list
// cut short and answer wrong.
//
// Control: the reads built with the cut-off and the candidate limit swapped fail the check.
func TestTheReadsTheServerBuildsHoldEachDepthWhereItBelongs(t *testing.T) {
	t.Parallel()
	built := searchKinds(0).statements()
	for path, reads := range map[searchBM25Path][]string{
		searchBM25Narrow: {built.bm25Read[searchBM25Narrow], built.bm25ReadSeveral[searchBM25Narrow],
			built.bm25ReadUntil[searchBM25Narrow], built.bm25ReadSeveralUntil[searchBM25Narrow]},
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

// A search whose condition negates a word and requires others (`lantern keeper -harbour`, the
// condition 'lantern' & 'keeper' & !'harbour') reads its required words first: the condition's
// positive part (querytree) is met by every row the condition meets, so the words function reads
// the rows that hold 'lantern' and 'keeper', and each kind's condition-first rows test the whole
// condition, the negation with it. Its answer is the read's without condition-first rows, and the
// two comments that hold all three words are in neither.
//
// Controls: the read with the bound as it stood at 134c23d7, which let no condition that negates
// through (`strpos(must, '!') = 0`), never runs the words function; and an answer that holds one
// of the two comments fails the check that they stay out.
func TestAConditionThatNegatesReadsItsRequiredWordsFirst(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDNOT", 3)
	// Each excluded comment as bm25BodyList writes a candidate: its kind and id.
	excluded := []string{
		"comment " + w.comment(t, "lantern keeper harbour "+bm25Padding(17)),
		"comment " + w.comment(t, "the harbour keeper lit a lantern"),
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
	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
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

	must := searchParam(searchBM25ReadParams(searchSince).must)
	control := strings.ReplaceAll(read, searchBM25ConditionBounded(must), fmt.Sprintf(`%[1]s <> '' and strpos(%[1]s, '!') = 0`, must))
	if control == read {
		t.Fatalf("the read holds no bound %q to plant the control in:\n%s", searchBM25ConditionBounded(must), read)
	}
	controlPlan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", control, searchBM25Narrow, parameters)
	explaintest.RequireControlFails(t, "the read whose bound lets no negation through", "the control",
		"a read that reads a negation's required words first from one that never reads them", controlPlan,
		func(tb testing.TB) { requireWordsReadByTheFunction(tb, "the control", controlPlan) })
}

// A condition no row must hold a word of to meet (`'lantern' | !'harbour'`, whose positive part
// querytree answers T) bounds no rows, so the candidates' bound folds to false where Postgres plans
// the read and the words function never runs: given T, it would read the rows that hold the word t.
//
// Control: the bound without its querytree test runs the function.
func TestAConditionWithNoRequiredWordRunsNoWordsScan(t *testing.T) {
	t.Parallel()
	_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	must := store.QuoteLiteral(`'lantern' | !'harbour'`)
	statement := "with " + searchBM25ConditionCandidates(must, 10) + "\nselect count(*) from " + searchBM25ConditionCandidatesName
	requireNoWordsScan(t, "the bound of a condition with no required word",
		explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, nil))
	control := strings.Replace(statement, searchBM25ConditionBounded(must), must+" <> ''", 1)
	if control == statement {
		t.Fatalf("the candidates hold no bound %q to plant the control in:\n%s", searchBM25ConditionBounded(must), statement)
	}
	controlPlan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, control, nil)
	explaintest.RequireControlFails(t, "the bound without its querytree test", "the control",
		"a bound that runs no words scan of a condition with no required word from one that runs it", controlPlan,
		func(tb testing.TB) { requireNoWordsScan(tb, "the control", controlPlan) })
}

// requireNoWordsScan fails tb where plan ran the words function.
func requireNoWordsScan(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	for _, node := range explaintest.Nodes(tb, plan) {
		if node.Type == "Function Scan" && node.FunctionName == searchConditionWordsFunction && node.Loops > 0 {
			tb.Errorf("%s runs %s %v times, want never: its bound is a literal Postgres folds to false", name, searchConditionWordsFunction, node.Loops)
		}
	}
}

// requireTheReadsDepths holds read, a bm25 read on path, to depths: on the narrow path its words
// function reads the condition's candidates to one past depths.candidates, its gate compares with
// depths.candidates, and each kind's condition-first CTE ends at one past depths.cutoff and is
// answered at depths.cutoff; on the wide path each kind's first depths.rescore rows are rescored.
func requireTheReadsDepths(tb testing.TB, name, read string, path searchBM25Path, depths searchBM25Depths) {
	tb.Helper()
	if path == searchBM25Wide {
		rescore := fmt.Sprintf("<= %d\n", depths.rescore)
		if !strings.Contains(read, rescore) {
			tb.Errorf("%s rescores no kind's first %d rows (no %q):\n%s", name, depths.rescore, strings.TrimSpace(rescore), read)
		}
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
