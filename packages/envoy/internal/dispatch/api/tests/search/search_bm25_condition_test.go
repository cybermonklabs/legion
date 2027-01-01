//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const conditionPhrase = `"lantern keeper"`

func conditionMatch(times int) string {
	return strings.Repeat("lantern keeper ", times) + bm25Padding(20-2*times)
}

func writeConditionDecoys(t *testing.T, w *searchAtCutWorld, count int) {
	t.Helper()
	for i := range count {
		w.Comment(t, fmt.Sprintf("the keeper %d lit a lantern", i))
	}
}

func newConditionWorld(t *testing.T, project string, matches int) *searchAtCutWorld {
	t.Helper()
	w := newSearchAtCutWorld(t, project, "Harbour survey", "Readings of the old pump house.")
	for times := range matches {
		w.Comment(t, conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 20)
	return w
}

func seedUnreadableConditionMatches(t *testing.T) (f testserver.ProjectAccessFixture, open []string, vault string, parameters searchkit.SearchParametersForTest) {
	t.Helper()
	f = testserver.SeedProjectAccess(t, true)
	open = []string{
		apitest.SearchComment(t, f.Handler, "OPEN-1", "alice", conditionMatch(1)),
		apitest.SearchComment(t, f.Handler, "OPEN-1", "alice", conditionMatch(2)),
	}
	vault = apitest.SearchComment(t, f.Handler, "VAULT-1", "alice", conditionMatch(3))
	viewer, err := access.Resolve(context.Background(), f.Database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	return f, open, vault, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: conditionPhrase, Limit: searchkit.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "bob"}, Viewer: viewer})
}

func requireConditionFirstCTEs(t *testing.T, read string) {
	t.Helper()
	for _, kind := range searchkit.SearchIndexedKindsForTest {
		if !strings.Contains(read, "condition_"+kind+" as materialized") {
			t.Errorf("the narrow read holds no condition-first rows of %s, so this test checks nothing of them:\n%s", kind, read)
		}
	}
}

func conditionSearch(text string) searchkit.SearchParametersForTest {
	return *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: text, Limit: searchkit.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
}

func withRescore(d searchkit.SearchBM25DepthsForTest, rescore int) searchkit.SearchBM25DepthsForTest {
	(*searchkit.SearchBM25DepthsRescoreForTest(&d)) = rescore
	return d
}

func withCutoff(d searchkit.SearchBM25DepthsForTest, cutoff int) searchkit.SearchBM25DepthsForTest {
	(*searchkit.SearchBM25DepthsCutoffForTest(&d)) = cutoff
	return d
}

func withCandidates(d searchkit.SearchBM25DepthsForTest, candidates int) searchkit.SearchBM25DepthsForTest {
	(*searchkit.SearchBM25DepthsCandidatesForTest(&d)) = candidates
	return d
}

func bm25ReadWithoutConditionFirst(t testing.TB, kinds searchkit.SearchKindsForTest, depths searchkit.SearchBM25DepthsForTest) string {
	t.Helper()
	read, _ := searchkit.SearchBM25ReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, kinds, countIndexMissing(t), searchkit.SearchBM25NarrowForTest, depths)
	if strings.Contains(read, "condition_") {
		t.Fatalf("the read while the GIN index is missing holds condition-first rows:\n%s", read)
	}
	return read
}

