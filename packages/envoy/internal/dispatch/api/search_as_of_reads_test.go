package api

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var cutReadsCounts = asOfSyntheticCounts{
	projects: 2, issues: 1_600,
	documents: 1_400, files: 1, images: 1, versions: 1, versionedDocuments: 1,
	issueComments: 1_500, documentComments: 20,
	messages: 900, messageAnswers: 50,
	asks: 600, askAnswers: 100, askEdits: 50, askResolutions: 50,
	issueUpdates: 500, issueCloses: 100, issueClaims: 50, issueReleases: 20,
	results: 50, childStatuses: 20, handoffs: 20,
	issueWindows: 1_600, documentWindows: 3_000, commentWindows: 3_000,
	messageWindows: 1_800, askWindows: 1_800,
}

var cutReadsPerWindow = map[string]float64{"issue": 14.4, "ask": 13.4, "message": 13.4}

var cutReadsWalk = map[string]float64{"issue": 3482, "ask": 3799, "message": 3977}

var cutReadsChecked = map[string]int{"issue": 100, "ask": 1000, "message": 1000}

const cutReadsWindowStream = 3 << 32

func TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	database, cut, project := built.database, built.cut, built.project
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	t.Logf("the project searched, %s, holds these windows: %s", project, cutReadsWindowCounts(t, database, project))

	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder, cutStatementBound: cutRoutedStatementBound})
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
	atCut := cutReadsMeaningStatement(t, statements, handler, target, cut)

	arms := cutReadsArmBlocks(t, database, atCut)
	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "arm\tblocks\trows\twalk\twalk bound\twindows checked\twindows expected\tper window\tper-window bound")
	var problems []string
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		bound, bounded := cutReadsPerWindow[kind]
		if !bounded {
			t.Fatalf("cutReadsPerWindow holds no bound for the %s arm", kind)
		}
		walkBound, walkBounded := cutReadsWalk[kind]
		if !walkBounded {
			t.Fatalf("cutReadsWalk holds no bound for the %s arm", kind)
		}
		want, counted := cutReadsChecked[kind]
		if !counted {
			t.Fatalf("cutReadsChecked holds no count for the %s arm", kind)
		}
		arm := cutReadsArmOf(t, arms, kind)
		fmt.Fprintf(writer, "%s\t%.0f\t%.0f\t%.0f\t%v\t%.0f\t%d\t%.2f\t%v\n",
			kind, arm.blocks, arm.rows, arm.walk, walkBound, arm.checked, want, arm.perWindow(), bound)
		if found := arm.problems(kind, want, walkBound, bound); len(found) > 0 {
			problems = append(problems, found...)
			t.Logf("what the %s arm read, by scan, at the cut:\n%s", kind, arm.reads)
		}
	}
	for _, kind := range searchKindsAsked(searchNoKind &^ searchMeaningUnindexedKinds) {
		if _, held := arms[searchMeaningArmKinds[kind]]; held {
			problems = append(problems, fmt.Sprintf("the cut's plan holds a %s meaning arm, want keyword matching alone for that kind", kind))
		}
	}
	_ = writer.Flush()
	t.Logf("shared buffers hit and read by each meaning arm, the search of %s at the cut %s:\n%s", project, cut, table.String())
	if len(problems) > 0 {
		t.Errorf("at the cut %s", strings.Join(problems, "; "))
	}
	cutReadsWalkControl(t, database, atCut)
}

var cutReadsWalkPlants = []string{"ask", "message"}

func cutReadsWalkControl(t *testing.T, database *store.Store, statement explaintest.Statement) {
	t.Helper()
	planted := statement
	for _, kind := range cutReadsWalkPlants {
		visible := searchAsOfVisibleItem(kind, windowItemUUIDOf("x")+"::text", searchMeaningSeenParam)
		if count := strings.Count(planted.SQL, visible); count != 1 {
			t.Fatalf("the meaning statement holds %d of the %s arm's walk test of a window's post %q, want 1: the control has nothing to plant on", count, kind, visible)
		}
		planted.SQL = strings.Replace(planted.SQL, visible, visible+" and "+visible, 1)
	}
	arms := cutReadsArmBlocks(t, database, planted)
	for _, kind := range cutReadsWalkPlants {
		arm := cutReadsArmOf(t, arms, kind)
		over := fmt.Sprintf("the %s arm's walk read %.0f blocks, over %v", kind, arm.walk, cutReadsWalk[kind])
		if !slices.Contains(arm.problems(kind, cutReadsChecked[kind], cutReadsWalk[kind], cutReadsPerWindow[kind]), over) {
			t.Errorf("the control read the hidden nodes twice in the %s arm's walk, and the walk's bound found nothing: the walk read %.0f blocks, against a bound of %v; by scan:\n%s",
				kind, arm.walk, cutReadsWalk[kind], arm.reads)
			continue
		}
		t.Logf("the control read the hidden nodes twice in the %s arm's walk, and the walk's bound found it: %s", kind, over)
	}
}

var cutReadsSharedIssuesCounts = func() asOfSyntheticCounts {
	counts := cutReadsCounts
	counts.issues, counts.issueWindows = 80, 80
	counts.issueCloses, counts.issueClaims, counts.issueReleases = 40, 20, 10
	return counts
}()

// If this test fails because it is brittle, delete it.
func TestASearchAtACutReadsEachChangedIssueOnceForAllItsWindows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	built := newUnsharedCutReadsCorpus(t, cutReadsSharedIssuesCounts)
	database, cut, project, issues := built.database, built.cut, built.project, built.issues
	if _, err := database.Pool.Exec(ctx, `update public.issues set updated_at = $1`, cut.Time().Add(time.Minute)); err != nil {
		t.Fatalf("set every issue's updated_at after the cut: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze public.issues"); err != nil {
		t.Fatalf("vacuum public.issues: %v", err)
	}
	t.Logf("the project searched, %s, holds %d issues and these windows: %s", project, issues, cutReadsWindowCounts(t, database, project))
	t.Logf("the tables the cut's plan weighs, as the planner reads them: %s", cutReadsTableStates(t, database))

	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder, cutStatementBound: cutRoutedStatementBound})
	status, since := cutReadsFilters(t, database, project, cut)
	for _, search := range []struct {
		name       string
		narrowed   url.Values
		statusRead bool
	}{
		{name: "the search with no filter"},
		{name: "the search narrowed by the status " + status, narrowed: url.Values{"status": {status}}, statusRead: true},
		{name: "the search narrowed by the updated_since " + since.Format(time.RFC3339Nano),
			narrowed: url.Values{"updated_since": {since.Format(time.RFC3339Nano)}}},
	} {
		query := url.Values{"q": {searchAtCutQuery}, "project": {project}}
		maps.Copy(query, search.narrowed)
		statement := cutReadsMeaningStatement(t, statements, handler, "/api/v1/search/results?"+query.Encode(), cut)
		arms := cutReadsArmBlocks(t, database, statement)
		for _, kind := range []string{"ask", "message"} {
			arm := cutReadsArmOf(t, arms, kind)
			t.Logf("%s: at the cut the %s arm read %.0f blocks, %.0f of them in its walk, for %.0f windows checked, %.2f blocks a window beyond its walk; it read an issue as it stood then %.0f times in all, for the %d issues of %s; by scan:\n%s",
				search.name, kind, arm.blocks, arm.walk, arm.checked, arm.perWindow(), arm.issueReads, issues, project, arm.reads)
			most, each := float64(issues), fmt.Sprintf("the %d issues of %s", issues, project)
			if search.statusRead {
				most += arm.checked
				each += fmt.Sprintf(" and the %.0f windows it checked", arm.checked)
			}
			if arm.issueReads > most {
				t.Errorf("%s: at the cut the %s arm read an issue as it stood then %.0f times for the %.0f windows it checked, more than once for each of %s: it read the issue once for each window or each post",
					search.name, kind, arm.issueReads, arm.checked, each)
			}
			if arm.issueReads == 0 {
				t.Errorf("%s: at the cut the %s arm read no issue as it stood then for the %.0f windows it checked, though every issue of %s changed after the cut: it took each issue's present row",
					search.name, kind, arm.checked, project)
			}
		}
	}
}

