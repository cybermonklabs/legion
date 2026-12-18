package api

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// conditionPhrase is the condition the tests below write: a quoted phrase, which
// websearch_to_tsquery reads as 'lantern' <-> 'keeper', so an item that holds both words apart
// holds the words the read ranks by and does not meet the condition.
const conditionPhrase = `"lantern keeper"`

// conditionMatch is a text that meets conditionPhrase, saying it times times in 20 lexemes, so
// two such texts differ in their BM25 scores by how often each says it alone.
func conditionMatch(times int) string {
	return strings.Repeat("lantern keeper ", times) + bm25Padding(20-2*times)
}

// writeConditionDecoys writes count comments on w's issue that hold both words of conditionPhrase
// and not the phrase: an ordered scan of the comments' bm25 index answers them, and the condition
// holds each back.
func writeConditionDecoys(t *testing.T, w *searchAtCutWorld, count int) {
	t.Helper()
	for i := range count {
		w.comment(t, fmt.Sprintf("the keeper %d lit a lantern", i))
	}
}

// conditionSearch is a search of every kind and every project, as alice, for text.
func conditionSearch(text string) searchParameters {
	return searchParameters{text: text, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
}

// searchIndexSetOf is the set that holds the search index name alone (store.SearchIndexSet).
func searchIndexSetOf(t testing.TB, name string) store.SearchIndexSet {
	t.Helper()
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == name })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", name)
	}
	return store.SearchIndexSet(1) << at
}

// bm25CommentTextOrder is the comments of ids in the order the read gives candidates scored from
// their texts: by bm25_text_bm25query_score of ranked on searchBM25Index, then newest first and by
// id (searchBM25ReadSQL).
func bm25CommentTextOrder(t testing.TB, ctx context.Context, database *store.Store, ranked string, ids ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select s.id from search_items s
		where s.kind = 'comment' and s.id = any($1)
		order by bm25_text_bm25query_score(s.text, to_bm25query(`+store.QuoteLiteral(ranked)+`, `+store.QuoteLiteral(searchBM25Index)+`)),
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

// bm25ReadOfParameters is the answer of the bm25 read of parameters as a search runs it
// (readBM25ForTest), in a transaction of its own rolled back after it.
func bm25ReadOfParameters(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) searchBM25Read {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, searchStatementBound)
	if err != nil {
		t.Fatalf("read the bm25 candidates of %q: %v", parameters.text, err)
	}
	return read
}

// namedComments is the read's body list as names gives its comments, and "<kind> <id>" for any
// other candidate.
func namedComments(read searchBM25Read, names map[string]string) []string {
	var named []string
	for _, item := range bm25BodyList(read) {
		if name, ok := names[strings.TrimPrefix(item, "comment ")]; ok {
			item = name
		}
		named = append(named, item)
	}
	return named
}

// bm25ConditionRun is what a plan of a bm25 read holds and ran of one kind's body list
// (searchBM25ConditionFirst): whether it holds the kind's condition-first CTE (condition_<kind>);
// the reads of search_items by ctid in that CTE (Tid Scan), the kind's rows of the condition's
// candidates (searchBM25CandidatesOf), and how many times they ran; every other read of
// search_items or bitmap index scan in it, outside the subplans of its filters; how many times the
// read answered those rows, the CTE's scan outside the InitPlans that count them; and how many
// times the ordered scan of the kind's own bm25 index ran. Run counts are 0 in a plan explained
// without ANALYZE.
type bm25ConditionRun struct {
	cte                        bool
	tidScans                   int
	tidRuns, answered, scanned float64
	other                      []string
}

// bm25ConditionRuns is each kind's bm25ConditionRun in plan.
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
		for _, kind := range searchIndexedKinds {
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
			case node.Type == "Index Scan" && node.Index == searchBM25KindIndex(kind) && strings.Contains(node.OrderBy, "<@>"):
				run.scanned += node.Loops
			}
			runs[kind] = run
		}
	}
	return runs
}

// requireConditionFirstBodies holds an analyzed plan of a bm25 read to answering the body
// candidates of each kind of kinds from its condition-first rows: read by ctid from the condition's
// candidates alone and answered, with the ordered scan of the kind's own bm25 index never run.
func requireConditionFirstBodies(tb testing.TB, name string, plan json.RawMessage, kinds searchKinds) {
	tb.Helper()
	runs := bm25ConditionRuns(tb, plan)
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		run := runs[kind]
		if !run.cte || run.tidScans != 1 || run.tidRuns < 1 || len(run.other) > 0 || run.answered < 1 || run.scanned != 0 {
			tb.Errorf("%s: %s's condition-first rows (CTE held %v) read by ctid by %d scans run %v times, by other reads %v, "+
				"answered %v times, and its ordered scan of %s run %v times; want them read by ctid alone and "+
				"answered, and no ordered scan:\n%s", name, kind, run.cte, run.tidScans, run.tidRuns, run.other,
				run.answered, searchBM25KindIndex(kind), run.scanned, explaintest.Outline(tb, plan))
		}
	}
}