func bm25CommentTextOrder(t testing.TB, ctx context.Context, database *store.Store, ranked string, ids ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select s.id from search_items s
		where s.kind = 'comment' and s.id = any($1)
		order by bm25_text_bm25query_score(s.text, to_bm25query(`+store.QuoteLiteral(ranked)+`, `+store.QuoteLiteral(searchkit.SearchBM25IndexForTest)+`)),
		         s.written_at desc, s.id`, ids)
	if err != nil {
		t.Fatalf("read the comments' text scores: %v", err)
	}
	defer rows.Close()
	var order []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		order = append(order, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return order
}

func bm25ReadOfParameters(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParametersForTest) searchkit.SearchBM25ReadForTest {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBoundForTest)
	if err != nil {
		t.Fatalf("read the bm25 candidates of %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	return read
}

func namedComments(read searchkit.SearchBM25ReadForTest, names map[string]string) []string {
	var named []string
	for _, item := range bm25BodyList(read) {
		if name, ok := names[strings.TrimPrefix(item, "comment ")]; ok {
			item = name
		}
		named = append(named, item)
	}
	return named
}

type bm25ConditionRun struct {
	cte                        bool
	tidScans                   int
	tidRuns, answered, scanned float64
	other                      []string
}

func bm25ConditionRuns(t testing.TB, plan json.RawMessage) map[string]bm25ConditionRun {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	counted := func(at int) bool {
		for ; at >= 0; at = nodes[at].Parent {
			if strings.HasPrefix(nodes[at].SubplanName, "InitPlan") {
				return true
			}
		}
		return false
	}
	runs := map[string]bm25ConditionRun{}
	for at, node := range nodes {
		for _, kind := range searchkit.SearchIndexedKindsForTest {
			run := runs[kind]
			switch {
			case node.SubplanName == "CTE condition_"+kind:
				run.cte = true
				for _, below := range explaintest.Subtree(nodes, at) {
					read := nodes[below]
					if read.Subplan != node.Subplan {
						continue
					}
					switch {
					case read.Type == "Bitmap Index Scan":
						run.other = append(run.other, read.String())
					case read.Relation == "search_items" && read.Type == "Tid Scan":
						run.tidScans++
						run.tidRuns += read.Loops
					case read.Relation == "search_items":
						run.other = append(run.other, read.String())
					}
				}
			case node.Type == "CTE Scan" && node.CTE == "condition_"+kind && !counted(at):
				run.answered += node.Loops
			case node.Type == "Index Scan" && node.Index == searchkit.SearchBM25KindIndexForTest(kind) && strings.Contains(node.OrderBy, "<@>"):
				run.scanned += node.Loops
			}
			runs[kind] = run
		}
	}
	return runs
}

func requireConditionFirstBodies(tb testing.TB, name string, plan json.RawMessage, kinds searchkit.SearchKindsForTest) {
	tb.Helper()
	runs := bm25ConditionRuns(tb, plan)
	for index, kind := range searchkit.SearchIndexedKindsForTest {
		if kinds&(1<<index) != 0 {
			continue
		}
		run := runs[kind]
		if !run.cte || run.tidScans != 1 || run.tidRuns < 1 || len(run.other) > 0 || run.answered < 1 || run.scanned != 0 {
			tb.Errorf("%s: %s's condition-first rows (CTE held %v) read by ctid by %d scans run %v times, by other reads %v, "+
				"answered %v times, and its ordered scan of %s run %v times; want them read by ctid alone and "+
				"answered, and no ordered scan:\n%s", name, kind, run.cte, run.tidScans, run.tidRuns, run.other,
				run.answered, searchkit.SearchBM25KindIndexForTest(kind), run.scanned, explaintest.Outline(tb, plan))
		}
	}
}

func requireOrderedBody(tb testing.TB, name string, plan json.RawMessage, kind string) {
	tb.Helper()
	run := bm25ConditionRuns(tb, plan)[kind]
	if !run.cte || run.answered != 0 || run.scanned < 1 {
		tb.Errorf("%s: %s's condition-first rows (CTE held %v) answered %v times and its ordered scan of %s run %v times; "+
			"want them not answered and the ordered scan run:\n%s", name, kind, run.cte, run.answered, searchkit.SearchBM25KindIndexForTest(kind),
			run.scanned, explaintest.Outline(tb, plan))
	}
}

// If this test fails because it is brittle, delete it.
func TestAConditionWithFewMatchesReadsThemAllScoredFromTheirText(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDFEW", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	medium := w.Comment(t, conditionMatch(3))
	weak := w.Comment(t, conditionMatch(1))
	strong := w.Comment(t, conditionMatch(5))
	writeConditionDecoys(t, w, 20)
	names := map[string]string{strong: "strong", medium: "medium", weak: "weak"}
	want := []string{"strong", "medium", "weak"}
	parameters := conditionSearch(conditionPhrase)
	apitest.DrainSearchItems(t, ctx, w.database)
	var byText []string
	for _, id := range bm25CommentTextOrder(t, ctx, w.database, "lantern keeper", strong, medium, weak) {
		byText = append(byText, names[id])
	}
	if !slices.Equal(byText, want) {
		t.Fatalf("the comments' texts score them %v, want %v, so the read's order says they were scored from their texts", byText, want)
	}

	read, path := testserver.Bm25ReadOf(t, w.database, parameters)
	if path != searchkit.SearchBM25NarrowForTest {
		t.Fatalf("a query that writes a condition reads on path %s, want narrow", path)
	}
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, path, parameters)
	requireConditionFirstBodies(t, "the read", plan, kinds)
	if got := namedComments(bm25ReadOfParameters(t, ctx, w.database, parameters), names); !slices.Equal(got, want) {
		t.Errorf("the read's body list is %v, want every comment that meets the phrase, scored from its text: %v", got, want)
	}

	control, _ := searchkit.SearchBM25ReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, kinds, 0, searchkit.SearchBM25NarrowForTest, withCutoff(searchkit.SearchBM25ProductionDepthsForTest, 0))
	controlPlan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", control, path, parameters)
	explaintest.RequireControlFails(t, "the read with the cut-off at 0", "the control",
		"a read that answered each kind from its condition-first rows from one that scanned the kind's index in score order",
		controlPlan, func(tb testing.TB) { requireConditionFirstBodies(tb, "the control", controlPlan, kinds) })
}

// If this test fails because it is brittle, delete it.
func TestAConditionWithMoreMatchesThanTheCutoffReadsTheOrderedScan(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDMANY", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	var matches []string
	for times := range 5 {
		matches = append(matches, w.Comment(t, conditionMatch(times+1)))
	}
	writeConditionDecoys(t, w, 20)
	parameters := conditionSearch(conditionPhrase)
	apitest.DrainSearchItems(t, ctx, w.database)
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	read, _ := searchkit.SearchBM25ReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, kinds, 0, searchkit.SearchBM25NarrowForTest, withCutoff(searchkit.SearchBM25ProductionDepthsForTest, 2))
	before := bm25ReadWithoutConditionFirst(t, kinds, withCutoff(searchkit.SearchBM25ProductionDepthsForTest, 2))

	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchkit.SearchBM25NarrowForTest, parameters)
	requireOrderedBody(t, "the read at a cut-off of 2", plan, "comment")
	got := bm25ReadAnswerOf(t, ctx, w.database, read, searchkit.SearchBM25NarrowForTest, parameters)
	want := bm25ReadAnswerOf(t, ctx, w.database, before, searchkit.SearchBM25NarrowForTest, parameters)
	byText := bm25CommentTextOrder(t, ctx, w.database, "lantern keeper", matches...)
	var body []string
	for _, id := range byText {
		body = append(body, "comment "+id)
	}
	if !slices.Equal(bm25BodyList(got), body) || !slices.Equal(searchkit.SearchBM25ReadListsForTest(&got), searchkit.SearchBM25ReadListsForTest(&want)) || !slices.Equal(searchkit.SearchBM25ReadKindsForTest(&got), searchkit.SearchBM25ReadKindsForTest(&want)) || !slices.Equal(searchkit.SearchBM25ReadIdsForTest(&got), searchkit.SearchBM25ReadIdsForTest(&want)) {
		t.Errorf("the read at a cut-off of 2 answers %v %v %v, want the read without condition-first rows' %v %v %v, whose body list is the five matches by their text scores %v",
			searchkit.SearchBM25ReadListsForTest(&got), searchkit.SearchBM25ReadKindsForTest(&got), searchkit.SearchBM25ReadIdsForTest(&got), searchkit.SearchBM25ReadListsForTest(&want), searchkit.SearchBM25ReadKindsForTest(&want), searchkit.SearchBM25ReadIdsForTest(&want), body)
	}

	control := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest), searchkit.SearchBM25NarrowForTest, parameters)
	explaintest.RequireControlFails(t, "the read at searchBM25ConditionCutoff", "the control",
		"a read that scanned the kind's index in score order from one that answered its condition-first rows",
		control, func(tb testing.TB) { requireOrderedBody(tb, "the control", control, "comment") })
}

// If this test fails because it is brittle, delete it.
func TestAnUnreadableMatchNeitherAppearsNorCountsTowardTheCutoff(t *testing.T) {
	t.Parallel()
	f, open, vault, parameters := seedUnreadableConditionMatches(t)
	ctx := context.Background()
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	read, _ := searchkit.SearchBM25ReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, kinds, 0, searchkit.SearchBM25NarrowForTest, withCutoff(searchkit.SearchBM25ProductionDepthsForTest, 2))

	plan := testserver.ExplainBM25Read(t, ctx, f.Database, "explain (analyze, format json) ", read, searchkit.SearchBM25NarrowForTest, parameters)
	requireConditionFirstBodies(t, "bob's read at a cut-off of 2", plan, kinds)
	requireOpenNotVault(t, "bob's read", bm25BodyList(bm25ReadAnswerOf(t, ctx, f.Database, read, searchkit.SearchBM25NarrowForTest, parameters)), open, vault)

	without := bm25ReadWithoutOwnerFilter(t, read)
	controlPlan := testserver.ExplainBM25Read(t, ctx, f.Database, "explain (analyze, format json) ", without, searchkit.SearchBM25NarrowForTest, parameters)
	explaintest.RequireControlFails(t, "bob's read at a cut-off of 2 without its owner filter", "the control",
		"a read that counted only the rows its reader may read from one that counted every row that meets the condition",
		controlPlan, func(tb testing.TB) { requireConditionFirstBodies(tb, "the control", controlPlan, kinds) })
	if body := bm25BodyList(bm25ReadAnswerOf(t, ctx, f.Database, without, searchkit.SearchBM25NarrowForTest, parameters)); !slices.Contains(body, "comment "+vault) {
		t.Errorf("the read without its owner filter answers %v, want VAULT's comment %s, so the owner filter is what holds it out", body, vault)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnreadableMatchCountsTowardTheGateAndIsNeverAnswered(t *testing.T) {
	t.Parallel()
	f, open, vault, parameters := seedUnreadableConditionMatches(t)
	ctx := context.Background()
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	readAt := func(limit int) string {
		read, _ := searchkit.SearchBM25ReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, kinds, 0, searchkit.SearchBM25NarrowForTest, withCandidates(searchkit.SearchBM25ProductionDepthsForTest, limit))
		return read
	}
	explain := func(read string) json.RawMessage {
		return testserver.ExplainBM25Read(t, ctx, f.Database, "explain (analyze, format json) ", read, searchkit.SearchBM25NarrowForTest, parameters)
	}
	body := func(read string) []string {
		return bm25BodyList(bm25ReadAnswerOf(t, ctx, f.Database, read, searchkit.SearchBM25NarrowForTest, parameters))
	}

	passes, fails := explain(readAt(3)), explain(readAt(2))
	requireConditionFirstBodies(t, "bob's read at a candidate limit of 3", passes, kinds)
	requireOrderedBody(t, "bob's read at a candidate limit of 2", fails, "comment")
	if got := bm25ConditionCandidatesRead(t, fails); got != 3 {
		t.Errorf("bob's read at a candidate limit of 2 read %v candidates, want three, VAULT's comment among them", got)
	}
	for limit, answered := range map[int][]string{3: body(readAt(3)), 2: body(readAt(2))} {
		requireOpenNotVault(t, fmt.Sprintf("bob's read at a candidate limit of %d", limit), answered, open, vault)
	}

	explaintest.RequireControlFails(t, "bob's read at a candidate limit of 3", "the control",
		"a read whose gate the unreadable candidate failed from one whose gate passed",
		passes, func(tb testing.TB) { requireOrderedBody(tb, "the control", passes, "comment") })
	if answered := body(bm25ReadWithoutOwnerFilter(t, readAt(3))); !slices.Contains(answered, "comment "+vault) {
		t.Errorf("the read at a candidate limit of 3 without its owner filter answers %v, want VAULT's comment %s, so the owner filter is what holds it out",
			answered, vault)
	}
}

func requireOpenNotVault(tb testing.TB, name string, body, open []string, vault string) {
	tb.Helper()
	for _, id := range open {
		if !slices.Contains(body, "comment "+id) {
			tb.Errorf("%s answers %v, want OPEN's comment %s, which he reads and which meets the phrase", name, body, id)
		}
	}
	if slices.Contains(body, "comment "+vault) {
		tb.Errorf("%s answers VAULT's comment %s, which he may not read", name, vault)
	}
}

type bm25SearchItemsRead struct {
	Type, Relation, Index, IndexCond, OrderBy, Parent string
	Loops                                             float64
}

var planAliasNumber = regexp.MustCompile(`\b([a-z]+)_[0-9]+\.|("\*SELECT\*) [0-9]+(")\.`)

func bm25ReadsOutsideConditions(t testing.TB, plan json.RawMessage) (reads []bm25SearchItemsRead, inConditions []string) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	condition := make([]bool, len(nodes))
	for at, node := range nodes {
		if strings.HasPrefix(node.SubplanName, "CTE condition_") {
			for _, below := range explaintest.Subtree(nodes, at) {
				condition[below] = true
				if nodes[below].Relation != "" || nodes[below].Loops > 0 {
					inConditions = append(inConditions, nodes[below].String())
				}
			}
		}
		if node.Type == "CTE Scan" && strings.HasPrefix(node.CTE, "condition_") && node.Loops > 0 {
			inConditions = append(inConditions, node.String())
		}
	}
	for at, node := range nodes {
		if condition[at] || (node.Relation == "" && node.Type != "Bitmap Index Scan") {
			continue
		}
		parent := ""
		if node.Parent >= 0 {
			parent = nodes[node.Parent].Type
		}
		reads = append(reads, bm25SearchItemsRead{Type: node.Type, Relation: node.Relation, Index: node.Index,
			IndexCond: planAliasNumber.ReplaceAllString(node.IndexCond, "$1$2$3."), OrderBy: planAliasNumber.ReplaceAllString(node.OrderBy, "$1$2$3."),
			Parent: parent, Loops: node.Loops})
	}
	return reads, inConditions
}

func requireTheReadsBefore(tb testing.TB, name string, plan, before json.RawMessage) {
	tb.Helper()
	if _, inConditions := bm25ReadsOutsideConditions(tb, plan); len(inConditions) > 0 {
		tb.Errorf("%s ran %v in its condition-first rows, want nothing run there:\n%s", name, inConditions, explaintest.Outline(tb, plan))
	}
	requireTheSameReadsOutsideConditions(tb, name, plan, before)
}

// If this test fails because it is brittle, delete it.
func TestASearchWithNoConditionRunsTheReadBefore(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDPLAIN", 3)
	ctx := context.Background()
	parameters := conditionSearch("lantern keeper")
	engine, err := searchkit.ReadSearchEngineForTest(ctx, w.database.Pool, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	if searchkit.SearchEngineConditionsForTest(&engine) != "" {
		t.Fatalf("%q reads as the conditions %q, want none", (*searchkit.SearchParametersTextForTest(&parameters)), searchkit.SearchEngineConditionsForTest(&engine))
	}
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	read := testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest)
	before := bm25ReadWithoutConditionFirst(t, kinds, searchkit.SearchBM25ProductionDepthsForTest)
	requireConditionFirstCTEs(t, read)

	explain := func(read string, parameters searchkit.SearchParametersForTest) json.RawMessage {
		return testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchkit.SearchBM25NarrowForTest, parameters)
	}
	plan := explain(read, parameters)
	requireTheReadsBefore(t, "the read of "+(*searchkit.SearchParametersTextForTest(&parameters)), plan, explain(before, parameters))

	phrase := conditionSearch(conditionPhrase)
	control, phraseBefore := explain(testserver.Bm25ReadOn(phrase, searchkit.SearchBM25NarrowForTest), phrase), explain(before, phrase)
	explaintest.RequireControlFails(t, "the read of "+conditionPhrase, "the control",
		"a read that ran none of its condition-first rows from one that ran them", control,
		func(tb testing.TB) { requireTheReadsBefore(tb, "the control", control, phraseBefore) })
	for _, analyzed := range []json.RawMessage{plan, control} {
		reads, _ := bm25ReadsOutsideConditions(t, analyzed)
		for _, scan := range reads {
			if scan.Type == "Index Scan" && strings.HasPrefix(scan.Index, searchkit.SearchBM25IndexForTest) && strings.Contains(scan.OrderBy, "<@>") && scan.Parent != "Limit" {
				t.Errorf("an ordered body scan %+v runs under a %s, want directly under its Limit, which pg_textsearch seeds its top-k from", scan, scan.Parent)
			}
		}
	}
}

func requireTheSameReadsOutsideConditions(tb testing.TB, name string, plan, other json.RawMessage) {
	tb.Helper()
	reads, _ := bm25ReadsOutsideConditions(tb, plan)
	want, _ := bm25ReadsOutsideConditions(tb, other)
	if !slices.Equal(reads, want) {
		tb.Errorf("%s reads %+v outside its condition-first rows, want %+v:\n%s\nwant:\n%s", name, reads, want,
			explaintest.Outline(tb, plan), explaintest.Outline(tb, other))
	}
}

func requireTheConditionReadOnce(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	nodes := explaintest.Nodes(tb, plan)
	var calls int
	var runs float64
	for at, node := range nodes {
		if node.SubplanName != "CTE "+searchkit.SearchBM25ConditionCandidatesNameForTest {
			continue
		}
		for _, below := range explaintest.Subtree(nodes, at) {
			if nodes[below].Type == "Function Scan" && nodes[below].FunctionName == searchkit.SearchConditionWordsFunctionForTest {
				calls++
				runs += nodes[below].Loops
			}
		}
	}
	var own []string
	for kind, run := range bm25ConditionRuns(tb, plan) {
		for _, read := range run.other {
			own = append(own, kind+": "+read)
		}
	}
	if calls != 1 || runs != 1 || len(own) > 0 {
		tb.Errorf("%s reads the condition's words by %d scans of %s in %s run %v times, and its kinds read %v "+
			"of their own; want one scan there, run once, and none of the kinds' own:\n%s", name, calls,
			searchkit.SearchConditionWordsFunctionForTest, searchkit.SearchBM25ConditionCandidatesNameForTest, runs, own, explaintest.Outline(tb, plan))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheKindsReadTheConditionOnce(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDONCE", 3)
	ctx := context.Background()
	parameters := conditionSearch(conditionPhrase)
	apitest.DrainSearchItems(t, ctx, w.database)
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	read := testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest)
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchkit.SearchBM25NarrowForTest, parameters)
	requireTheConditionReadOnce(t, "the read", plan)
	requireConditionFirstBodies(t, "the read", plan, kinds)

	control := read
	must := searchkit.SearchParamForTest(searchkit.SearchBM25ParamsMustOfForTest(searchkit.SearchBM25ReadParamsForTest(searchkit.SearchSinceForTest)))
	for _, kind := range searchkit.SearchIndexedKindsForTest {
		planted := strings.Replace(control, searchkit.SearchBM25CandidatesOfForTest(kind), "s.search @@ "+searchkit.SearchBM25ConditionWordsQueryForTest(must), 1)
		if planted == control {
			t.Fatalf("the read holds no ctid test of %s's candidates to plant the control in:\n%s", kind, read)
		}
		control = planted
	}
	controlPlan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", control, searchkit.SearchBM25NarrowForTest, parameters)
	explaintest.RequireControlFails(t, "the read with each kind reading the condition itself", "the control",
		"a read whose kinds read the condition's matches once between them from one that read them once a kind",
		controlPlan, func(tb testing.TB) { requireTheConditionReadOnce(tb, "the control", controlPlan) })
}

// If this test fails because it is brittle, delete it.
func TestAConditionWithMoreCandidatesThanTheLimitReadsTheOrderedScans(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "CONDWIDE", 3)
	ctx := context.Background()
	parameters := conditionSearch(conditionPhrase)
	apitest.DrainSearchItems(t, ctx, w.database)
	kinds := searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))
	const limit = 10
	read, _ := searchkit.SearchBM25ReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, kinds, 0, searchkit.SearchBM25NarrowForTest, withCandidates(searchkit.SearchBM25ProductionDepthsForTest, limit))
	before := bm25ReadWithoutConditionFirst(t, kinds, withCandidates(searchkit.SearchBM25ProductionDepthsForTest, limit))

	plan := requireTheOrderedScansAnswer(t, "the read at a candidate limit of 10", ctx, w.database, read, before, parameters)
	if got := bm25ConditionCandidatesRead(t, plan); got != limit+1 {
		t.Errorf("the read at a candidate limit of 10 read %v candidates, want one past the limit, %d", got, limit+1)
	}

	control := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest), searchkit.SearchBM25NarrowForTest, parameters)
	explaintest.RequireControlFails(t, "the read at searchBM25ConditionCandidateLimit", "the control",
		"a read that scanned the kinds' indexes in score order from one that answered their condition-first rows",
		control, func(tb testing.TB) { requireOrderedBody(tb, "the control", control, "comment") })
}

func requireTheOrderedScansAnswer(t *testing.T, name string, ctx context.Context, database *store.Store, read, before string, parameters searchkit.SearchParametersForTest) json.RawMessage {
	t.Helper()
	plan := testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, format json) ", read, searchkit.SearchBM25NarrowForTest, parameters)
	runs := bm25ConditionRuns(t, plan)
	for _, kind := range searchkit.SearchKindsRankedForTest(searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters)))) {
		requireOrderedBody(t, name, plan, kind)
		if run := runs[kind]; run.tidRuns != 0 {
			t.Errorf("%s read %s's condition-first rows %v times, want none", name, kind, run.tidRuns)
		}
	}
	got := bm25ReadAnswerOf(t, ctx, database, read, searchkit.SearchBM25NarrowForTest, parameters)
	want := bm25ReadAnswerOf(t, ctx, database, before, searchkit.SearchBM25NarrowForTest, parameters)
	if !slices.Equal(searchkit.SearchBM25ReadListsForTest(&got), searchkit.SearchBM25ReadListsForTest(&want)) || !slices.Equal(searchkit.SearchBM25ReadKindsForTest(&got), searchkit.SearchBM25ReadKindsForTest(&want)) || !slices.Equal(searchkit.SearchBM25ReadIdsForTest(&got), searchkit.SearchBM25ReadIdsForTest(&want)) {
		t.Errorf("%s answers %v %v %v, want the read without condition-first rows' %v %v %v",
			name, searchkit.SearchBM25ReadListsForTest(&got), searchkit.SearchBM25ReadKindsForTest(&got), searchkit.SearchBM25ReadIdsForTest(&got), searchkit.SearchBM25ReadListsForTest(&want), searchkit.SearchBM25ReadKindsForTest(&want), searchkit.SearchBM25ReadIdsForTest(&want))
	}
	return plan
}

func bm25ConditionCandidatesRead(tb testing.TB, plan json.RawMessage) float64 {
	tb.Helper()
	nodes := explaintest.Nodes(tb, plan)
	for _, node := range nodes {
		if node.SubplanName == "CTE "+searchkit.SearchBM25ConditionCandidatesNameForTest {
			return node.Rows * node.Loops
		}
	}
	return 0
}