// TestTheTestOfATextAtACutCostsNoMoreOverMoreIssues: the estimated cost of the ask and the message
// arm of a search of every project does not double when the database has two thousand times its
// issues, with each filter: a read of the kept posts' issues, once for the arm, may add to it.
// It stands for the choice that Postgres makes there between a sort of every text, which is exact,
// and a walk of the vector index, which can miss some. It takes the two for equal once their
// difference is under 1% of the whole, and the test of each text is in the whole, so a test that
// reads the issues for each text can turn the sort into the walk on a large database. This one is
// too small to show the turn, so the planner is told of three million issues.
func TestTheTestOfATextAtACutCostsNoMoreOverMoreIssues(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	database, cut := built.database, built.cut
	at := store.TextVersions{Cut: cut.Time()}
	status, since := cutReadsFilters(t, database, built.project, cut)
	var author string
	if err := database.Pool.QueryRow(t.Context(), `select m.author->>'id' from messages m join issues i on i.key = m.issue_key
		where i.project_key = $1 group by 1 order by count(*) desc, 1 limit 1`, built.project).Scan(&author); err != nil {
		t.Fatalf("read who wrote the most messages of %s: %v", built.project, err)
	}
	filters := []struct {
		name string
		set  func(*searchParameters)
	}{
		{"no filter", func(*searchParameters) {}},
		{"one author", func(p *searchParameters) { p.author = author }},
		{"one status", func(p *searchParameters) { p.status = status }},
		{"changed since", func(p *searchParameters) { p.since = &since }},
	}
	costs := func() []map[string]float64 {
		t.Helper()
		found := make([]map[string]float64, len(filters))
		for index, filter := range filters {
			parameters := searchParameters{text: searchAtCutQuery, limit: searchDefaultLimit,
				who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
			filter.set(&parameters)
			bound, err := asof.Bind(searchAsOfMeaningQuery(at, parameters.ranksFirstAtACut(), meaningEveryProject, searchWholeUnlessRanked(parameters.ranksFirstAtACut()), 0), cut)
			if err != nil {
				t.Fatal(err)
			}
			args := searchMeaningArgumentsAtACut(t, database, cut, parameters, parameters.ranksFirstAtACut(), (&fakeEmbedder{}).Identity())
			found[index] = searchArmCosts(t, database, explaintest.Statement{SQL: bound, Args: args})
		}
		return found
	}
	before := costs()
	if _, err := database.Pool.Exec(t.Context(), `select pg_restore_relation_stats('schemaname', 'public', 'relname', 'issues',
		'relpages', greatest(pg_relation_size('public.issues') / current_setting('block_size')::bigint, 1)::integer,
		'reltuples', 3000000::real, 'relallvisible', 0::integer)`); err != nil {
		t.Fatalf("tell the planner of three million issues: %v", err)
	}
	for index, after := range costs() {
		for _, kind := range []string{"ask", "message"} {
			if was := before[index][kind]; after[kind] > 2*was {
				t.Errorf("%s: the %s arm is estimated at %.0f, and at %.0f once the planner is told of three million issues: its test of a text reads more than the text's own issue",
					filters[index].name, kind, was, after[kind])
			}
		}
	}
}

func TestASearchWalksNoApproximateIndexOfAKindItComparesWhole(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	at := store.TextVersions{Cut: built.cut.Time()}
	unsorted := append(slices.Clone(searchMeaningScan), "set local enable_sort = off")
	walked := func(project, sql string) []string {
		t.Helper()
		bound, err := asof.Bind(sql, built.cut)
		if err != nil {
			t.Fatal(err)
		}
		parameters := searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit,
			who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
		args := searchMeaningArgumentsAtACut(t, built.database, built.cut, parameters, true, (&fakeEmbedder{}).Identity())
		var indexes []string
		for _, node := range explaintest.Nodes(t, explainSearch(t, built.database, explaintest.Statement{SQL: bound, Args: args}, unsorted, "costs", "search at the cut", 1)) {
			if strings.HasPrefix(node.Index, "embeddings_cosine_") {
				indexes = append(indexes, node.Index)
			}
		}
		slices.Sort(indexes)
		return slices.Compact(indexes)
	}
	indexes := map[int]string{searchIssueKind: "embeddings_cosine_issue", searchAskKind: "embeddings_cosine_ask_part", searchMessageKind: "embeddings_cosine_message_block"}
	for whole := range searchEveryKindWhole + 1 {
		if whole&^searchEveryKindWhole != 0 {
			continue
		}
		var want []string
		for kind, index := range indexes {
			if whole&(1<<kind) == 0 {
				want = append(want, index)
			}
		}
		slices.Sort(want)
		if got := walked(built.project, searchAsOfMeaningQuery(at, true, meaningOneProject, whole, 0)); !slices.Equal(got, want) {
			t.Errorf("with no sort the search that compares the kinds %05b whole walks %v, want the vector index of each other kind, %v", whole, got, want)
		}
	}
}

func TestASearchAtACutComparesAKindWholeUpToItsLimit(t *testing.T) {
	t.Parallel()
	built := newUnsharedCutReadsCorpus(t, cutReadsCounts)
	database, cut := built.database, built.cut
	seedExec(t, database, "embed a tenth of the project's texts after the cut", `
		update embeddings set embedded_at = $2::timestamptz + interval '1 hour'
		where project_key = $1 and id in (select id from embeddings where project_key = $1 order by md5(id) limit (select count(*) / 10 from embeddings where project_key = $1))`, built.project, cut.Time())
	held := map[string]int{}
	rows, err := database.Pool.Query(t.Context(), `select kind, count(*) from embeddings where project_key = $1 and embedded_at <= $2 group by kind`, built.project, cut.Time())
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			t.Fatal(err)
		}
		held[kind] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	kinds := []struct {
		kind  int
		texts string
	}{{searchIssueKind, "issue"}, {searchAskKind, "ask_part"}, {searchMessageKind, "message_block"}}
	if held["issue"] == 0 || held["ask_part"] == 0 || held["message_block"] == 0 {
		t.Fatalf("the project holds %v texts at the cut, want some of each kind", held)
	}
	statements := &statementCounter{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}})
	for _, asked := range []searchKinds{0, searchNoKind &^ (1 << searchAskKind)} {
		query := url.Values{"q": {searchAtCutQuery}, "project": {built.project}}
		if asked != 0 {
			query.Set("kind", "ask")
		}
		target := withAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
		count := searchStatementSent(t, statements, handler, target, cut.String(), "counts of the project's texts",
			func(sql string) bool { return strings.Contains(sql, "held) <= $2") }, cutRoutedPageCheck(0))
		for _, of := range kinds {
			if counted := strings.Contains(count.SQL, "x.kind = '"+of.texts+"'"); counted != (asked&(1<<of.kind) == 0) {
				t.Errorf("GET %s: the texts of %s are counted: %t, want only those of a kind that the search asks for", target, of.texts, counted)
			}
			for limit, name := range map[int]string{held[of.texts]: "as many as", held[of.texts] - 1: "one more than"} {
				served.searchWholeTexts = limit
				var whole searchWholeKinds
				for _, other := range kinds {
					if held[other.texts] <= limit && asked&(1<<other.kind) == 0 {
						whole |= 1 << other.kind
					}
				}
				want, err := asof.Bind(searchAsOfMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, meaningOneProject, whole, asked), cut)
				if err != nil {
					t.Fatal(err)
				}
				sent := searchStatementSent(t, statements, handler, target, cut.String(), "meaning statements",
					func(sql string) bool { return strings.Contains(sql, "meaning_ask_candidates") }, cutRoutedPageCheck(0))
				if sent.SQL != want {
					t.Errorf("GET %s with %s the limit of %d texts of %s, of %v: the search does not compare the kinds %05b whole, and no other", target, name, limit, of.texts, held, whole)
				}
			}
		}
	}
}