// requireOrderedBody holds an analyzed plan of a bm25 read to answering kind's body candidates
// from the ordered scan of its own bm25 index, with its condition-first rows held and not answered.
func requireOrderedBody(tb testing.TB, name string, plan json.RawMessage, kind string) {
	tb.Helper()
	run := bm25ConditionRuns(tb, plan)[kind]
	if !run.cte || run.answered != 0 || run.scanned < 1 {
		tb.Errorf("%s: %s's condition-first rows (CTE held %v) answered %v times and its ordered scan of %s run %v times; "+
			"want them not answered and the ordered scan run:\n%s", name, kind, run.cte, run.answered, searchBM25KindIndex(kind),
			run.scanned, explaintest.Outline(tb, plan))
	}
}

// A query that writes a condition few rows of each kind meet reads those rows whole
// (searchBM25ConditionFirst): each kind's rows that meet it, read through the GIN index with every
// test the kind's ordered scan makes, at most searchBM25ConditionCutoff of them, are its body
// candidates, scored from their texts as the narrow read scores every candidate, and the ordered
// scan of the kind's own bm25 index never runs. The fixture's three comments that meet the phrase
// say it 5, 3 and 1 times in texts of one length, written medium, weak, strong, an order neither
// their scores nor its reverse give, so the body list holds them strong, medium, weak only where
// each is scored from its text; twenty comments hold both words apart, which the ordered comment
// scan reads and the condition holds back.
//
// Control: the read with the cut-off at 0, where the comments' three matches are more than the
// cut-off, runs the ordered comment scan and fails the plan's check.
func TestAConditionWithFewMatchesReadsThemAllScoredFromTheirText(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDFEW", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	medium := w.comment(t, conditionMatch(3))
	weak := w.comment(t, conditionMatch(1))
	strong := w.comment(t, conditionMatch(5))
	writeConditionDecoys(t, w, 20)
	names := map[string]string{strong: "strong", medium: "medium", weak: "weak"}
	want := []string{"strong", "medium", "weak"}
	parameters := conditionSearch(conditionPhrase)
	drainSearchItems(t, ctx, w.database)
	var byText []string
	for _, id := range bm25CommentTextOrder(t, ctx, w.database, "lantern keeper", strong, medium, weak) {
		byText = append(byText, names[id])
	}
	if !slices.Equal(byText, want) {
		t.Fatalf("the comments' texts score them %v, want %v, so the read's order says they were scored from their texts", byText, want)
	}

	read, path := bm25ReadOf(t, w.database, parameters)
	if path != searchBM25Narrow {
		t.Fatalf("a query that writes a condition reads on path %s, want narrow", path)
	}
	kinds := parameters.kinds.candidateKinds()
	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, path, parameters)
	requireConditionFirstBodies(t, "the read", plan, kinds)
	if got := namedComments(bm25ReadOfParameters(t, ctx, w.database, parameters), names); !slices.Equal(got, want) {
		t.Errorf("the read's body list is %v, want every comment that meets the phrase, scored from its text: %v", got, want)
	}

	control, _ := searchBM25ReadSQL(searchOneProject, searchSince, kinds, 0, searchBM25Narrow, searchBM25RescoreDepth, 0, searchBM25ConditionCandidateLimit)
	controlPlan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", control, path, parameters)
	explaintest.RequireControlFails(t, "the read with the cut-off at 0", "the control",
		"a read that answered each kind from its condition-first rows from one that scanned the kind's index in score order",
		controlPlan, func(tb testing.TB) { requireConditionFirstBodies(tb, "the control", controlPlan, kinds) })
}