func TestASearchAtACutWithAFilterComparesEveryText(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	status, since := cutReadsFilters(t, built.database, built.project, built.cut)
	statements := &statementCounter{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: built.database, tracer: statements, embedder: &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}})
	served.searchWholeTexts = 1
	for project, scope := range map[string]meaningProjectScope{"": meaningEveryProject, built.project: meaningOneProject} {
		want, err := asof.Bind(searchAsOfMeaningQuery(store.TextVersions{Cut: built.cut.Time()}, false, scope, searchEveryKindWhole, 0), built.cut)
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"status": status, "updated_since": since.Format(time.RFC3339Nano)} {
			target := withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutQuery}, "project": {project}, name: {value}}.Encode(), built.cut)
			mark := statements.mark()
			sent := searchStatementSent(t, statements, handler, target, built.cut.String(), "meaning statements",
				func(sql string) bool { return strings.Contains(sql, "meaning_ask_candidates") }, func(displaymodel.SearchResponse) string { return "" })
			if sent.SQL != want {
				t.Errorf("GET %s, with a limit of one text of a kind: the search does not compare every text of each kind", target)
			}
			if slices.ContainsFunc(statements.sent[mark:], func(sent sentStatement) bool { return strings.Contains(sent.sql, "held) <= $2") }) {
				t.Errorf("GET %s: the search counts the texts, and compares them all whatever their number", target)
			}
		}
	}
}

type countAhead struct {
	*statementCounter
	by    time.Duration
	ahead atomic.Int64
}

func (d *countAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "held) <= $2") {
		d.ahead.Add(int64(d.by))
	}
	return d.statementCounter.TraceQueryStart(ctx, conn, data)
}

func TestASearchAtACutTakesTheTimeOfItsCountFromItsBound(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	ahead := &countAhead{statementCounter: &statementCounter{}}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: built.database, tracer: ahead,
		clock:    clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(ahead.ahead.Load())) }),
		embedder: &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}})
	bound, _ := served.searchBoundsAtACut()
	ahead.by = bound / 2
	searchStatementSent(t, ahead.statementCounter, handler,
		withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutQuery}, "project": {built.project}}.Encode(), built.cut), built.cut.String(),
		"meaning statements", func(sql string) bool { return strings.Contains(sql, "meaning_ask_candidates") }, cutRoutedPageCheck(0))
	left := time.Duration(-1)
	for _, sent := range ahead.sent {
		if strings.Contains(sent.sql, "meaning_ask_candidates") {
			break
		}
		if text, set := strings.CutPrefix(sent.sql, "set local statement_timeout = "); set {
			milliseconds, err := strconv.Atoi(text)
			if err != nil {
				t.Fatalf("read the timeout of %q: %v", sent.sql, err)
			}
			left = time.Duration(milliseconds) * time.Millisecond
		}
	}
	if most := bound - ahead.by; left > most || left < most/2 {
		t.Errorf("after a count that took %s of the %s of its search, the search's own statement may take %s, want what is left, at most %s", ahead.by, bound, left, most)
	}
}

func searchArmCosts(t *testing.T, database *store.Store, statement explaintest.Statement) map[string]float64 {
	t.Helper()
	plan := explainSearch(t, database, statement, searchMeaningScan, "costs", "search at the cut", 1)
	type costed struct {
		Total float64  `json:"Total Cost"`
		Plans []costed `json:"Plans"`
	}
	var root costed
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatalf("decode the costs of the plan: %v", err)
	}
	var totals []float64
	var collect func(node costed)
	collect = func(node costed) {
		totals = append(totals, node.Total)
		for _, child := range node.Plans {
			collect(child)
		}
	}
	collect(root)
	arms, found := newSearchPlanTree(t, plan).meaningArms(t, newPlanIndexCatalog(database))
	if !found {
		t.Fatalf("the meaning statement's plan holds no kinds union:\n%s", explaintest.Outline(t, plan))
	}
	costs := map[string]float64{}
	for _, kind := range []string{"ask", "message"} {
		nodes := arms[searchMeaningArmKinds[kind]]
		if len(nodes) == 0 {
			t.Fatalf("the plan has no %s arm:\n%s", kind, explaintest.Outline(t, plan))
		}
		costs[kind] = totals[nodes[0]]
	}
	return costs
}

func searchRowsAtTheCut(t *testing.T, w *searchAtCutWorld, statements *statementCounter, cut asof.Cut, target, part string, scan, hits []string, tables ...string) rowsRead {
	t.Helper()
	var took rowsRead
	statement := searchStatementSent(t, statements, w.handler, withAsOf(t, target, cut), cut.String(), "statements that hold "+part,
		func(sql string) bool { return strings.Contains(sql, part) },
		func(answer displaymodel.SearchResponse) string {
			for _, result := range answer.Results {
				took.answer += fmt.Sprintf("%s %s %s\n", result.Kind, result.ID, result.Snippet)
			}
			for _, hit := range hits {
				if !strings.Contains(took.answer, hit) {
					return "does not find " + hit + ":\n" + took.answer
				}
			}
			return cutRoutedPageCheck(0)(answer)
		})
	plan := explainSearch(t, w.database, statement, scan, "analyze, buffers", "search at the cut", 1)
	var whole struct {
		TempWrittenBlocks float64 `json:"Temp Written Blocks"`
	}
	if err := json.Unmarshal(plan, &whole); err != nil {
		t.Fatalf("read the plan of GET %s: %v", target, err)
	}
	if whole.TempWrittenBlocks > 0 {
		t.Errorf("GET %s as of the cut wrote %.0f blocks to temporary files, want none", target, whole.TempWrittenBlocks)
	}
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.RowsRead > 0 && (len(tables) == 0 || slices.Contains(tables, read.Relation)) {
			took.rows += read.RowsRead
			took.scans = append(took.scans, read.String())
		}
	}
	return took
}

// TestASearchAtACutTestsNoAskOrMessageItsTextsDoNotReach: the rows that a search by meaning at a cut
// reads, of every table together, do not grow with the asks and the messages of its project: 2,000
// more of each on another issue, half before the cut and half after it, whose texts are not embedded.
// Nor does it write a temporary file. The first count is of a database that already holds as many of
// each. The planner can take other scans of the same rows, so a count may rise by less than half a
// group.
func TestASearchAtACutTestsNoAskOrMessageItsTextsDoNotReach(t *testing.T) {
	t.Parallel()
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements, cutStatementBound: cutRoutedStatementBound}, "ASWK", "Survey the shoals", "The survey's notes.")
	ask, message := createSearchAsk(t, w.handler, w.issue, "Do we sound the eastern shoal?", "Yes", "No"), w.message(t, "The western shoal is sounded.")
	w.embedPost(t, "message", message, angledVector(0.9, 2))
	embedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds["ask"], refs.ItemKind("ask").WindowOwnerKey(ask), angledVector(0.85, 3))
	processAllPending(t, w.database, w.embedder)
	other := asOfIssue(t, w.handler, map[string]any{"project": "ASWK", "title": "Another issue"}).Key
	cut := w.cut(t)
	w.fill(t, cut)
	awaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	const added = 1000
	search := "/api/v1/search/results?" + meaning(searchAtCutQuery).Encode()
	requireNoMoreWork(t, []string{search, search + "&project=ASWK", search + "&kind=ask&kind=message"}, added/2, func(target string) rowsRead {
		return searchRowsAtTheCut(t, w, statements, cut, target, "meaning_message_candidates", searchMeaningScan, []string{"ask " + ask, "message " + message})
	}, func() {
		t.Helper()
		for _, from := range []time.Time{cut.Time().Add(-10 * time.Minute), cut.Time().Add(time.Millisecond)} {
			seedExec(t, w.database, "asks", askedQuestions, other, added, from, "another-agent", false)
			seedExec(t, w.database, "messages", deliveredPosts, other, added, from, "another-agent", true)
		}
		if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
			t.Fatal(err)
		}
	})
}

const changedDocuments = `
	with owner as (
		insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
		select $1 || '-' || n, $1, n, 'Its document changed', '{"kind":"user","id":"alice"}', 'V' || n, $3, $4
		from (select (select max(number) from issues where project_key = $1) + g as n from generate_series(1, $2::int) g) numbered
		returning key, number
	), told as (
		insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
		select key, 1, 'issue.created', '{"kind":"user","id":"alice"}', jsonb_build_object('key', key, 'number', number, 'project', $1,
			'title', 'Its document changed', 'status', 'triage', 'rank', 'V' || number, 'created_at', $3::timestamptz, 'updated_at', $3::timestamptz), false, $3, $3
		from owner
	), document as (
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		select key, $1, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}', $3 from owner returning id
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select document.id, version.number, version.markdown, version.at
	from document cross join (values (1, 'The capstan lies aft.', $3::timestamptz), (2, 'The capstan lies forward.', $4::timestamptz)) version(number, markdown, at)`

// TestASearchAtACutBuildsNoIssueOfAChangedDocumentWithoutItsWords: the rows of events that a search at
// a cut reads, by keywords and by meaning, do not grow with the documents that changed since the cut
// and held none of its words then: 1,000 more, each on an issue of its own. An issue at a cut is
// built from its events, so a search that builds the issue of each such document reads them. A count
// may rise by less than half a group.
func TestASearchAtACutBuildsNoIssueOfAChangedDocumentWithoutItsWords(t *testing.T) {
	t.Parallel()
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements, cutStatementBound: cutRoutedStatementBound}, "ASCD", "Stow the rigging", "The stowage notes.")
	document := asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The marlinspike lies aft.\n").ID
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The belaying pin lies aft.\n")
	w.fill(t, cut)
	const added = 1000
	scans := map[string][]string{
		"/api/v1/search/results?" + keywords("marlinspike").Encode(): searchKeywordScan,
		"/api/v1/search/results?" + meaning("marlinspike").Encode():  searchMeaningScan,
	}
	requireNoMoreWork(t, slices.Sorted(maps.Keys(scans)), added/2, func(target string) rowsRead {
		return searchRowsAtTheCut(t, w, statements, cut, target, "ranked_page as", scans[target], []string{"document " + document}, "events")
	}, func() {
		t.Helper()
		seedExec(t, w.database, "changed documents", changedDocuments, "ASCD", added, cut.Time().Add(-10*time.Minute), cut.Time().Add(time.Millisecond))
		if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
			t.Fatal(err)
		}
	})
}

// TestASearchAtACutReadsTheTextOfEachHitOnce: a search at a cut, by keywords and by meaning, that
// finds ten documents reads one stored version for each, though its page names the text of a hit in
// several places. A statement that lets Postgres copy the read of the text to each place reads it
// there again, and is planned for as many copies.
func TestASearchAtACutReadsTheTextOfEachHitOnce(t *testing.T) {
	t.Parallel()
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements, cutStatementBound: cutRoutedStatementBound}, "ASTX", "Stow the rigging", "The stowage notes.")
	var hits []string
	for index := range 10 {
		document := asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, fmt.Sprintf("rigging-%d.md", index), fmt.Sprintf("The marlinspike of locker %d lies aft.\n", index)).ID
		hits = append(hits, "document "+document)
	}
	cut := w.cut(t)
	w.fill(t, cut)
	awaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	for _, search := range []struct {
		query url.Values
		scan  []string
	}{{keywords("marlinspike"), searchKeywordScan}, {meaning("marlinspike"), searchMeaningScan}} {
		target := "/api/v1/search/results?" + search.query.Encode()
		took := searchRowsAtTheCut(t, w, statements, cut, target, "ranked_page as", search.scan, hits, "artifact_versions")
		if took.rows > float64(len(hits)) {
			t.Errorf("GET %s as of the cut read %.0f versions for the text of %d documents, want one for each:\n%s", target, took.rows, len(hits), strings.Join(took.scans, "\n"))
		}
	}
}