// A kind whose condition more rows meet than the cut-off reads as the narrow read read it before
// (searchBM25ConditionFirst): its condition-first rows, read to one past the cut-off, are not
// answered, and the ordered scan of the kind's own bm25 index answers its body candidates, the
// rows the read without condition-first rows answers (the read while the GIN index is missing,
// which holds none), in its order. Read at a cut-off of 2, the fixture's five comments that meet
// the phrase are more than the cut-off, and the body list holds all five, where the condition-first
// rows hold three.
//
// Control: the read at searchBM25ConditionCutoff, which five matches are within, answers the
// comments from their condition-first rows and fails the plan's check.
func TestAConditionWithMoreMatchesThanTheCutoffReadsTheOrderedScan(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDMANY", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	var matches []string
	for times := range 5 {
		matches = append(matches, w.comment(t, conditionMatch(times+1)))
	}
	writeConditionDecoys(t, w, 20)
	parameters := conditionSearch(conditionPhrase)
	drainSearchItems(t, ctx, w.database)
	kinds := parameters.kinds.candidateKinds()
	read, _ := searchBM25ReadSQL(searchOneProject, searchSince, kinds, 0, searchBM25Narrow, searchBM25RescoreDepth, 2, searchBM25ConditionCandidateLimit)
	before, _ := searchBM25ReadSQL(searchOneProject, searchSince, kinds, searchIndexSetOf(t, searchBM25CountIndex),
		searchBM25Narrow, searchBM25RescoreDepth, 2, searchBM25ConditionCandidateLimit)
	if strings.Contains(before, "condition_") {
		t.Fatalf("the read while the GIN index is missing holds condition-first rows:\n%s", before)
	}

	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
	requireOrderedBody(t, "the read at a cut-off of 2", plan, "comment")
	got := bm25ReadAnswerOf(t, ctx, w.database, read, searchBM25Narrow, parameters)
	want := bm25ReadAnswerOf(t, ctx, w.database, before, searchBM25Narrow, parameters)
	byText := bm25CommentTextOrder(t, ctx, w.database, "lantern keeper", matches...)
	var body []string
	for _, id := range byText {
		body = append(body, "comment "+id)
	}
	if !slices.Equal(bm25BodyList(got), body) || !slices.Equal(got.lists, want.lists) || !slices.Equal(got.kinds, want.kinds) || !slices.Equal(got.ids, want.ids) {
		t.Errorf("the read at a cut-off of 2 answers %v %v %v, want the read without condition-first rows' %v %v %v, whose body list is the five matches by their text scores %v",
			got.lists, got.kinds, got.ids, want.lists, want.kinds, want.ids, body)
	}

	control := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
	explaintest.RequireControlFails(t, "the read at searchBM25ConditionCutoff", "the control",
		"a read that scanned the kind's index in score order from one that answered its condition-first rows",
		control, func(tb testing.TB) { requireOrderedBody(tb, "the control", control, "comment") })
}