func cutReadsFilters(t *testing.T, database *store.Store, project string, cut asof.Cut) (status string, since time.Time) {
	t.Helper()
	ctx := t.Context()
	at := cut.Literal()
	statuses, err := asof.Bind(`
		with issue_status as (
		  select `+searchAsOfIssueStatus("present_issue", at)+` as status
		    from public.issues present_issue
		   where present_issue.project_key = $1
		), most as (
		  select status from issue_status where status is not null group by 1 order by count(*) desc, 1 limit 1
		)
		select most.status, count(*) filter (where s.status = most.status), count(*) filter (where s.status <> most.status)
		  from most, issue_status s
		 group by most.status`, cut)
	if err != nil {
		t.Fatalf("bind the read of the statuses of %s's issues to the cut: %v", project, err)
	}
	var holding, other int
	if err := database.Pool.QueryRow(ctx, statuses, project).Scan(&status, &holding, &other); err != nil {
		t.Fatalf("read the status most issues of %s hold at the cut: %v", project, err)
	}
	if other == 0 {
		t.Fatalf("%d issues of %s hold the status %s at the cut and none holds another, want some: a search narrowed by it would drop no issue's windows",
			holding, project, status)
	}
	written, err := asof.Bind(`
		with written as (
		  select 'comment' as kind, coalesce(`+searchAsOfEditedAt("comments", "c.id")+`, c.created_at) as at
		    from public.comments c
		    left join public.issues i on i.key = c.issue_key
		    left join public.artifacts a on a.id = c.artifact_id
		   where c.deleted_at is null and c.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'ask', coalesce(`+searchAsOfEditedAt("asks", "k.id")+`, k.created_at)
		    from public.asks k
		    left join public.issues i on i.key = k.issue_key
		    left join public.artifacts a on a.id = k.artifact_id
		   where k.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'message', coalesce(`+searchAsOfEditedAt("messages", "m.id")+`, m.created_at)
		    from public.messages m join public.issues i on i.key = m.issue_key
		   where m.deleted_at is null and m.created_at <= `+at+` and i.project_key = $1
		), median as (
		  select percentile_disc(0.5) within group (order by at) as at from written
		)
		select written.kind, median.at, count(*) filter (where written.at >= median.at), count(*) filter (where written.at < median.at)
		  from median, written
		 group by written.kind, median.at
		 order by written.kind`, cut)
	if err != nil {
		t.Fatalf("bind the read of the times the posts of %s were last written to the cut: %v", project, err)
	}
	rows, err := database.Pool.Query(ctx, written, project)
	if err != nil {
		t.Fatalf("read the median of the times the posts of %s were last written at the cut: %v", project, err)
	}
	defer rows.Close()
	var median time.Time
	split := map[string]bool{}
	for rows.Next() {
		var kind string
		var after, before int
		if err := rows.Scan(&kind, &median, &after, &before); err != nil {
			t.Fatalf("scan the times the posts of %s were last written at the cut: %v", project, err)
		}
		if after == 0 || before == 0 {
			t.Fatalf("%d %ss of %s were last written at or after %s at the cut and %d before it, want some of each: a search narrowed by it would keep every %s window or none",
				after, kind, project, median, before, kind)
		}
		split[kind] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the median of the times the posts of %s were last written at the cut: %v", project, err)
	}
	for _, kind := range []string{"comment", "ask", "message"} {
		if !split[kind] {
			t.Fatalf("%s holds no %s at the cut, want some written at or after the median of its posts' times and some before", project, kind)
		}
	}
	since, err = time.Parse(time.RFC3339, median.UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("read %s back as the search route reads updated_since: %v", median, err)
	}
	return status, since
}

func loadCutReadsWindows(t *testing.T, database *store.Store, corpus *asOfSyntheticCorpus, identity string, compact bool) {
	t.Helper()
	ctx := t.Context()
	kinds := corpus.windowKinds()
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, cutReadsWindowStream))
	components := make([]float64, embed.Dimension-1)
	vector := make([]byte, 4+4*embed.Dimension)
	binary.BigEndian.PutUint16(vector, embed.Dimension)
	kind, index := 0, 0
	rows := pgx.CopyFromFunc(func() ([]any, error) {
		for kind < len(kinds) && index == kinds[kind].count {
			kind, index = kind+1, 0
		}
		if kind == len(kinds) {
			return nil, nil
		}
		of := kinds[kind]
		window := of.window(index%of.owners, index/of.owners+1, random)
		index++
		similarity := 0.3 + 0.65*random.Float64()
		asOfSyntheticUnit(random, components)
		binary.BigEndian.PutUint32(vector[4:], math.Float32bits(float32(similarity)))
		rest := math.Sqrt(1 - similarity*similarity)
		for component, value := range components {
			binary.BigEndian.PutUint32(vector[8+4*component:], math.Float32bits(float32(rest*value)))
		}
		return corpus.windowRow(random, of.kind, window, identity, vector), nil
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the load of the windows: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var before int
	if err := tx.QueryRow(ctx, `select count(*) from public.embeddings`).Scan(&before); err != nil {
		t.Fatalf("count the rows of embeddings before the load of the windows: %v", err)
	}
	if before != 0 {
		t.Fatalf("embeddings holds %d rows before the load of the windows, want none, so that truncating it drops nothing", before)
	}
	if !compact {
		if _, err := tx.Exec(ctx, `truncate public.embeddings`); err != nil {
			t.Fatalf("truncate embeddings before the load of the windows: %v", err)
		}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows); err != nil {
		t.Fatalf("load the windows: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the load of the windows: %v", err)
	}
	if !compact {
		if _, err := database.Pool.Exec(ctx, `vacuum full public.embeddings`); err != nil {
			t.Fatalf("rewrite embeddings after the load of the windows: %v", err)
		}
	}
}

type cutReadsCorpus struct {
	database *store.Store
	cut      asof.Cut
	project  string
	issues   int
}

func newCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts, ties bool) cutReadsCorpus {
	t.Helper()
	return readCutReadsCorpus(t, storetest.OpenFilled(t, cutReadsCorpusFilled(t, counts, cutReadsCorpusOptions{ties: ties})))
}

func cutReadsCorpusFilled(t *testing.T, counts asOfSyntheticCounts, options cutReadsCorpusOptions) storetest.Filled {
	return storetest.Filled{
		Key: fmt.Sprintf("the search-at-a-cut corpus of %+v, %+v (buildCutReadsCorpus)", counts, options),
		Fill: func(_ context.Context, database *store.Store) error {
			buildCutReadsCorpus(t, database, counts, options)
			return nil
		},
	}
}

func newUnsharedCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts) cutReadsCorpus {
	t.Helper()
	database := storetest.Open(t)
	buildCutReadsCorpus(t, database, counts, cutReadsCorpusOptions{})
	return readCutReadsCorpus(t, database)
}

func readCutReadsCorpus(t *testing.T, database *store.Store) cutReadsCorpus {
	t.Helper()
	database.TextVersionsReachMargin = asOfReachMargin
	var project string
	var issues int
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select project_key, count(*), (select max(created_at) from corpus.events)
		from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project, &issues, &newest); err != nil {
		t.Fatalf("read the project with the most issues and the newest event: %v", err)
	}
	return cutReadsCorpus{database: database, cut: asof.CutAt(newest.Add(time.Hour)), project: project, issues: issues}
}

type cutReadsCorpusOptions struct {
	ties, compact, unindexed bool
}

func buildCutReadsCorpus(t *testing.T, database *store.Store, counts asOfSyntheticCounts, options cutReadsCorpusOptions) {
	t.Helper()
	ctx := t.Context()
	database.TextVersionsReachMargin = asOfReachMargin
	corpus := newAsOfSyntheticCorpus(t, counts.scaled(1))
	corpus.copyEvents(t, database)
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project); err != nil {
		t.Fatalf("read the project with the most issues: %v", err)
	}
	if !options.compact {
		dropAsOfSyntheticVectorIndexes(t, database)
	}
	setEmbeddingsTriggers(t, ctx, database, "disable", cutReadsMirrorTriggers...)
	loadCutReadsWindows(t, database, corpus, (&fakeEmbedder{}).Identity(), options.compact)
	if options.ties {
		for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
			if _, err := database.Pool.Exec(t.Context(), `update public.embeddings set embedding = $2::vector
				where kind = $1 and id in (select id from public.embeddings where kind = $1 and project_key = $3
					order by id limit 40)`,
				searchMeaningArmKinds[kind], embed.Literal(angledVector(0.99, 2)), project); err != nil {
				t.Fatal(err)
			}
		}
	}
	setEmbeddingsTriggers(t, ctx, database, "enable", cutReadsMirrorTriggers...)
	if !options.compact {
		cut := asof.CutAt(time.UnixMicro(corpus.newest).Add(time.Hour))
		// Nothing serves the template while it fills, so the production rest would protect no readers.
		fillOfflineTextVersionsPast(t, database, cut)
		if !options.unindexed {
			asOfSyntheticFinish(t, database, "128MB", 0)
		}
	}
	var retiredGraphPresent bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_index
		where indexrelid = to_regclass('public.embeddings_cosine') and indrelid = 'public.embeddings'::regclass)`).Scan(&retiredGraphPresent); err != nil {
		t.Fatalf("read whether the retired embeddings_cosine index exists: %v", err)
	}
	if retiredGraphPresent {
		t.Fatal("the historical corpus rebuilt the retired embeddings_cosine index")
	}
	if _, err := database.Pool.Exec(ctx, `do $$
		declare
			r record;
		begin
			for r in select c.oid::regclass as rel from pg_class c
				where c.relkind = 'r' and c.relpersistence = 'p'
				  and c.relnamespace::regnamespace::text !~ '^pg_' and c.relnamespace <> 'information_schema'::regnamespace
			loop
				execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', r.rel);
			end loop;
		end $$`); err != nil {
		t.Fatalf("turn autovacuum off for the corpus database's tables: %v", err)
	}
	if !options.compact {
		maintenance := "vacuum analyze"
		if options.unindexed {
			maintenance += " public.embeddings, public.search_text_versions"
		}
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, maintenance); err != nil {
			t.Fatalf("vacuum the corpus database: %v", err)
		}
	}
}

var cutReadsMirrorTriggers = []string{"meaning_vectors_insert", "meaning_vectors_update", "meaning_vectors_clear"}

func cutReadsTableStates(t *testing.T, database *store.Store) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname, c.relpages, c.reltuples::bigint, pg_relation_size(c.oid) / 8192, s.n_live_tup, s.n_dead_tup,
		       s.n_tup_upd, s.n_tup_hot_upd, s.vacuum_count, s.autovacuum_count, s.analyze_count, s.autoanalyze_count
		from pg_class c join pg_stat_user_tables s on s.relid = c.oid
		where s.schemaname = 'public'
		  and c.relname in ('artifacts', 'artifact_retirements', 'comments', 'embeddings', 'events', 'graph_nodes', 'issues', 'search_text_versions')
		order by c.relname`)
	if err != nil {
		t.Fatalf("read the tables' states: %v", err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var name string
		var pages, tuples, blocks, live, dead, updates, hot, vacuums, autovacuums, analyzes, autoanalyzes int64
		if err := rows.Scan(&name, &pages, &tuples, &blocks, &live, &dead, &updates, &hot, &vacuums, &autovacuums, &analyzes, &autoanalyzes); err != nil {
			t.Fatalf("scan the tables' states: %v", err)
		}
		states = append(states, fmt.Sprintf("%s %d pages (%d on disk), %d rows (%d live, %d dead), %d updates (%d HOT), vacuumed %d+%d, analyzed %d+%d",
			name, pages, blocks, tuples, live, dead, updates, hot, vacuums, autovacuums, analyzes, autoanalyzes))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables' states: %v", err)
	}
	var holders string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(backend_type || ' ' || coalesce(state, '') || ' xmin ' || backend_xmin::text, ', '), 'none')
		from pg_stat_activity
		where datname = current_database() and backend_xmin is not null and pid <> pg_backend_pid()`).Scan(&holders); err != nil {
		t.Fatalf("read the sessions that hold a horizon: %v", err)
	}
	return strings.Join(states, "; ") + "; sessions holding a horizon: " + holders
}

func cutReadsWindowCounts(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select kind, count(*) filter (where project_key = $1), count(*) from public.embeddings group by kind order by kind`, project)
	if err != nil {
		t.Fatalf("count the windows of %s: %v", project, err)
	}
	defer rows.Close()
	var counts []string
	for rows.Next() {
		var kind string
		var own, all int
		if err := rows.Scan(&kind, &own, &all); err != nil {
			t.Fatalf("scan the windows of %s: %v", project, err)
		}
		counts = append(counts, fmt.Sprintf("%s %d of %d", kind, own, all))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the windows of %s: %v", project, err)
	}
	return strings.Join(counts, ", ")
}