// The condition-first rows of a kind are the rows its ordered scan would answer of every row that
// meets the condition: they pass the same tests, the reader's access among them, before they are
// counted against the cut-off (searchBM25ConditionFirst), so a row the reader may not read is
// neither answered nor counted. Two comments of OPEN, which bob reads, and one of VAULT, which he
// does not, meet the phrase; read as bob at a cut-off of 2, the comments' condition-first rows are
// the two of OPEN, within the cut-off, so the read answers them and runs no ordered comment scan.
//
// Control: the same read without its owner filter (bm25ReadWithoutOwnerFilter) counts VAULT's
// comment too, three past the cut-off of 2, so it runs the ordered scan and fails the plan's check,
// and it answers VAULT's comment, so the comment is one the condition and the filters but the
// owner's hold in.
func TestAnUnreadableMatchNeitherAppearsNorCountsTowardTheCutoff(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	ctx := context.Background()
	open := []string{
		searchComment(t, f.handler, "OPEN-1", "alice", conditionMatch(1)),
		searchComment(t, f.handler, "OPEN-1", "alice", conditionMatch(2)),
	}
	vault := searchComment(t, f.handler, "VAULT-1", "alice", conditionMatch(3))
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	parameters := searchParameters{text: conditionPhrase, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
	kinds := parameters.kinds.candidateKinds()
	read, _ := searchBM25ReadSQL(searchOneProject, searchSince, kinds, 0, searchBM25Narrow, searchBM25RescoreDepth, 2, searchBM25ConditionCandidateLimit)

	plan := explainBM25Read(t, ctx, f.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
	requireConditionFirstBodies(t, "bob's read at a cut-off of 2", plan, kinds)
	body := bm25BodyList(bm25ReadAnswerOf(t, ctx, f.database, read, searchBM25Narrow, parameters))
	for _, id := range open {
		if !slices.Contains(body, "comment "+id) {
			t.Errorf("bob's read answers %v, want OPEN's comment %s, which he reads and which meets the phrase", body, id)
		}
	}
	if slices.Contains(body, "comment "+vault) {
		t.Errorf("bob's read answers VAULT's comment %s, which he may not read", vault)
	}

	without := bm25ReadWithoutOwnerFilter(t, read)
	controlPlan := explainBM25Read(t, ctx, f.database, "explain (analyze, format json) ", without, searchBM25Narrow, parameters)
	explaintest.RequireControlFails(t, "bob's read at a cut-off of 2 without its owner filter", "the control",
		"a read that counted only the rows its reader may read from one that counted every row that meets the condition",
		controlPlan, func(tb testing.TB) { requireConditionFirstBodies(tb, "the control", controlPlan, kinds) })
	if body := bm25BodyList(bm25ReadAnswerOf(t, ctx, f.database, without, searchBM25Narrow, parameters)); !slices.Contains(body, "comment "+vault) {
		t.Errorf("the read without its owner filter answers %v, want VAULT's comment %s, so the owner filter is what holds it out", body, vault)
	}
}

// The condition's candidates, the read's cost gate (searchBM25ConditionCandidates), count the rows
// of every project that hold the condition's words, those the reader may not read among them, as
// the keyword statistics do (INFRA-6722 spec v17's R5, widened by Sami's answer at 2026-12-18
// 01:16Z, dispatch://INFRA-6722/ask/b88a37ab-4cc0-4f05-a937-d5e6aed5e068), and nothing of them
// reaches the answer: each kind reads its own rows from them with every test its ordered scan
// makes, the owner's among them. Two comments of OPEN, which bob reads, and one of VAULT, which he
// does not, meet the phrase, three candidates. Read as bob at a candidate limit of 3, the gate
// passes and the comments answer their condition-first rows; at a limit of 2 it fails, which only
// VAULT's comment can make it do, since bob reads two, and the comments' ordered scan answers. Neither
// read answers VAULT's comment.
//
// Controls: the read at the limit of 3, whose gate passes, fails the check of the ordered scan the
// limit of 2 makes; and the read at the limit of 3 without its owner filter
// (bm25ReadWithoutOwnerFilter) answers VAULT's comment, so the owner filter is what holds it out.
func TestAnUnreadableMatchCountsTowardTheGateAndIsNeverAnswered(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	ctx := context.Background()
	open := []string{
		searchComment(t, f.handler, "OPEN-1", "alice", conditionMatch(1)),
		searchComment(t, f.handler, "OPEN-1", "alice", conditionMatch(2)),
	}
	vault := searchComment(t, f.handler, "VAULT-1", "alice", conditionMatch(3))
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	parameters := searchParameters{text: conditionPhrase, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
	kinds := parameters.kinds.candidateKinds()
	readAt := func(limit int) string {
		read, _ := searchBM25ReadSQL(searchOneProject, searchSince, kinds, 0, searchBM25Narrow, searchBM25RescoreDepth, searchBM25ConditionCutoff, limit)
		return read
	}
	explain := func(read string) json.RawMessage {
		return explainBM25Read(t, ctx, f.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
	}
	body := func(read string) []string {
		return bm25BodyList(bm25ReadAnswerOf(t, ctx, f.database, read, searchBM25Narrow, parameters))
	}

	passes, fails := explain(readAt(3)), explain(readAt(2))
	requireConditionFirstBodies(t, "bob's read at a candidate limit of 3", passes, kinds)
	requireOrderedBody(t, "bob's read at a candidate limit of 2", fails, "comment")
	if got := bm25ConditionCandidatesRead(t, fails); got != 3 {
		t.Errorf("bob's read at a candidate limit of 2 read %v candidates, want three, VAULT's comment among them", got)
	}
	for limit, answered := range map[int][]string{3: body(readAt(3)), 2: body(readAt(2))} {
		for _, id := range open {
			if !slices.Contains(answered, "comment "+id) {
				t.Errorf("bob's read at a candidate limit of %d answers %v, want OPEN's comment %s", limit, answered, id)
			}
		}
		if slices.Contains(answered, "comment "+vault) {
			t.Errorf("bob's read at a candidate limit of %d answers VAULT's comment %s, which he may not read", limit, vault)
		}
	}

	explaintest.RequireControlFails(t, "bob's read at a candidate limit of 3", "the control",
		"a read whose gate the unreadable candidate failed from one whose gate passed",
		passes, func(tb testing.TB) { requireOrderedBody(tb, "the control", passes, "comment") })
	if answered := body(bm25ReadWithoutOwnerFilter(t, readAt(3))); !slices.Contains(answered, "comment "+vault) {
		t.Errorf("the read at a candidate limit of 3 without its owner filter answers %v, want VAULT's comment %s, so the owner filter is what holds it out",
			answered, vault)
	}
}

// bm25SearchItemsRead is what requireTheReadsBefore compares of one read of a relation in a plan
// of a bm25 read: the node, its relation and index, the condition and ordering it reads the index
// by, with each alias's number removed (planAliasNumber), the node it runs directly under, and, in
// an analyzed plan, how many times it ran.
type bm25SearchItemsRead struct {
	Type, Relation, Index, IndexCond, OrderBy, Parent string
	Loops                                             float64
}

// planAliasNumber is the number EXPLAIN gives an alias the statement uses more than once (`c_5.`),
// which a CTE that names the same aliases moves in every condition after it.
var planAliasNumber = regexp.MustCompile(`\b([a-z]+)_[0-9]+\.`)

// bm25ReadsOutsideConditions is every read of a relation, and every bitmap index scan, in plan,
// in the plan's order, but those in a condition-first CTE (condition_<kind>), and the nodes in
// those CTEs that read a relation or ran.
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
			IndexCond: planAliasNumber.ReplaceAllString(node.IndexCond, "$1."), OrderBy: planAliasNumber.ReplaceAllString(node.OrderBy, "$1."),
			Parent: parent, Loops: node.Loops})
	}
	return reads, inConditions
}