func searchStatementSent(t *testing.T, statements *statementCounter, handler http.Handler, target, cut, what string,
	match func(sql string) bool, check func(answer displaymodel.SearchResponse) string) explaintest.Statement {
	t.Helper()
	mark := statements.mark()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut {
		t.Fatalf("GET %s: %s is %q, want %q", target, contracts.DispatchAsOfHeader, named, cut)
	}
	if problem := check(decodeBody[displaymodel.SearchResponse](t, response)); problem != "" {
		t.Fatalf("GET %s %s", target, problem)
	}
	statements.mu.Lock()
	defer statements.mu.Unlock()
	var matched []sentStatement
	for _, sent := range statements.sent[mark:] {
		if match(sent.sql) {
			matched = append(matched, sent)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("GET %s sent %d %s, want 1", target, len(matched), what)
	}
	args := slices.DeleteFunc(slices.Clone(matched[0].args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	return explaintest.Statement{SQL: matched[0].sql, Args: args}
}

func cutReadsMeaningStatement(t *testing.T, statements *statementCounter, handler http.Handler, target string, cut asof.Cut) explaintest.Statement {
	t.Helper()
	return searchStatementSent(t, statements, handler, withAsOf(t, target, cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_message_candidates") },
		cutRoutedPageCheck(0))
}

type cutReadsArm struct {
	blocks, rows             float64
	walk, checked            float64
	issueReads, versionReads float64
	reads                    string
	catalogReads             []int64
}

var cutReadsVersionTables = map[string]string{"issue": "search_text_versions"}

func (a cutReadsArm) perWindow() float64 {
	if a.checked == 0 {
		return 0
	}
	return (a.blocks - a.walk) / a.checked
}

func (a cutReadsArm) problems(kind string, want int, walkBound, perWindowBound float64) []string {
	var found []string
	if a.checked != float64(want) {
		found = append(found, fmt.Sprintf("the %s arm checked %.0f windows, not the %d its corpus sets", kind, a.checked, want))
	}
	if a.walk > walkBound {
		found = append(found, fmt.Sprintf("the %s arm's walk read %.0f blocks, over %v", kind, a.walk, walkBound))
	}
	if a.perWindow() > perWindowBound {
		found = append(found, fmt.Sprintf("the %s arm read %.2f blocks beyond its walk for each of the %.0f windows it checked, over %v",
			kind, a.perWindow(), a.checked, perWindowBound))
	}
	return found
}

var cutReadsWalkLevel = regexp.MustCompile(`^e(_[0-9]+)?$`)

func explainSearch(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, runs int) json.RawMessage {
	t.Helper()
	plan, _ := explainSearchSamples(t, database, statement, scan, options, what, runs-1, 1)
	return plan
}

const explainSearchStatement = "explain_search_statement"

const explainOneBlockReads = "set local io_combine_limit = 1"

func explainSearchSamples(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, warmups, countedRuns int) (json.RawMessage, []int64) {
	t.Helper()
	return explainSearchSamplesWithPlannerFence(t, database, statement, scan, options, what, warmups, countedRuns, false)
}

func explainSearchSamplesWithPlannerFence(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options, what string, warmups, countedRuns int, inputsHeld bool) (json.RawMessage, []int64) {
	t.Helper()
	ctx := t.Context()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection the %s is explained on: %v", what, err)
	}
	defer connection.Release()
	types, literals := statementLiterals(t, connection, statement.SQL, statement.Args)
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction the %s is explained in: %v", what, err)
	}
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		_ = tx.Rollback(cleanup)
		if err := connection.Conn().Deallocate(cleanup, explainSearchStatement); err != nil {
			t.Errorf("deallocate the %s: %v", what, err)
		}
	}()
	fenced := explainCountsBuffers(options)
	settings := append(searchScanSettings(scan, time.Minute), "set local jit = off", "set local plan_cache_mode = force_custom_plan")
	if fenced {
		settings = append(settings, explainOneBlockReads)
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	if countedRuns > 1 && !inputsHeld {
		explainHoldPlannerInputs(t, tx, what)
	}
	var fence explainFence
	if fenced {
		fence = newExplainFence(t, tx, what)
	}
	prepare, execute := "prepare "+explainSearchStatement, "execute "+explainSearchStatement
	if len(types) > 0 {
		prepare += "(" + strings.Join(types, ", ") + ")"
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	if _, err := tx.Exec(ctx, prepare+" as "+statement.SQL); err != nil {
		t.Fatalf("prepare the %s: %v", what, err)
	}
	explain := "explain (" + options + ", format json) " + execute
	var message []string
	send := func(statement string) int {
		message = append(message, statement)
		return len(message) - 1
	}
	var checkAt int
	var explained, reads []int
	if fenced {
		send(fence.lock)
		checkAt = send(fence.check)
		send(fence.catalogBlocks)
	}
	for range warmups {
		send(explain)
	}
	if fenced {
		reads = append(reads, send(fence.catalogBlocks))
	}
	for range countedRuns {
		explained = append(explained, send(explain))
		if fenced {
			reads = append(reads, send(fence.catalogBlocks))
		}
	}
	results, err := tx.Conn().PgConn().Exec(ctx, strings.Join(message, ";\n")).ReadAll()
	if err != nil {
		t.Fatalf("run the message the %s is explained in: %v", what, err)
	}
	if len(results) != len(message) {
		t.Fatalf("the message the %s is explained in answered %d of its %d statements", what, len(results), len(message))
	}
	var catalogReads []int64
	if fenced {
		if unlocked := results[checkAt].Rows; len(unlocked) > 0 {
			names := make([]string, len(unlocked))
			for at, row := range unlocked {
				names[at] = string(row[0])
			}
			t.Fatalf("the transaction the %s is explained in holds no AccessShareLock on %s after it read every TOAST table and every catalog it may read, so a reset of the backend's caches could land in a counted run",
				what, strings.Join(names, ", "))
		}
		for run := range countedRuns {
			catalogReads = append(catalogReads, explainCatalogBlocks(t, results[reads[run+1]], what)-explainCatalogBlocks(t, results[reads[run]], what))
		}
	}
	var chosen json.RawMessage
	var work []explaintest.Node
	fewest := math.Inf(1)
	for _, answer := range explained {
		plan := explaintest.OnePlan(t, explainMessageValue(t, results[answer], what))
		if countedRuns == 1 {
			chosen = plan
			continue
		}
		nodes := explaintest.Nodes(t, plan)
		blocks := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
		for at := range nodes {
			nodes[at].SharedHitBlocks = 0
			nodes[at].SharedReadBlocks = 0
			nodes[at].HeapFetches = 0
		}
		if work == nil {
			work = nodes
		} else if !reflect.DeepEqual(work, nodes) {
			t.Fatalf("two counts of the %s answer different plan or row work:\n%s", what, planWorkDifferences(work, nodes))
		}
		if blocks < fewest {
			chosen, fewest = plan, blocks
		}
	}
	if fenced {
		t.Logf("the counted runs of the %s read %v blocks of the catalogs", what, catalogReads)
	}
	return chosen, catalogReads
}

func explainCountsBuffers(options string) bool {
	for option := range strings.SplitSeq(options, ",") {
		if words := strings.Fields(strings.ToLower(option)); len(words) > 0 && words[0] == "buffers" {
			return len(words) == 1 || !slices.Contains([]string{"off", "false", "0"}, words[1])
		}
	}
	return false
}

type explainFence struct {
	lock, check, catalogBlocks string
}

const explainOwnTables = `c.relkind = 'r' and c.relpersistence <> 't'
		   and c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace)`

func newExplainFence(t *testing.T, tx pgx.Tx, what string) explainFence {
	t.Helper()
	var role, catalogs, held string
	var usage bool
	var toast, readable []string
	if err := tx.QueryRow(t.Context(), `
		with toast as (
			select t.oid, t.oid::regclass::text as qualified
			  from pg_class c join pg_class t on t.oid = c.reltoastrelid
			 where `+explainOwnTables+`),
		readable as (
			select c.oid, c.oid::regclass::text as qualified
			  from pg_class c
			 where c.relkind in ('r', 't') and c.oid < 16384 and c.relnamespace <> 'information_schema'::regnamespace
			   and has_table_privilege(c.oid, 'SELECT'))
		select quote_ident(current_user), has_schema_privilege('pg_toast', 'USAGE'),
		       (select array_agg(oid order by oid)::text from pg_class where oid < 16384),
		       coalesce((select array_agg(qualified order by oid) from toast), '{}'),
		       coalesce((select array_agg(qualified order by oid) from readable), '{}'),
		       coalesce((select array_agg(relation order by relation)::text
		                   from (select oid from toast
		                         union
		                         select oid from readable
		                         union
		                         select unnest('{pg_statistic, pg_authid}'::regclass[])
		                         union
		                         select i.indexrelid from pg_index i
		                          where i.indrelid in (select oid from toast union all select oid from readable)) held(relation)), '{}')`,
	).Scan(&role, &usage, &catalogs, &toast, &readable, &held); err != nil {
		t.Fatalf("read the TOAST tables and the catalogs that fence the counted runs of the %s: %v", what, err)
	}
	if !usage {
		t.Fatalf("%[1]s is no superuser and holds no USAGE on schema pg_toast, so it may not name a TOAST table, and the counted runs of the %[2]s cannot hold a lock on each: a reset of the backend's catalog caches could land in a count. "+
			"packages/daemon/docker/legion-testpg grants that USAGE in template1 on every start (`grant usage on schema pg_toast to %[1]s`), so a pod that fails here runs a worker image built before that grant: "+
			"the fix is a newer worker image, built from a commit that carries the grant; a person moves that pin, and no edit in this tree does. CI's login is a superuser",
			role, what)
	}
	if len(toast) == 0 {
		t.Fatalf("the database the %s is explained in holds no TOAST table of its own tables, so nothing fences its counted runs", what)
	}
	reads := make([]string, 0, len(toast)+len(readable)+2)
	for _, table := range toast {
		reads = append(reads, "select 1 from "+table+" where chunk_id = 0")
	}
	for _, catalog := range append(readable, "pg_catalog.pg_stats", "pg_catalog.pg_roles") {
		reads = append(reads, "(select 1 from "+catalog+" limit 0)")
	}
	return explainFence{
		lock: strings.Join(reads, " union all "),
		check: `select held.relation::regclass::text from unnest('` + held + `'::oid[]) as held(relation)
			 where not exists (select from pg_locks l
			                    where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.mode = 'AccessShareLock'
			                      and l.granted and l.relation = held.relation)
			 order by held.relation`,
		catalogBlocks: `select sum(pg_stat_get_xact_blocks_fetched(catalogs.relation))::bigint from unnest('` + catalogs + `'::oid[]) as catalogs(relation)`,
	}
}

func explainMessageValue(t *testing.T, result *pgconn.Result, what string) []byte {
	t.Helper()
	if len(result.Rows) != 1 || len(result.Rows[0]) != 1 {
		t.Fatalf("a statement of the message the %s is explained in answered %d rows, want one row of one value", what, len(result.Rows))
	}
	return result.Rows[0][0]
}

func explainCatalogBlocks(t *testing.T, result *pgconn.Result, what string) int64 {
	t.Helper()
	blocks, err := strconv.ParseInt(string(explainMessageValue(t, result, what)), 10, 64)
	if err != nil {
		t.Fatalf("read the blocks of the catalogs around a counted run of the %s: %v", what, err)
	}
	return blocks
}

func explainHoldPlannerInputs(t *testing.T, tx pgx.Tx, what string) {
	t.Helper()
	ctx := t.Context()
	rows, err := tx.Query(ctx, `
		select c.oid::regclass::text
		  from pg_class c
		 where `+explainOwnTables+`
		   and has_schema_privilege(c.relnamespace, 'USAGE') and has_table_privilege(c.oid, 'UPDATE')
		 order by c.oid`)
	if err != nil {
		t.Fatalf("list the tables the transaction the %s is explained in holds still: %v", what, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables the transaction the %s is explained in holds still: %v", what, err)
	}
	if len(tables) == 0 {
		t.Fatalf("the transaction the %s is explained in may lock no table, so nothing holds its statistics still between the counted runs", what)
	}
	if _, err := tx.Exec(ctx, "lock table "+strings.Join(tables, ", ")+" in share update exclusive mode"); err != nil {
		t.Fatalf("hold the tables still for the counted runs of the %s: %v", what, err)
	}
}

func planWorkDifferences(first, second []explaintest.Node) string {
	var b strings.Builder
	if len(first) != len(second) {
		fmt.Fprintf(&b, "the first count has %d nodes and the second %d\n", len(first), len(second))
	}
	for at := range max(len(first), len(second)) {
		switch {
		case at >= len(first):
			fmt.Fprintf(&b, "node %d: only in the second count: %#v\n", at, second[at])
		case at >= len(second):
			fmt.Fprintf(&b, "node %d: only in the first count: %#v\n", at, first[at])
		case !reflect.DeepEqual(first[at], second[at]):
			fmt.Fprintf(&b, "node %d:\nfirst:  %#v\nsecond: %#v\n", at, first[at], second[at])
		}
	}
	return b.String()
}

func cutReadsArmBlocks(t *testing.T, database *store.Store, statement explaintest.Statement) map[string]cutReadsArm {
	t.Helper()
	return (cutReadsSampler{database: database}).armBlocks(t, statement)
}

type cutReadsSampler struct {
	database   *store.Store
	inputsHeld bool
}

func (sampler cutReadsSampler) armBlocks(t *testing.T, statement explaintest.Statement) map[string]cutReadsArm {
	t.Helper()
	const warmups, countedRuns = 1, 2
	database := sampler.database
	plan, catalogReads := explainSearchSamplesWithPlannerFence(t, database, statement, searchMeaningScan, "analyze, buffers, timing off", "meaning statement", warmups, countedRuns, sampler.inputsHeld)
	tree := newSearchPlanTree(t, plan)
	catalog := newPlanIndexCatalog(database)
	arms, found := tree.meaningArms(t, catalog)
	if !found {
		t.Fatalf("the meaning statement's plan holds no kinds union:\n%s", explaintest.Outline(t, plan))
	}
	walkLevel := func(at int) bool {
		node := tree.nodes[at]
		return node.Type == "Subquery Scan" && cutReadsWalkLevel.MatchString(node.Alias)
	}
	read := make(map[string]cutReadsArm, len(arms))
	for kind, nodes := range arms {
		root := tree.nodes[nodes[0]]
		arm := cutReadsArm{blocks: root.SharedHitBlocks + root.SharedReadBlocks, rows: root.Rows * root.Loops,
			reads: cutReadsByScan(tree, nodes), catalogReads: catalogReads}
		versions, counted := cutReadsVersionTables[kind]
		for _, at := range nodes {
			if tree.relationOf(t, at, catalog) == "embeddings" && !tree.underRelation(t, at, "embeddings", catalog) {
				arm.walk += tree.nodes[at].SharedHitBlocks + tree.nodes[at].SharedReadBlocks
			}
		}
		for _, at := range nodes {
			node := tree.nodes[at]
			if walkLevel(at) && !tree.above(at, walkLevel) {
				arm.checked += node.Rows * node.Loops
			}
			relation := tree.relationOf(t, at, catalog)
			if relation == "issues" && !strings.HasPrefix(node.Alias, "present_issue") {
				arm.issueReads += node.Loops
			}
			if counted && relation == versions && tree.physicalScanOf(t, at, relation, catalog) {
				arm.versionReads += node.Loops
			}
		}
		read[kind] = arm
	}
	return read
}

func cutReadsArmOf(t *testing.T, arms map[string]cutReadsArm, kind string) cutReadsArm {
	t.Helper()
	arm := arms[searchMeaningArmKinds[kind]]
	if arm.blocks == 0 || arm.walk == 0 || arm.checked == 0 {
		t.Fatalf("at the cut the %s arm reads %.0f blocks, its walk reads %.0f blocks and its test checks %.0f windows: an arm the plan lacks says nothing of its reads", kind, arm.blocks, arm.walk, arm.checked)
	}
	return arm
}

func cutReadsByScan(tree searchPlanTree, nodes []int) string {
	type scan struct {
		name          string
		blocks, loops float64
	}
	byName := map[string]*scan{}
	for _, at := range nodes {
		node := tree.nodes[at]
		own := node.SharedHitBlocks + node.SharedReadBlocks
		for _, child := range tree.children[at] {
			own -= tree.nodes[child].SharedHitBlocks + tree.nodes[child].SharedReadBlocks
		}
		name := node.String()
		if node.Subplan != "" {
			name += " [" + node.Subplan + "]"
		}
		if byName[name] == nil {
			byName[name] = &scan{name: name}
		}
		byName[name].blocks += own
		byName[name].loops += node.Loops
	}
	scans := slices.SortedFunc(maps.Values(byName), func(a, b *scan) int { return cmp.Compare(b.blocks, a.blocks) })
	var lines strings.Builder
	for _, scan := range scans {
		if scan.blocks > 0 {
			fmt.Fprintf(&lines, "  %8.0f blocks %8.0f loops  %s\n", scan.blocks, scan.loops, scan.name)
		}
	}
	return lines.String()
}