// requireTheReadsBefore holds plan, an analyzed plan of a bm25 read, to the reads of before, the
// analyzed plan of the read without condition-first rows: in the same order, each with the same
// relation, index, conditions, parent and runs, and none of its condition-first CTEs reading a
// relation or running.
func requireTheReadsBefore(tb testing.TB, name string, plan, before json.RawMessage) {
	tb.Helper()
	reads, inConditions := bm25ReadsOutsideConditions(tb, plan)
	want, _ := bm25ReadsOutsideConditions(tb, before)
	if len(inConditions) > 0 || !slices.Equal(reads, want) {
		tb.Errorf("%s ran %v in its condition-first rows and read %+v, want nothing run there and the reads of the read before %+v:\n%s",
			name, inConditions, reads, want, explaintest.Outline(tb, plan))
	}
}

// A query that writes no condition reads what the narrow read read before
// (searchBM25ConditionFirst): each kind's condition-first rows test that the query's conditions are
// not empty, which the conditions, a literal in the read's text, make false where Postgres plans
// the read, so their CTEs read nothing and no scan of them runs. Every read of a relation in the
// read's analyzed plan is then the read of the read without condition-first rows (the read while
// the GIN index is missing, which holds none), in the same order and as many times, each ordered
// body scan directly under its Limit, the plan node pg_textsearch 1.5.1 reads its top-k from (its
// planner hook's tp_attach_seed_hints). The read's text holds a condition-first CTE for every
// kind, so the check is not vacuous.
//
// Control: the same check of the read of the phrase, which runs its condition-first rows, fails.
func TestASearchWithNoConditionRunsTheReadBefore(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDPLAIN", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	for times := range 3 {
		w.comment(t, conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 20)
	parameters := conditionSearch("lantern keeper")
	engine, err := readSearchEngine(ctx, w.database.Pool, parameters.text)
	if err != nil {
		t.Fatal(err)
	}
	if engine.conditions != "" {
		t.Fatalf("%q reads as the conditions %q, want none", parameters.text, engine.conditions)
	}
	kinds := parameters.kinds.candidateKinds()
	read := bm25ReadOn(parameters, searchBM25Narrow)
	before, _ := searchBM25ReadSQL(searchOneProject, searchSince, kinds, searchIndexSetOf(t, searchBM25CountIndex),
		searchBM25Narrow, searchBM25RescoreDepth, searchBM25ConditionCutoff, searchBM25ConditionCandidateLimit)
	for _, kind := range searchIndexedKinds {
		if !strings.Contains(read, "condition_"+kind+" as materialized") {
			t.Errorf("the narrow read holds no condition-first rows of %s, so this test checks nothing of them:\n%s", kind, read)
		}
	}

	explain := func(read string, parameters searchParameters) json.RawMessage {
		return explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
	}
	plan := explain(read, parameters)
	requireTheReadsBefore(t, "the read of "+parameters.text, plan, explain(before, parameters))

	phrase := conditionSearch(conditionPhrase)
	control, phraseBefore := explain(bm25ReadOn(phrase, searchBM25Narrow), phrase), explain(before, phrase)
	explaintest.RequireControlFails(t, "the read of "+conditionPhrase, "the control",
		"a read that ran none of its condition-first rows from one that ran them", control,
		func(tb testing.TB) { requireTheReadsBefore(tb, "the control", control, phraseBefore) })
	for _, analyzed := range []json.RawMessage{plan, control} {
		reads, _ := bm25ReadsOutsideConditions(t, analyzed)
		for _, scan := range reads {
			if scan.Type == "Index Scan" && strings.HasPrefix(scan.Index, searchBM25Index) && strings.Contains(scan.OrderBy, "<@>") && scan.Parent != "Limit" {
				t.Errorf("an ordered body scan %+v runs under a %s, want directly under its Limit, which pg_textsearch seeds its top-k from", scan, scan.Parent)
			}
		}
	}
}

// bm25ConditionCandidateReads is how a plan of a bm25 read reads search_items in the CTE of the
// scan of the condition's words (searchBM25ConditionCandidates): whether it holds that CTE, how
// many bitmap heap scans of the table there read it through searchItemsSearchIndex alone, and every
// other read of the table or bitmap index scan there.
func bm25ConditionCandidateReads(tb testing.TB, plan json.RawMessage) (held bool, ginScans int, other []string) {
	tb.Helper()
	nodes := explaintest.Nodes(tb, plan)
	for at, node := range nodes {
		if node.SubplanName != "CTE "+searchBM25ConditionWordsName {
			continue
		}
		held = true
		for _, below := range explaintest.Subtree(nodes, at) {
			read := nodes[below]
			switch {
			case read.Type == "Bitmap Index Scan" && read.Index != searchItemsSearchIndex:
				other = append(other, read.String())
			case read.Relation == "search_items" && read.Type == "Bitmap Heap Scan":
				ginScans++
			case read.Relation == "search_items":
				other = append(other, read.String())
			}
		}
	}
	return held, ginScans, other
}

// requireConditionFirstThroughGIN holds a plan of the bm25 read of a query that writes a condition
// to reading the condition's candidates by one bitmap heap scan of search_items whose every bitmap
// index scan reads searchItemsSearchIndex, and by no other read of the table, and the condition-first
// rows of each kind of kinds by ctid from them alone.
func requireConditionFirstThroughGIN(tb testing.TB, name string, plan json.RawMessage, kinds searchKinds) {
	tb.Helper()
	if held, ginScans, other := bm25ConditionCandidateReads(tb, plan); !held || ginScans != 1 || len(other) > 0 {
		tb.Errorf("%s reads the condition's candidates (CTE held %v) by %d bitmap heap scans through %s alone and by %v, "+
			"want one such scan and no other read:\n%s", name, held, ginScans, searchItemsSearchIndex, other, explaintest.Outline(tb, plan))
	}
	runs := bm25ConditionRuns(tb, plan)
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		if run := runs[kind]; !run.cte || run.tidScans != 1 || len(run.other) > 0 {
			tb.Errorf("%s reads %s's condition-first rows (CTE held %v) by %d reads by ctid and by %v, "+
				"want one read by ctid and no other read:\n%s", name, kind, run.cte, run.tidScans, run.other,
				explaintest.Outline(tb, plan))
		}
	}
}

// The condition's candidates are read through the GIN index, search_items_search
// (searchBM25ConditionCandidates), and each kind's condition-first rows by ctid from them
// (searchBM25ConditionFirst), under the read's own settings, which turn sequential scans, bitmap
// scans and sorts off (searchBM25PlanSettings) and which the condition-first rows change nothing
// of, for a search of every kind and for one of comments, whose ordered scans test the kinds it asks
// for (searchBM25KindFilter). PostgreSQL reads a GIN index by a bitmap scan alone, so that read and
// a sequential scan of search_items each count one disabled plan node, and the planner, which
// counts those first, chooses between the two by cost, for the scan's every row, since it is a CTE
// of its own (condition_words): so the candidates of a condition few items hold read the index, as
// production's do, and the fixture holds 5,000 other comments, analyzed, since a table of a few
// dozen items reads whole for less than through any index. The candidates test no kind, so no
// btree index of the kind competes, and each kind's CTE tests its kind written `(s.kind =
// 'comment') is true` beside its ctid test, so none competes there either.
//
// Control: the read with the candidates' test of the condition written `(...) is true`, which no
// index serves, reads the candidates by a sequential scan and fails the check.
func TestTheConditionFirstRowsAreReadThroughTheGINIndex(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDGIN", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	for times := range 3 {
		w.comment(t, conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 20)
	if _, err := w.database.Pool.Exec(ctx, `insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', 'filler ' || md5(n::text) from generate_series(1, 5000) n`, w.issue); err != nil {
		t.Fatalf("write 5,000 other comments: %v", err)
	}
	drainThenAnalyze(t, ctx, w.database, "analyze search_items")
	comments, _ := parseSearchKinds([]string{"comment"})
	every, ofComments := conditionSearch(conditionPhrase), conditionSearch(conditionPhrase)
	ofComments.kinds = comments
	for _, parameters := range []searchParameters{every, ofComments} {
		plan := explainBM25Read(t, ctx, w.database, "explain (format json) ", bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
		requireConditionFirstThroughGIN(t, fmt.Sprintf("the read of kinds %v", parameters.kinds.ranked()), plan, parameters.kinds.candidateKinds())
	}

	read := bm25ReadOn(ofComments, searchBM25Narrow)
	test := searchBM25ConditionCandidateTest(searchParam(searchBM25ReadParams(searchSince).must))
	unindexed := strings.Replace(read, test, "("+test+") is true", 1)
	if unindexed == read {
		t.Fatalf("the comments' read holds no candidates' test of the condition to plant the control in:\n%s", read)
	}
	control := explainBM25Read(t, ctx, w.database, "explain (format json) ", unindexed, searchBM25Narrow, ofComments)
	explaintest.RequireControlFails(t, "the comments' read with its candidates' test written `is true`", "the control",
		"a read of the condition's candidates through the GIN index from one through no index", control,
		func(tb testing.TB) {
			requireConditionFirstThroughGIN(tb, "the control", control, comments.candidateKinds())
		})
}

// bm25ReadPlanUnder is the plan of read, the bm25 read of parameters on the narrow path, under the
// read's settings (searchBM25ReadPlanSettings) and settings after them, explained as
// explainBM25Read explains it.
func bm25ReadPlanUnder(t testing.TB, ctx context.Context, database *store.Store, read string, parameters searchParameters, settings ...string) json.RawMessage {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range append([]string{searchBM25ReadPlanSettings}, settings...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	_, names := parameters.bm25Read(searchBM25Narrow)
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+read, searchBM25ReadArguments(parameters, engine, names)...).Scan(&raw); err != nil {
		t.Fatalf("explain the read of %q: %v", parameters.text, err)
	}
	return explaintest.OnePlan(t, raw)
}

// requireTheSameReadsOutsideConditions holds plan to reading every relation outside its
// condition-first CTEs as other does (bm25ReadsOutsideConditions).
func requireTheSameReadsOutsideConditions(tb testing.TB, name string, plan, other json.RawMessage) {
	tb.Helper()
	reads, _ := bm25ReadsOutsideConditions(tb, plan)
	want, _ := bm25ReadsOutsideConditions(tb, other)
	if !slices.Equal(reads, want) {
		tb.Errorf("%s reads %+v outside its condition-first rows, want %+v:\n%s\nwant:\n%s", name, reads, want,
			explaintest.Outline(tb, plan), explaintest.Outline(tb, other))
	}
}

// The read of a condition plans every read but its condition-first rows' as the read before did
// (searchBM25ConditionFirst): under the read's settings, which the condition-first rows change
// nothing of, every other read of the read of the phrase over every kind, the ordered body and
// title scans, the Boolean scans of the few names, the reads by ctid and the owner probes, is the
// read of the read without condition-first rows (the read while the GIN index is missing, which
// holds none), node for node, each ordered body scan directly under its Limit. The read's text holds
// a condition-first CTE for every kind, so the check is not vacuous.
//
// Control: the read with bitmap scans on, which the GIN index needs and the read's settings turn
// off, reads the few names (searchBM25FewTitlesScan) by a bitmap scan of search_items_search where
// it reads them by ctid, and fails the check: so the condition-first rows read the GIN index with
// the read's settings as they are (TestTheConditionFirstRowsAreReadThroughTheGINIndex).
func TestTheReadOfAConditionPlansEveryOtherReadAsBefore(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDOTHER", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	for times := range 3 {
		w.comment(t, conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 20)
	parameters := conditionSearch(conditionPhrase)
	drainSearchItems(t, ctx, w.database)
	read := bm25ReadOn(parameters, searchBM25Narrow)
	for _, kind := range searchIndexedKinds {
		if !strings.Contains(read, "condition_"+kind+" as materialized") {
			t.Errorf("the narrow read holds no condition-first rows of %s, so this test checks nothing of them:\n%s", kind, read)
		}
	}
	before, _ := searchBM25ReadSQL(searchOneProject, searchSince, parameters.kinds.candidateKinds(), searchIndexSetOf(t, searchBM25CountIndex),
		searchBM25Narrow, searchBM25RescoreDepth, searchBM25ConditionCutoff, searchBM25ConditionCandidateLimit)
	beforePlan := bm25ReadPlanUnder(t, ctx, w.database, before, parameters)
	requireTheSameReadsOutsideConditions(t, "the read of the phrase", bm25ReadPlanUnder(t, ctx, w.database, read, parameters), beforePlan)
	bitmaps := bm25ReadPlanUnder(t, ctx, w.database, read, parameters, "set local enable_bitmapscan = on")
	explaintest.RequireControlFails(t, "the read of the phrase with bitmap scans on", "the control",
		"a read that plans its other reads as before from one whose other reads a setting changed", bitmaps,
		func(tb testing.TB) { requireTheSameReadsOutsideConditions(tb, "the control", bitmaps, beforePlan) })
}

// requireTheConditionReadOnce holds an analyzed plan of a bm25 read of a query that writes a
// condition to reading the condition's matches once between every kind: one read of search_items,
// run once, in the CTE condition_words (searchBM25ConditionCandidates), and each kind's
// condition-first rows read from them by ctid alone, with no read of the table of their own. How
// condition_words reads the table is TestTheConditionFirstRowsAreReadThroughTheGINIndex's check.
func requireTheConditionReadOnce(tb testing.TB, name string, plan json.RawMessage) {
	tb.Helper()
	nodes := explaintest.Nodes(tb, plan)
	var words []string
	var runs float64
	for at, node := range nodes {
		if node.SubplanName != "CTE "+searchBM25ConditionWordsName {
			continue
		}
		for _, below := range explaintest.Subtree(nodes, at) {
			if nodes[below].Relation == "search_items" {
				words = append(words, nodes[below].String())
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
	if len(words) != 1 || runs != 1 || len(own) > 0 {
		tb.Errorf("%s reads the condition's words by %d reads of search_items in %s run %v times, and its kinds read %v "+
			"of their own; want one read there, run once, and none of the kinds' own:\n  %s\n%s", name, len(words),
			searchBM25ConditionWordsName, runs, own, strings.Join(words, "\n  "), explaintest.Outline(tb, plan))
	}
}

// The kinds of the read of a query that writes a condition read the condition's matches once
// between them (searchBM25ConditionCandidates): one read of search_items, run once, and each kind's
// condition-first rows then read those of its kind by ctid. On production on 2026-12-18 each kind
// read them itself, so the heap recheck of a phrase ran five times over the same rows: 15.0 s of the
// 15.2 s the read of `"rows not filed"` took
// (dispatch://INFRA-8556/artifact/infra8556-condreal-part1-production-txt and its seven siblings).
//
// Control: the read with each kind's ctid test planted as the candidates' own test of the condition,
// so each kind reads its rows from the table itself as the read first did, reads them once a kind
// and fails the check.
func TestTheKindsReadTheConditionOnce(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDONCE", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	for times := range 3 {
		w.comment(t, conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 20)
	parameters := conditionSearch(conditionPhrase)
	drainSearchItems(t, ctx, w.database)
	kinds := parameters.kinds.candidateKinds()
	read := bm25ReadOn(parameters, searchBM25Narrow)
	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
	requireTheConditionReadOnce(t, "the read", plan)
	requireConditionFirstBodies(t, "the read", plan, kinds)

	control := read
	must := searchParam(searchBM25ReadParams(searchSince).must)
	for _, kind := range searchIndexedKinds {
		planted := strings.Replace(control, searchBM25CandidatesOf(kind), searchBM25ConditionCandidateTest(must), 1)
		if planted == control {
			t.Fatalf("the read holds no ctid test of %s's candidates to plant the control in:\n%s", kind, read)
		}
		control = planted
	}
	controlPlan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", control, searchBM25Narrow, parameters)
	explaintest.RequireControlFails(t, "the read with each kind reading the condition itself", "the control",
		"a read whose kinds read the condition's matches once between them from one that read them once a kind",
		controlPlan, func(tb testing.TB) { requireTheConditionReadOnce(tb, "the control", controlPlan) })
}

// A condition whose words more rows hold than the candidate limit reads each kind's ordered scan,
// as the read before condition-first rows did (searchBM25ConditionCandidates): the candidates are
// read to one past the limit and no further, no kind's condition-first rows are read or answered,
// and the read answers what the read without condition-first rows answers (the read while the GIN
// index is missing, which holds none). On production on 2026-12-18 a condition's rows cost the
// read about what its candidates cost, 6.2 s for 94,095 and 15.0 s for 218,163, where the ordered
// scans took 1.0 s and 0.9 s. Read at a limit of 10, the fixture's 3 comments that meet the phrase
// and 20 that hold both words apart are 23 candidates, past the limit.
//
// Control: the read at searchBM25ConditionCandidateLimit, which 23 candidates are within, answers the
// comments from their condition-first rows and fails the plan's check.
func TestAConditionWithMoreCandidatesThanTheLimitReadsTheOrderedScans(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CONDWIDE", "Harbour survey", "Readings of the old pump house.")
	ctx := context.Background()
	for times := range 3 {
		w.comment(t, conditionMatch(times+1))
	}
	writeConditionDecoys(t, w, 20)
	parameters := conditionSearch(conditionPhrase)
	drainSearchItems(t, ctx, w.database)
	kinds := parameters.kinds.candidateKinds()
	const limit = 10
	read, _ := searchBM25ReadSQL(searchOneProject, searchSince, kinds, 0, searchBM25Narrow, searchBM25RescoreDepth, searchBM25ConditionCutoff, limit)
	before, _ := searchBM25ReadSQL(searchOneProject, searchSince, kinds, searchIndexSetOf(t, searchBM25CountIndex),
		searchBM25Narrow, searchBM25RescoreDepth, searchBM25ConditionCutoff, limit)

	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", read, searchBM25Narrow, parameters)
	for _, kind := range kinds.ranked() {
		requireOrderedBody(t, "the read at a candidate limit of 10", plan, kind)
		if run := bm25ConditionRuns(t, plan)[kind]; run.tidRuns != 0 {
			t.Errorf("the read at a candidate limit of 10 read %s's condition-first rows %v times, want none", kind, run.tidRuns)
		}
	}
	if got := bm25ConditionCandidatesRead(t, plan); got != limit+1 {
		t.Errorf("the read at a candidate limit of 10 read %v candidates, want one past the limit, %d", got, limit+1)
	}
	got := bm25ReadAnswerOf(t, ctx, w.database, read, searchBM25Narrow, parameters)
	want := bm25ReadAnswerOf(t, ctx, w.database, before, searchBM25Narrow, parameters)
	if !slices.Equal(got.lists, want.lists) || !slices.Equal(got.kinds, want.kinds) || !slices.Equal(got.ids, want.ids) {
		t.Errorf("the read at a candidate limit of 10 answers %v %v %v, want the read without condition-first rows' %v %v %v",
			got.lists, got.kinds, got.ids, want.lists, want.kinds, want.ids)
	}

	control := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
	explaintest.RequireControlFails(t, "the read at searchBM25ConditionCandidateLimit", "the control",
		"a read that scanned the kinds' indexes in score order from one that answered their condition-first rows",
		control, func(tb testing.TB) { requireOrderedBody(tb, "the control", control, "comment") })
}

// bm25ConditionCandidatesRead is how many rows the CTE condition_candidates of an analyzed plan of a
// bm25 read handed back (searchBM25ConditionCandidates), 0 where it holds none.
func bm25ConditionCandidatesRead(tb testing.TB, plan json.RawMessage) float64 {
	tb.Helper()
	nodes := explaintest.Nodes(tb, plan)
	for _, node := range nodes {
		if node.SubplanName == "CTE "+searchBM25ConditionCandidatesName {
			return node.Rows * node.Loops
		}
	}
	return 0
}
