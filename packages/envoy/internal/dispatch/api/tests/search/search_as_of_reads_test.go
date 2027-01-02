//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

var cutReadsFewerCounts = asOfSyntheticCounts{
	projects: 2, issues: 400,
	documents: 350, files: 1, images: 1, versions: 1, versionedDocuments: 1,
	issueComments: 375, documentComments: 5,
	messages: 225, messageAnswers: 13,
	asks: 300, askAnswers: 25, askEdits: 13, askResolutions: 13,
	issueUpdates: 125, issueCloses: 25, issueClaims: 13, issueReleases: 5,
	results: 13, childStatuses: 5, handoffs: 5,
	issueWindows: 400, documentWindows: 80, commentWindows: 80,
	messageWindows: 450, askWindows: 450,
}

const cutReadsWindowStream = 3 << 32

func searchPlanAtTheCut(t *testing.T, database *store.Store, statement explaintest.Statement, scan []string, options string) json.RawMessage {
	t.Helper()
	plan, _ := explainSearchSamples(t, database, statement, scan, options, "search at the cut", 0, 1)
	return plan
}

// A text of another project would change no answer, since each text's own item is tested after the
// comparison, but the comparison would read every project's vectors for a search of one.
func TestTheComparisonOfOneProjectReadsNoTextOfAnother(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsFewerCounts, cutReadsCorpusOptions{})
	for _, project := range []*string{nil, &built.project} {
		var answered, wanted, others int
		if err := built.database.Pool.QueryRow(t.Context(), `
			with compared as (
				select s.id from (values ('issue'), ('ask_part'), ('message_block')) kinds(kind),
					public.search_texts_nearest(kinds.kind, $1, $2, $3, $4::vector) s
			), held as (
				select id, project_key from public.embeddings
				where kind in ('issue', 'ask_part', 'message_block') and embedding is not null and model = $1 and embedded_at <= $2
			)
			select (select count(*) from compared), (select count(*) from held where $3::text is null or project_key = $3),
				(select count(*) from held where project_key <> $5)`,
			(&apitest.FakeEmbedder{}).Identity(), built.cut.Time(), project, embed.Literal(apitest.QueryVector()), built.project).Scan(&answered, &wanted, &others); err != nil {
			t.Fatal(err)
		}
		if answered != wanted || wanted == 0 || others == 0 {
			t.Errorf("the comparison of the texts of %s answers %d, want the %d it holds, beside %d of other projects", core.DerefForTest(project), answered, wanted, others)
		}
	}
}

// Neither condition changes an answer, since a later step drops the texts of other kinds and projects
// again. Without them the ranking reads each version of every kind that holds the words, and, while
// versions lack their ends, looks for a newer version of each text of every project.
func TestTheRankingAtACutReadsNoVersionOfAnotherKindOrProject(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsFewerCounts, cutReadsCorpusOptions{})
	at := store.TextVersions{Cut: built.cut.Time()}
	_, vocabulary := asOfSyntheticItems()
	text := strings.Join(vocabulary[:100], " OR ")
	planned := func(sql string, parameters searchkit.SearchParameters) (read, lookedUp float64, byKind []string) {
		t.Helper()
		plan := searchPlanAtTheCut(t, built.database, explaintest.Statement{SQL: sql, Args: searchkit.SearchAsOfWordsArgumentsForTest(parameters)}, []string{
			"drop index public.search_text_versions_search", "set local enable_seqscan = off", "set local enable_hashjoin = off", "set local enable_mergejoin = off",
		}, "analyze")
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation != "search_text_versions" {
				continue
			}
			switch alias, _, _ := strings.Cut(node.Alias, "_"); alias {
			case "v":
				read += node.Loops * (node.Rows + node.RowsRemovedByFilter)
				if found := node.IndexCond + node.RecheckCond; strings.Contains(found, "kind") {
					byKind = append(byKind, found)
				}
			case "l":
				lookedUp += node.Loops
			}
		}
		return read, lookedUp, byKind
	}
	for _, kind := range []int{searchkit.SearchIssueKindForTest, searchkit.SearchAskKindForTest} {
		name := searchkit.SearchIndexedKinds[kind]
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: text, Project: built.project, Limit: searchkit.SearchDefaultLimit,
			Kinds: searchkit.SearchNoKind &^ (1 << kind), Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
		var all, ofKind, withWords, ofProject float64
		if err := built.database.Pool.QueryRow(t.Context(), `
			select count(*), count(*) filter (where kind = $1), count(*) filter (where kind = $1 and holds), count(*) filter (where kind = $1 and holds and project_key = $2)
			from (select kind, project_key, search @@ websearch_to_tsquery('english', $3) as holds from search_text_versions where started_at <= $4) v`,
			name, built.project, text, built.cut.Time()).Scan(&all, &ofKind, &withWords, &ofProject); err != nil {
			t.Fatal(err)
		}
		if ofKind == all || ofProject == withWords || ofProject == 0 {
			t.Fatalf("the corpus holds %v versions, %v of kind %s, %v of those with one of the words and %v of those in the project: the counts cannot tell the conditions apart", all, ofKind, name, withWords, ofProject)
		}
		for _, versions := range []store.TextVersions{{Cut: built.cut.Time()}, {Cut: built.cut.Time(), EndsMissing: true}} {
			looks := func(texts float64) float64 {
				if versions.EndsMissing {
					return texts
				}
				return 0
			}
			sql := searchkit.SearchAsOfWordsQueryForTest(versions, parameters.Kinds)
			if read, lookedUp, _ := planned(sql, parameters); read != ofKind || lookedUp != looks(ofProject) {
				t.Errorf("a search of one project for %s, ends missing %t, reads %v versions and looks for a newer one of %v, want the %v of that kind and %v, of the %v of them with one of the words in the project",
					name, versions.EndsMissing, read, lookedUp, ofKind, looks(ofProject), ofProject)
			}
			without := strings.ReplaceAll(sql, searchkit.SearchAsOfTextsOfProject, "")
			without = strings.ReplaceAll(without, "v.stored_kind in ('"+name+"')", "not (v."+searchkit.SearchKindsExclusionForTest(parameters.Kinds)+")")
			if read, lookedUp, _ := planned(without, parameters); read != all || lookedUp != looks(withWords) {
				t.Errorf("the control without the two conditions, ends missing %t, reads %v versions for %s and looks for a newer one of %v, want all %v and %v, of the %v with one of the words",
					versions.EndsMissing, read, name, lookedUp, all, looks(withWords), withWords)
			}
		}
	}

	searched := func(left ...int) searchkit.SearchParameters {
		var kinds searchkit.SearchKinds
		for _, kind := range left {
			kinds |= 1 << kind
		}
		return *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: text, Project: built.project, Limit: searchkit.SearchDefaultLimit,
			Kinds: kinds, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	}
	for _, left := range [][]int{nil, {searchkit.SearchDocumentKindForTest}, {searchkit.SearchIssueKindForTest, searchkit.SearchAskKindForTest}} {
		parameters := searched(left...)
		if _, _, byKind := planned(searchkit.SearchAsOfWordsQueryForTest(at, parameters.Kinds), parameters); len(byKind) != 0 {
			t.Errorf("a search that reads comments and leaves out the kinds %v finds the versions by their kind, want no index condition on it, since comments are most versions: %v", left, byKind)
		}
	}
	parameters := searched(searchkit.SearchCommentKindForTest)
	if _, _, byKind := planned(searchkit.SearchAsOfWordsQueryForTest(at, parameters.Kinds), parameters); len(byKind) == 0 {
		t.Error("the control, a search that leaves out comments, finds no version by its kind: this plan could show no index condition")
	}
}

func newCutIssuesCorpus(t *testing.T) cutReadsCorpus {
	t.Helper()
	counts := cutReadsFewerCounts
	counts.issueWindows, counts.documentWindows, counts.commentWindows, counts.messageWindows, counts.askWindows = 1, 1, 1, 1, 1
	return newCutReadsCorpus(t, counts, cutReadsCorpusOptions{})
}

type cutIssueSearch struct {
	name, text, status string
	ranksFirst         bool
	legs               []string
}

func cutIssueSearches() []cutIssueSearch {
	_, vocabulary := asOfSyntheticItems()
	return []cutIssueSearch{
		{"an exclusion alone", "-absentword", "", false, []string{"c", "k"}},
		{"words with a status", strings.Join(vocabulary[:100], " OR "), model.IssueStatusTriage, false, []string{"c", "k"}},
		{"words with no filter, where each text has one rank", "absentword OR -otherabsentword", "", true, []string{"c", "k", "d"}},
	}
}

func (s cutIssueSearch) statement(t *testing.T, built cutReadsCorpus, change func(sql string) string) explaintest.Statement {
	t.Helper()
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: s.text, Status: s.status,
		Limit: contracts.SearchKindDepth * len(searchkit.SearchIndexedKinds), Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	if got := searchkit.SearchParametersRanksFirstAtACutForTest(parameters); got != s.ranksFirst {
		t.Fatalf("a search of %s ranks first %t, want %t", s.name, got, s.ranksFirst)
	}
	sql, err := asof.Bind(change(searchkit.SearchAsOfQueryForTest(store.TextVersions{Cut: built.cut.Time()}, s.ranksFirst, 0)), built.cut)
	if err != nil {
		t.Fatal(err)
	}
	return explaintest.Statement{SQL: sql, Args: searchkit.SearchQueryArgumentsForTest(t.Context(), parameters)}
}

func (s cutIssueSearch) joining(t *testing.T, legs ...string) func(sql string) string {
	t.Helper()
	return func(sql string) string {
		for _, leg := range legs {
			lookup := searchkit.SearchAsOfIssueOf(leg)
			if !strings.Contains(sql, lookup) {
				t.Fatalf("a search of %s does not look up the issue of its leg %s", s.name, leg)
			}
			sql = strings.ReplaceAll(sql, lookup, `
    left join lateral (select x.* from text_issues x where x.key = `+leg+`.issue_key) held on true
    cross join lateral (select held.project_key, held.title, held.status, held.updated_at) i`)
		}
		return sql
	}
}

func asItStands(sql string) string { return sql }

// PostgreSQL expects a few texts and a few issues whatever a search matches. Where it can join the
// two, it may so compare each text that the search keeps with each issue.
func TestASearchAtACutComparesNoTextWithEachIssue(t *testing.T) {
	t.Parallel()
	built := newCutIssuesCorpus(t)
	for _, search := range cutIssueSearches() {
		planned := func(change func(sql string) string) (texts map[string]float64, passes float64) {
			t.Helper()
			texts = map[string]float64{}
			for _, node := range explaintest.Nodes(t, searchPlanAtTheCut(t, built.database, search.statement(t, built, change),
				[]string{"set local enable_hashjoin = off", "set local enable_mergejoin = off"}, "analyze")) {
				switch node.CTE {
				case "text_posts", "document_matched":
					alias, _, _ := strings.Cut(node.Alias, "_")
					texts[alias] = max(texts[alias], node.Rows)
					passes = max(passes, node.Loops)
				case "text_issues":
					passes = max(passes, node.Loops)
				}
			}
			return texts, passes
		}
		const few = 4
		texts, passes := planned(asItStands)
		for _, leg := range search.legs {
			if texts[leg] < 25*few {
				t.Fatalf("a search of %s keeps %v texts of its leg %s, too few to tell a pass for each of them", search.name, texts[leg], leg)
			}
		}
		if passes > few {
			t.Errorf("a search of %s goes through its issues or its texts %v times, want at most %d times however many texts it keeps: %v", search.name, passes, few, texts)
		}
		for _, leg := range search.legs {
			if texts, passes := planned(search.joining(t, leg)); passes <= few {
				t.Errorf("the control, a search of %s whose leg %s joins the issues, goes through them %v times for %v texts: this plan could show no such join", search.name, leg, passes, texts[leg])
			}
		}
	}
}

// Texts of one rank stand in the order of their issues' last change, which PostgreSQL keeps to the
// microsecond.
func TestASearchAtACutGivesEachTextItsIssueAsAJoinDoes(t *testing.T) {
	t.Parallel()
	built := newCutIssuesCorpus(t)
	ctx := t.Context()
	storetest.PastTheTriggers(t, built.database, "write past the triggers",
		`
		update public.issues i set updated_at = '2001-01-01'::timestamptz + n.place * interval '1 microsecond', title = case when n.place % 3 = 0 then '' else i.title end
		from (select key, row_number() over (order by md5(key)) as place from public.issues where updated_at <= '`+built.cut.String()+`'::timestamptz) n where n.key = i.key`)
	for _, search := range cutIssueSearches() {
		read := func(change func(sql string) string) apitest.StatementAnswer {
			t.Helper()
			statement := search.statement(t, built, change)
			return apitest.ReadStatementAnswer(t, ctx, built.database, statement.SQL, statement.Args, nil)
		}
		got, want := read(asItStands), read(search.joining(t, search.legs...))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("a search of %s answers\n%s\nwant what it answers where its texts join their issues\n%s", search.name, strings.Join(got.Rows, "\n"), strings.Join(want.Rows, "\n"))
		}
		var alone, untitled int
		if err := built.database.Pool.QueryRow(ctx, `
			select count(*) filter (where c.issue_key is null), count(*) filter (where i.title = '')
			from public.comments c left join public.issues i on i.key = c.issue_key where 'comment/' || c.id = any($1)`, got.Items).Scan(&alone, &untitled); err != nil {
			t.Fatal(err)
		}
		if search.status == "" && (alone == 0 || untitled == 0) {
			t.Errorf("a search of %s finds %d comments with no issue and %d whose issue has an empty title, want some of both", search.name, alone, untitled)
		}
		rounded := read(func(sql string) string {
			const time = `(held.at_cut ->> 3)::timestamptz`
			if !strings.Contains(sql, time) {
				t.Fatalf("a search of %s takes no last change from the object", search.name)
			}
			return strings.ReplaceAll(sql, time, `date_trunc('milliseconds', `+time+`)`)
		})
		if search.status == "" && slices.Equal(rounded.Items, want.Items) {
			t.Errorf("the control, a search of %s that reads the last change to the millisecond, answers in the same order: no order here hangs on a microsecond", search.name)
		}
	}
}

func TestTextsAtOneDistanceAreComparedInTheOrderOfTheirIDs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	identity, at := (&apitest.FakeEmbedder{}).Identity(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		select 'issue', 'TIE-' || n, 'text', 'hash', 'hash', $1, case when n % 50 = 0 then $4::vector else $3::vector end, $2 from generate_series(1000, 1199) n order by md5(n::text)`,
		identity, at, embed.Literal(apitest.AngledVector(0.5, 2)), embed.Literal(apitest.QueryVector())); err != nil {
		t.Fatal(err)
	}
	read := func(sql string) (ids []string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), sql, identity, at, embed.Literal(apitest.QueryVector())).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	want := read(`select array_agg(id order by embedding <=> $3::vector, id) from embeddings where kind = 'issue' and model = $1 and embedded_at <= $2`)
	for _, comparison := range []string{`public.search_texts_nearest('issue', $1, $2, null, $3::vector)`, `public.search_texts_copied('issue', $1, $2, null, $3::vector, 200)`} {
		if got := read(`select array_agg(c.id) from ` + comparison + ` c`); len(want) != 200 || !slices.Equal(got, want) {
			t.Errorf("%s compares 200 texts at two distances in the order\n%v\nwant the nearer first and those at one distance by id\n%v", comparison, got, want)
		}
	}
}

func TestASearchAtACutWalksNoVectorIndex(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsFewerCounts, cutReadsCorpusOptions{})
	at := store.TextVersions{Cut: built.cut.Time()}
	identity := (&apitest.FakeEmbedder{}).Identity()
	walked := func(statement explaintest.Statement) []string {
		t.Helper()
		var indexes []string
		for _, node := range explaintest.Nodes(t, searchPlanAtTheCut(t, built.database, statement, append(slices.Clone(*searchkit.SearchMeaningScanForTest), "set local enable_sort = off"), "costs")) {
			if strings.HasPrefix(node.Index, "embeddings_cosine") {
				indexes = append(indexes, node.Index)
			}
		}
		return indexes
	}
	for _, project := range []string{"", built.project} {
		for _, ranksFirst := range []bool{true, false} {
			sql := searchkit.SearchAsOfMeaningQueryForTest(at, ranksFirst, 0)
			if project != "" {
				sql = searchkit.SearchAsOfMeaningScopedQueryForTest(at, ranksFirst, 0)
			}
			bound, err := asof.Bind(sql, built.cut)
			if err != nil {
				t.Fatal(err)
			}
			parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Project: project, Limit: searchkit.SearchDefaultLimit,
				Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
			args := searchMeaningArgumentsAtACut(t, built.database, built.cut, parameters, ranksFirst, identity)
			if got := walked(explaintest.Statement{SQL: bound, Args: args}); len(got) != 0 {
				t.Errorf("with no sort a search of the project %q that ranks first %t walks %v, want no vector index: the walk is approximate and can miss a text", project, ranksFirst, got)
			}
		}
	}

	var body string
	if err := built.database.Pool.QueryRow(t.Context(), `select prosrc from pg_proc where oid = 'public.search_texts_nearest(text, text, timestamptz, text, vector)'::regprocedure`).Scan(&body); err != nil {
		t.Fatalf("read the comparison's own query: %v", err)
	}
	_, query, begun := strings.Cut(body, "return query")
	query, _, ended := strings.Cut(query, ";")
	if !begun || !ended {
		t.Fatalf("search_texts_nearest answers no single query:\n%s", body)
	}
	query = strings.NewReplacer("p_kind", "$1", "p_model", "$2", "p_by", "$3::timestamptz", "p_project", "$4::text", "p_query", "$5::vector").Replace(query)
	alone := strings.ReplaceAll(query, "(x.embedding <=> $5::vector) + 0", "x.embedding <=> $5::vector")
	for kind, index := range map[string]string{"issue": "embeddings_cosine_issue", "ask_part": "embeddings_cosine_ask_part", "message_block": "embeddings_cosine_message_block"} {
		for _, project := range []*string{nil, &built.project} {
			args := []any{kind, identity, built.cut.Time(), project, embed.Literal(apitest.QueryVector())}
			if got := walked(explaintest.Statement{SQL: query, Args: args}); len(got) != 0 {
				t.Errorf("with no sort the comparison of the texts of %s walks %v, want no vector index", kind, got)
			}
			if got := walked(explaintest.Statement{SQL: alone, Args: args}); !slices.Equal(got, []string{index}) {
				t.Errorf("the control, the texts of %s ordered by the distance alone, walks %v, want %s", kind, got, index)
			}
		}
	}
}

const wordsStatement = "from text_kept w),"

type wordsAhead struct {
	*apitest.StatementCounter
	clockAhead
	by time.Duration
}

func (d *wordsAhead) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		if strings.Contains(queued.SQL, wordsStatement) {
			d.ahead.Add(int64(d.by))
		}
	}
	return d.StatementCounter.TraceBatchStart(ctx, conn, data)
}

func TestASearchAtACutTakesTheTimeOfItsWordsFromItsBound(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsFewerCounts, cutReadsCorpusOptions{})
	for _, c := range []struct {
		name, page string
		failure    error
	}{
		{name: "the query is embedded", page: "meaning_ask_candidates"},
		{name: "the embedding fails", page: "text_standing as materialized", failure: errors.New("the model service refused the query")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ahead := &wordsAhead{StatementCounter: &apitest.StatementCounter{}}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: built.database, Tracer: ahead,
				Clock:    ahead.clock(),
				Embedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutQuery: apitest.QueryVector()}, Err: c.failure}})
			bound, keywordBound := searchkit.Of(served.Server).SearchBoundsAtACut()
			ahead.by = bound / 2
			most, degraded := bound-ahead.by, ""
			if c.failure != nil {
				most, degraded = most+keywordBound, contracts.SearchDegradedEmbedderUnavailable
			}
			isPage := func(sql string) bool {
				return strings.Contains(sql, c.page) && !strings.Contains(sql, wordsStatement)
			}
			searchStatementSent(t, ahead.StatementCounter, handler,
				testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutQuery}, "project": {built.project}}.Encode(), built.cut), built.cut.String(),
				"statements of the page", isPage, func(answer displaymodel.SearchResponse) string {
					if answer.Degraded != degraded {
						return fmt.Sprintf("answered degraded %q, want %q", answer.Degraded, degraded)
					}
					return ""
				})
			ahead.Mu.Lock()
			statements := slices.Clone(ahead.Sent)
			ahead.Mu.Unlock()
			left := time.Duration(-1)
			for _, sent := range statements {
				if isPage(sent.Sql) {
					break
				}
				if milliseconds, set, err := statementTimeoutOf(sent.Sql); err != nil {
					t.Fatalf("read the timeout of %q: %v", sent.Sql, err)
				} else if set {
					left = time.Duration(milliseconds) * time.Millisecond
				}
			}
			if left > most || left < most-bound/4 {
				t.Errorf("after a ranking of the words that took %s of the %s of its search, the page's statement may take %s, want what is left, at most %s", ahead.by, bound, left, most)
			}
		})
	}
}

type searchMemory struct {
	*apitest.StatementCounter
	mu    sync.Mutex
	given []string
}

func (m *searchMemory) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var given string
	if results, err := conn.PgConn().Exec(ctx, "show work_mem").ReadAll(); err != nil {
		given = err.Error()
	} else {
		given = string(results[0].Rows[0][0])
	}
	for _, queued := range data.Batch.QueuedQueries {
		if set, found := strings.CutPrefix(queued.SQL, "set local work_mem = "); found {
			given = strings.Trim(set, "'")
		}
		for _, statement := range []struct{ name, part string }{{"the words", wordsStatement}, {"the page", "::json->'standing'"}} {
			if strings.Contains(queued.SQL, statement.part) {
				m.mu.Lock()
				m.given = append(m.given, statement.name+" with "+given)
				m.mu.Unlock()
			}
		}
	}
	return m.StatementCounter.TraceBatchStart(ctx, conn, data)
}

func TestASearchAtACutGivesItsLargerMemoryToItsWordsAlone(t *testing.T) {
	t.Parallel()
	memory := &searchMemory{StatementCounter: &apitest.StatementCounter{}}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: memory}, "ASMEM", "Trim the "+searchAtCutQuery, "The trimming notes.")
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	target := testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutQuery}}.Encode(), cut)
	if response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
	}
	var usual string
	if err := w.database.Pool.QueryRow(t.Context(), "show work_mem").Scan(&usual); err != nil {
		t.Fatal(err)
	}
	memory.mu.Lock()
	defer memory.mu.Unlock()
	if want := []string{"the words with 64MB", "the page with " + usual}; usual == "64MB" || !slices.Equal(memory.given, want) {
		t.Errorf("a search at a cut ran %q on a server that gives %s, want %q", memory.given, usual, want)
	}
}

func hitsAnswered(answer displaymodel.SearchResponse, hits []string) (answered, wrong string) {
	for _, result := range answer.Results {
		answered += fmt.Sprintf("%s %s %s\n", result.Kind, result.ID, result.Snippet)
	}
	for _, hit := range hits {
		if !strings.Contains(answered, hit) {
			return answered, "does not find " + hit + ":\n" + answered
		}
	}
	return answered, ""
}

func searchScansAtTheCut(t *testing.T, w *searchAtCutWorld, statements *apitest.StatementCounter, cut asof.Cut, target, part string, scan, hits []string) (answered string, reads []explaintest.ScanRead) {
	t.Helper()
	statement := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, target, cut), cut.String(), "statements that hold "+part,
		func(sql string) bool { return strings.Contains(sql, part) },
		func(answer displaymodel.SearchResponse) string {
			var wrong string
			answered, wrong = hitsAnswered(answer, hits)
			return cmp.Or(wrong, cutRoutedPageCheck(0)(answer))
		})
	plan := searchPlanAtTheCut(t, w.database, statement, scan, "analyze, buffers")
	var whole struct {
		TempWrittenBlocks float64 `json:"Temp Written Blocks"`
	}
	if err := json.Unmarshal(plan, &whole); err != nil {
		t.Fatalf("read the plan of GET %s: %v", target, err)
	}
	if whole.TempWrittenBlocks > 0 {
		t.Errorf("GET %s as of the cut wrote %.0f blocks to temporary files, want none", target, whole.TempWrittenBlocks)
	}
	return answered, explaintest.ScanReads(t, plan)
}

func searchRowsAtTheCut(t *testing.T, w *searchAtCutWorld, statements *apitest.StatementCounter, cut asof.Cut, target, part string, scan, hits []string, tables ...string) apitest.RowsRead {
	t.Helper()
	answered, reads := searchScansAtTheCut(t, w, statements, cut, target, part, scan, hits)
	took := apitest.RowsRead{Answer: answered}
	for _, read := range reads {
		if read.RowsRead > 0 && (len(tables) == 0 || slices.Contains(tables, read.Relation)) {
			took.Rows += read.RowsRead
			took.Scans = append(took.Scans, read.String())
		}
	}
	return took
}

func statementRead(text string) string {
	nearest, words := strings.Contains(text, "select held from nearest"), strings.Contains(text, wordsStatement)
	switch {
	case nearest:
		return "the nearest texts"
	case words && strings.Contains(text, "document_matched as materialized"):
		return "the words of the documents"
	case words:
		return "the words of the other kinds"
	case strings.Contains(text, heldRanking):
		return "the page"
	}
	return fmt.Sprintf("%.70s", strings.Join(strings.Fields(text), " "))
}

const onTwoConnections = " on two connections"

func rowsOnTwoConnections(t *testing.T, w *searchAtCutWorld, cut asof.Cut) func(target string, statements, hits []string) apitest.RowsRead {
	t.Helper()
	explained, counter := &apitest.ReportedPlans{}, &apitest.StatementCounter{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:  apitest.ExplainedStoreOf(t, w.database, 4, explained.Notice, "set auto_explain.log_nested_statements = on", "set auto_explain.log_buffers = on", "set auto_explain.log_parameter_max_length = 0"),
		Tracer: counter, CutStatementBound: cutRoutedStatementBound, Embedder: w.embedder,
	})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	return func(target string, statements, hits []string) apitest.RowsRead {
		t.Helper()
		var took apitest.RowsRead
		untilOnTwoConnections(t, served, counter, apitest.PastTheRun, func() {
			explained.TakeStatements(t)
			response := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
			if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
				t.Fatalf("GET %s on two connections: status=%d body=%.600s", target, response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			var wrong string
			if took.Answer, wrong = hitsAnswered(answer, hits); wrong != "" || answer.Degraded != "" {
				t.Fatalf("GET %s on two connections, degraded %q, %s", target, answer.Degraded, wrong)
			}
		})
		testserver.AwaitBackgroundWrites(t, served)
		testwait.Eventually(t, "the search to return its connections", func() bool { return database.Pool.Stat().AcquiredConns() == 0 })
		missing := slices.Clone(statements)
		for _, statement := range explained.TakeStatements(t) {
			name := statementRead(statement.Text)
			missing = slices.DeleteFunc(missing, func(wanted string) bool { return wanted == name })
			took.Temporary += explaintest.Nodes(t, statement.Plan)[0].TempWrittenBlocks
			for _, read := range explaintest.ScanReads(t, statement.Plan) {
				if read.RowsRead > 0 {
					took.Rows += read.RowsRead
					took.Scans = append(took.Scans, name+": "+read.String())
				}
			}
		}
		if len(missing) > 0 {
			t.Errorf("GET %s on two connections sent no plan of %q", target, missing)
		}
		if took.Temporary > 0 {
			t.Errorf("GET %s on two connections wrote %.0f blocks to temporary files, want none", target, took.Temporary)
		}
		return took
	}
}

// TestASearchAtACutTestsNoAskItsTextsDoNotReach: the rows that a search by meaning at a cut reads to
// rank its words and to build its page, of every table together, do not grow with the asks of its
// project: 500 more on another issue, half before the cut and half after it, which hold none of its
// words and whose texts are not embedded. Nor does it write a temporary file. On two
// connections every statement of the request counts, on either connection. The first count is of a
// database that already holds as many. The planner can take other scans of the same rows, so a count
// may rise by less than half a group. The ask of the answer stands behind the others in its table: it
// is read alone and by its id, so a scan of the whole table that met it first would stop there and
// count as short.
func TestASearchAtACutTestsNoAskItsTextsDoNotReach(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASWK", "Survey the shoals", "The survey's notes.")
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Do we sound the eastern shoal, "+searchAtCutQuery+"?", "Yes", "No")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds["ask"], refs.ItemAsk.WindowOwnerKey(ask), apitest.AngledVector(0.85, 3))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	other := apitest.AsOfIssue(t, w.handler, map[string]any{"project": "ASWK", "title": "Another issue"}).Key
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	const added = 250
	search := "/api/v1/search/results?" + meaning(searchAtCutQuery).Encode()
	everything, oneProject, withoutDocuments := search, search+"&project=ASWK", search+"&kind=ask"
	hits := []string{"ask " + ask}
	onBoth := rowsOnTwoConnections(t, w, cut)
	apitest.RequireNoMoreWork(t, []string{
		everything, oneProject, withoutDocuments, everything + onTwoConnections, oneProject + onTwoConnections, withoutDocuments + onTwoConnections,
	}, added/2, func(target string) apitest.RowsRead {
		if target, two := strings.CutSuffix(target, onTwoConnections); two {
			statements := []string{"the nearest texts", "the words of the other kinds", "the page"}
			if target != withoutDocuments {
				statements = append(statements, "the words of the documents")
			}
			return onBoth(target, statements, hits)
		}
		took := searchRowsAtTheCut(t, w, statements, cut, target, cutMeaningStatementMarker, *searchkit.SearchMeaningScanForTest, hits)
		words := searchRowsAtTheCut(t, w, statements, cut, target, wordsStatement, []string{searchkit.SearchWordsMemory}, hits)
		took.Rows, took.Scans = took.Rows+words.Rows, append(took.Scans, words.Scans...)
		return took
	}, func() {
		t.Helper()
		for _, from := range []time.Time{cut.Time().Add(-10 * time.Minute), cut.Time().Add(time.Millisecond)} {
			apitest.SeedExec(t, w.database, "asks", apitest.AskedQuestions, other, added, from, "another-agent", false)
		}
		apitest.SeedExec(t, w.database, "the ask of the answer, behind the others", `
			with paused as materialized (select set_config('session_replication_role', 'replica', true))
			update asks set question = question from paused where id = $1`, ask)
		if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
			t.Fatal(err)
		}
	})
}

const documentsOfAnotherProject = `
	with document as (
		insert into artifacts (project_key, slug, name, kind, created_by, created_at)
		select $1, 'log-' || n, 'log-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}', $4 from generate_series(1, $2::int + $3::int) n returning id, slug
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select document.id, 1, case when substr(document.slug, 5)::int <= $2 then 'The locker holds a marlinspike. ' || words.of_many else 'A quiet watch.' end, $4
	from document cross join (select string_agg(md5(g::text), ' ') as of_many from generate_series(1, 8000) g) words`

func TestASearchOfOneProjectAtACutSeeksItsPhraseInNoDocumentOfAnother(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASPH", "Stow the rigging", "The stowage notes.")
	apitest.CreateTestProject(t, w.handler, "ASPO")
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The marlinspike locker lies aft.\n").ID
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	const others, shorts = 20, 1500
	apitest.SeedExec(t, w.database, "the documents of another project", documentsOfAnotherProject, "ASPO", others, shorts, cut.Time().Add(-10*time.Minute))
	if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	var wordBlocks float64
	if err := w.database.Pool.QueryRow(t.Context(), `select sum(pg_column_size(d.search)) / 8192.0 from document_search d
		join artifacts a on a.id = d.artifact_id where a.project_key = 'ASPO' and d.search @@ 'locker & marlinspik'`).Scan(&wordBlocks); err != nil {
		t.Fatal(err)
	}
	query := apitest.Keywords(`"marlinspike locker"`)
	query.Set("project", "ASPH")
	sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut), cut.String(), "statements that read the documents' words",
		func(sql string) bool { return strings.Contains(sql, searchkit.SearchAsOfDocumentWordsForTest) },
		func(answer displaymodel.SearchResponse) string {
			if len(answer.Results) != 1 || answer.Results[0].ID != document {
				return fmt.Sprintf("finds %+v, want the document %s alone", answer.Results, document)
			}
			return ""
		})
	everywhere := sent
	everywhere.SQL = strings.ReplaceAll(sent.SQL, searchkit.SearchAsOfDocumentWordsForTest, "v.search @@ q.tsq")
	blocksRead := func(statement explaintest.Statement) (blocks float64, scans []string) {
		t.Helper()
		plan := searchPlanAtTheCut(t, w.database, statement, *searchkit.SearchKeywordScanForTest, "analyze, buffers")
		var whole struct {
			Hit  float64 `json:"Shared Hit Blocks"`
			Read float64 `json:"Shared Read Blocks"`
		}
		if err := json.Unmarshal(plan, &whole); err != nil {
			t.Fatalf("read the plan: %v", err)
		}
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Relation == "document_search" {
				scans = append(scans, fmt.Sprintf("%s, %.0f blocks", read, read.Node.SharedHitBlocks+read.Node.SharedReadBlocks))
			}
		}
		return whole.Hit + whole.Read, scans
	}
	inOne, scans := blocksRead(sent)
	inAll, allScans := blocksRead(everywhere)
	if wordBlocks < 20*others || inAll-inOne < wordBlocks/2 {
		t.Errorf("a search of ASPH for a phrase reads %.0f blocks, and %.0f where it seeks the phrase in every project, whose %d other documents have %.0f blocks of words; want at least half of those less:\n%s\nin every project:\n%s",
			inOne, inAll, others, wordBlocks, strings.Join(scans, "\n"), strings.Join(allScans, "\n"))
	}
}

const documentsMostlyOfTheSameWords = `
	with document as (
		insert into artifacts (project_key, slug, name, kind, created_by, created_at)
		select $1, 'note-' || n, 'note-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}', $3 from generate_series(1, $2::int) n returning id, slug
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select document.id, 1, case when substr(document.slug, 6)::int % 100 >= $4::int then 'A quiet watch. ' else 'The locker holds a marlinspike. ' end || words.of_each, $3
	from document cross join (select string_agg(md5(g::text), ' ') as of_each from generate_series(1, 40) g) words`

// TestASearchByMeaningAtACutFindsItsDocumentsByTheWordIndex: Postgres counts no cost for reading the
// words of a long document, which stand outside its row. So where many documents hold the words of a
// search, it takes the whole table for cheaper than the word index, and reads the words of every
// document. The statement gives each row that a scan reads a price, and chooses the documents with the
// words on its own, where no dearer join hides that price. So it takes the index, in a project with few
// documents too, and then goes once to the table of documents. A search that only leaves a word out
// finds nothing by the index, so no scan tests the words: the search tests them at its end, for the
// documents of its project.
func TestASearchByMeaningAtACutFindsItsDocumentsByTheWordIndex(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASWI", "Stow the rigging", "The stowage notes.")
	apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The capstan lies aft.\n")
	apitest.CreateTestProject(t, w.handler, "ASWO")
	apitest.CreateTestProject(t, w.handler, "ASWS")
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	apitest.SeedExec(t, w.database, "documents of which most hold the words", documentsMostlyOfTheSameWords, "ASWO", 1500, cut.Time().Add(-10*time.Minute), 94)
	apitest.SeedExec(t, w.database, "a few documents that all hold the words", documentsMostlyOfTheSameWords, "ASWS", 5, cut.Time().Add(-10*time.Minute), 100)
	apitest.SeedExec(t, w.database, "the words of those documents", `
		with made as (
		  update artifact_versions set search = document_version_words(markdown)
		   where search is null and mime is null returning artifact_id, number, search)
		update document_search d set search = made.search from made where d.artifact_id = made.artifact_id and d.number = made.number`)
	if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	waysByWords := func(statement explaintest.Statement) []string {
		t.Helper()
		var ways []string
		for _, scan := range explaintest.ScanReads(t, searchPlanAtTheCut(t, w.database, statement, nil, "costs off")) {
			if scan.Relation == "document_search" && strings.Contains(scan.Node.IndexCond+scan.Node.Filter+scan.Node.RecheckCond, "@@") {
				ways = append(ways, scan.Node.String())
			}
		}
		return ways
	}
	const common, rare, without = `"locker holds"`, "capstan", "-quiet"
	byWords := []string{"Bitmap Heap Scan on document_search", "Bitmap Index Scan using document_search_vector"}
	for _, search := range []struct {
		words, project string
		ways           []string
	}{
		{common, "", byWords},
		{common, "ASWO", byWords},
		{rare, "", byWords},
		{common, "ASWS", byWords},
		{without, "ASWS", nil},
	} {
		query := meaning(search.words)
		query.Set("project", search.project)
		sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut), cut.String(), "statements that read the documents' words",
			func(sql string) bool { return strings.Contains(sql, searchkit.SearchAsOfPriceOfWordsForTest) },
			func(answer displaymodel.SearchResponse) string {
				if len(answer.Results) == 0 {
					return "finds nothing"
				}
				return ""
			})
		if ways := waysByWords(sent); !slices.Equal(ways, search.ways) {
			t.Errorf("a search of project %q for %s finds its documents by %q, want %q", search.project, search.words, ways, search.ways)
		}
		under := func(tree apitest.SearchPlanTree, at int, step string) bool {
			return tree.Above(at, func(above int) bool { return tree.Nodes[above].SubplanName == step })
		}
		tree := apitest.NewSearchPlanTree(t, searchPlanAtTheCut(t, w.database, sent, nil, "analyze"))
		nested := apitest.NewSearchPlanTree(t, searchPlanAtTheCut(t, w.database, sent, []string{"set local enable_hashjoin = off", "set local enable_mergejoin = off"}, "analyze"))
		for way, tree := range map[string]apitest.SearchPlanTree{"by the plan that PostgreSQL takes": tree, "by nested loops alone": nested} {
			probePlan(t, search.project+" "+search.words+" "+way, tree.Plan)
			var texts, tested float64
			for at, node := range tree.Nodes {
				if node.SubplanName == "CTE text_standing" {
					texts = node.Rows
				}
				if node.CTE == "text_standing" && under(tree, at, "CTE text_visible") {
					tested += explaintest.RowsHandled([]explaintest.Node{node})
				}
			}
			if tested != texts || texts == 0 && search.words == common {
				t.Errorf("a search of project %q for %s, %s, reads %.0f texts to test whether its reader may see them, want each of its %.0f texts once", search.project, search.words, way, tested, texts)
			}
		}
		var opened float64
		var opens []string
		for at, node := range tree.Nodes {
			if node.Relation == "artifacts" && under(tree, at, "CTE hits") {
				opened += node.Loops
				opens = append(opens, fmt.Sprintf("%s, %.0f times", node, node.Loops))
			}
		}
		if opened == 0 || opened > 20 {
			t.Errorf("a search of project %q for %s goes to the table of documents %.0f times to choose among those with its words, want 1 to 20:\n%s", search.project, search.words, opened, strings.Join(opens, "\n"))
		}
		if search.words != common {
			continue
		}
		unpriced := sent
		unpriced.SQL = strings.ReplaceAll(sent.SQL, searchkit.SearchAsOfPriceOfWordsForTest, "")
		if ways := waysByWords(unpriced); slices.Equal(ways, byWords) {
			t.Errorf("a search of project %q with no price for the words finds its documents by the word index too, so this test shows nothing", search.project)
		}
	}
}

// TestASearchAtACutTakesADocumentsProjectFromItsRow: a document's row says which project it is in, at a
// past time too, because Dispatch moves no document to another project and records no such move. So a
// document whose row was moved by hand after the cut is found in the project that its row names now,
// by the view of documents at the cut as by the table that the search narrows with. A document that no
// project holds, because a session owns it, is found by no reader, who sees every project here.
func TestASearchAtACutTakesADocumentsProjectFromItsRow(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{CutStatementBound: cutRoutedStatementBound}, "ASMV", "Stow the rigging", "The stowage notes.")
	apitest.CreateTestProject(t, w.handler, "ASMW")
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/projects/ASMV", "rigging.md", "The marlinspike lies aft.\n").ID
	storetest.MakeVersionWords(t, w.database)
	storeTheRowsOfEachDocument(t, w.database, func(string) {})
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	found := func(when, project string, want bool) {
		t.Helper()
		for name, query := range map[string]url.Values{"words": apitest.Keywords("marlinspike"), "meaning": meaning("marlinspike")} {
			query.Set("project", project)
			hit := w.searchAt(t, query, cut).hit("document", document) != nil
			if hit != want {
				t.Errorf("%s a search of %s by %s as of the cut finds the document: %v, want %v", when, project, name, hit, want)
			}
		}
	}
	found("before the move", "", true)
	found("before the move", "ASMV", true)
	found("before the move", "ASMW", false)
	apitest.SeedExec(t, w.database, "move the document", `update artifacts set project_key = 'ASMW' where id = $1::uuid`, document)
	found("after the move", "ASMV", false)
	found("after the move", "ASMW", true)
	apitest.SeedExec(t, w.database, "give the document to a session", `update artifacts set project_key = null, session_id = 'session-of-the-rigging' where id = $1::uuid`, document)
	found("with a session as its owner", "", false)
}

const changedDocuments = `
	with owner as (
		insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
		select $1 || '-' || n, $1, n, 'Its document changed', '{"kind":"user","id":"alice"}', 'V' || n, $3, $4
		from (select (select max(number) from issues where project_key = $1) + g as n from generate_series(1, $2::int) g) numbered
		returning key, number
	), told as (
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select key, 1, 'issue.created', '{"kind":"user","id":"alice"}', jsonb_build_object('key', key, 'number', number, 'project', $1,
			'title', 'Its document changed', 'status', 'triage', 'rank', 'V' || number, 'created_at', $3::timestamptz, 'updated_at', $3::timestamptz), false, $3
		from owner
		returning id, created_at
	), told_delivery as (
		insert into event_delivery_state (id, published_at) select id, created_at from told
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
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASCD", "Stow the rigging", "The stowage notes.")
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The marlinspike lies aft.\n").ID
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The belaying pin lies aft.\n")
	w.Fill(t, cut)
	const added = 1000
	scans := map[string][]string{
		"/api/v1/search/results?" + apitest.Keywords("marlinspike").Encode(): *searchkit.SearchKeywordScanForTest,
		"/api/v1/search/results?" + meaning("marlinspike").Encode():          *searchkit.SearchMeaningScanForTest,
	}
	apitest.RequireNoMoreWork(t, slices.Sorted(maps.Keys(scans)), added/2, func(target string) apitest.RowsRead {
		return searchRowsAtTheCut(t, w, statements, cut, target, "ranked_page as", scans[target], []string{"document " + document}, "events")
	}, func() {
		t.Helper()
		apitest.SeedExec(t, w.database, "changed documents", changedDocuments, "ASCD", added, cut.Time().Add(-10*time.Minute), cut.Time().Add(time.Millisecond))
		if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
			t.Fatal(err)
		}
	})
}

const unchangedDocuments = `
	with document as (
		insert into artifacts (project_key, slug, name, kind, created_by, created_at)
		select $1, 'unchanged-' || n, 'notes.md', 'doc', '{"kind":"user","id":"alice"}', $3 from generate_series(1, $2::int) n returning id
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select document.id, 1, 'The capstan lies aft.', $3 from document`

// TestASearchAtACutOpensNoDocumentThatChangedSinceByItsKey: a search at a cut, by keywords and by meaning,
// over 1,000 documents that changed since reads the table of documents in one pass to know which of them
// stood, and opens by its key only the one that held its words. Opened one by one, they are most of the
// time of a search some weeks back. Three times as many documents did not change: PostgreSQL opens the
// changed ones by their keys only while they are the smaller part. One person wrote the thousand, so a
// search for the texts of another looks up the version that stood at the cut for its own document alone.
func TestASearchAtACutOpensNoDocumentThatChangedSinceByItsKey(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASDO", "Stow the rigging", "The stowage notes.")
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The marlinspike lies aft.\n").ID
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The belaying pin lies aft.\n")
	storetest.MakeVersionWords(t, w.database)
	w.Fill(t, cut)
	apitest.SeedExec(t, w.database, "changed documents", strings.ReplaceAll(changedDocuments, `"id":"alice"`, `"id":"bob"`), "ASDO", 1000, cut.Time().Add(-10*time.Minute), cut.Time().Add(time.Millisecond))
	apitest.SeedExec(t, w.database, "unchanged documents", unchangedDocuments, "ASDO", 3000, cut.Time().Add(-10*time.Minute))
	apitest.SeedExec(t, w.database, "the words of their versions", `update artifact_versions set search = document_version_words(markdown) where search is null and mime is null`)
	if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	for _, search := range []struct {
		query  url.Values
		author string
		scan   []string
		tables []string
	}{
		{apitest.Keywords("marlinspike"), "", *searchkit.SearchKeywordScanForTest, []string{"artifacts"}},
		{meaning("marlinspike"), "", *searchkit.SearchMeaningScanForTest, []string{"artifacts"}},
		{apitest.Keywords("marlinspike"), "alice", *searchkit.SearchKeywordScanForTest, []string{"artifacts", "artifact_versions"}},
		{meaning("marlinspike"), "alice", *searchkit.SearchMeaningScanForTest, []string{"artifacts", "artifact_versions"}},
	} {
		if search.author != "" {
			search.query.Set("author", search.author)
		}
		target := "/api/v1/search/results?" + search.query.Encode()
		_, reads := searchScansAtTheCut(t, w, statements, cut, target, searchkit.SearchAsOfPriceOfWordsForTest, search.scan, []string{"document " + document})
		for _, table := range search.tables {
			var visits float64
			var ways []string
			for _, read := range reads {
				if read.Relation == table && read.Node.Loops > 0 {
					visits += read.Node.Loops
					ways = append(ways, fmt.Sprintf("%s, %.0f times", read.Node, read.Node.Loops))
				}
			}
			if visits == 0 || visits > 20 {
				t.Errorf("GET %s as of the cut went to the table %s %.0f times, want 1 to 20:\n%s", target, table, visits, strings.Join(ways, "\n"))
			}
		}
	}
}

// TestASearchAtACutReadsTheTextOfEachHitOnce: a search at a cut, by keywords and by meaning, that
// finds ten documents reads one stored version for each, though its page names the text of a hit in
// several places. A statement that lets Postgres copy the read of the text to each place reads it
// there again, and is planned for as many copies.
func TestASearchAtACutReadsTheTextOfEachHitOnce(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASTX", "Stow the rigging", "The stowage notes.")
	var hits []string
	for index := range 10 {
		document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, fmt.Sprintf("rigging-%d.md", index), fmt.Sprintf("The marlinspike of locker %d lies aft.\n", index)).ID
		hits = append(hits, "document "+document)
	}
	storetest.MakeVersionWords(t, w.database)
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	for _, search := range []struct {
		query url.Values
		scan  []string
	}{{apitest.Keywords("marlinspike"), *searchkit.SearchKeywordScanForTest}, {meaning("marlinspike"), *searchkit.SearchMeaningScanForTest}} {
		target := "/api/v1/search/results?" + search.query.Encode()
		took := searchRowsAtTheCut(t, w, statements, cut, target, "ranked_page as", search.scan, hits, "artifact_versions")
		if took.Rows > float64(len(hits)) {
			t.Errorf("GET %s as of the cut read %.0f versions for the text of %d documents, want one for each:\n%s", target, took.Rows, len(hits), strings.Join(took.Scans, "\n"))
		}
	}
}

// TestASearchAtACutSendsEachOfItsReadsInOneTrip: a search at a past time reads the words, the page
// and what the page's items show, each in one exchange with PostgreSQL. A search by words alone has
// no read of the words before its page. The exchange of the page sets the page's bound too. The text
// of each statement holds the time, so no connection has it prepared: it is parsed in the exchange
// that runs it, and in no other.
func TestASearchAtACutSendsEachOfItsReadsInOneTrip(t *testing.T) {
	t.Parallel()
	sent := &storetest.SentStatements{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)},
		"TRIPS", "Mend the lantern", "The lantern's notes.")
	comment := w.Comment(t, "The lantern needs a new wick.")
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/asks",
		map[string]any{"question": "Who lights the lantern?", "options": []map[string]string{{"label": "Alice"}, {"label": "Bob"}}}, "alice")).ID
	cut := w.Cut(t)
	w.Fill(t, cut)
	const projects = "/* project access: "
	for _, search := range []struct {
		name  string
		query url.Values
		trips int
	}{
		{"by meaning", meaning("lantern"), 3},
		{"by words alone", apitest.Keywords("lantern"), 2},
	} {
		before := len(sent.RoundTrips())
		answer := w.searchAt(t, search.query, cut)
		if answer.Degraded != "" || answer.hit("comment", comment) == nil || answer.hit("ask", ask) == nil {
			t.Fatalf("the search %s answers %+v (degraded %q), want the comment %s and the ask %s", search.name, answer.Results, answer.Degraded, comment, ask)
		}
		var trips, bounded int
		for _, trip := range sent.RoundTrips()[before:] {
			var ran []string
			bound := false
			for _, statement := range trip.Statements {
				bound = bound || strings.HasPrefix(statement.SQL, statementTimeoutSet)
				if atTheCut := strings.Contains(statement.SQL, "'"+cut.String()+"'"); atTheCut && !strings.HasPrefix(statement.SQL, projects) {
					ran = append(ran, statement.SQL)
				}
			}
			parsed := slices.DeleteFunc(slices.Clone(trip.Prepared), func(text string) bool {
				return !strings.Contains(text, "'"+cut.String()+"'") || strings.HasPrefix(text, projects)
			})
			if len(ran) == 0 && len(parsed) == 0 {
				continue
			}
			trips++
			if bound {
				bounded++
			}
			if !slices.Equal(parsed, ran) {
				t.Errorf("the search %s parses %d statements in an exchange that runs %d, want the same ones: %.200q and %.200q", search.name, len(parsed), len(ran), parsed, ran)
			}
		}
		if trips != search.trips || bounded != 1 {
			t.Errorf("the search %s reads at the cut in %d exchanges, %d of them with a bound of their own, want %d and the page's alone", search.name, trips, bounded, search.trips)
		}
	}
	if blind := sent.Blind(); len(blind) > 0 {
		t.Errorf("the recorder could not read %v", blind)
	}
}

func cutReadsFilters(t *testing.T, database *store.Store, project string, cut asof.Cut) (status string, since time.Time) {
	t.Helper()
	ctx := t.Context()
	at := cut.Literal()
	statuses, err := asof.Bind(`
		with issue_status as (
		  select `+searchkit.SearchAsOfIssueStatusForTest("present_issue", at)+` as status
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
		  select 'comment' as kind, coalesce(`+searchkit.SearchAsOfEditedAtForTest("comments", "c.id")+`, c.created_at) as at
		    from public.comments c
		    left join public.issues i on i.key = c.issue_key
		    left join public.artifacts a on a.id = c.artifact_id
		   where c.deleted_at is null and c.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
		  union all
		  select 'ask', coalesce(`+searchkit.SearchAsOfEditedAtForTest("asks", "k.id")+`, k.created_at)
		    from public.asks k
		    left join public.issues i on i.key = k.issue_key
		    left join public.artifacts a on a.id = k.artifact_id
		   where k.created_at <= `+at+` and coalesce(i.project_key, a.project_key) = $1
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
	for _, kind := range []string{"comment", "ask"} {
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

func loadCutReadsWindows(t testing.TB, database *store.Store, corpus *asOfSyntheticCorpus, identity string, compact bool) {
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
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		var before int
		if err := tx.QueryRow(ctx, `select count(*) from public.embeddings`).Scan(&before); err != nil {
			return fmt.Errorf("count the rows of embeddings before it: %w", err)
		}
		if before != 0 {
			return fmt.Errorf("embeddings holds %d rows before it, want none, so that truncating it drops nothing", before)
		}
		if !compact {
			if _, err := tx.Exec(ctx, `truncate public.embeddings`); err != nil {
				return fmt.Errorf("truncate embeddings before it: %w", err)
			}
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows)
		return err
	}); err != nil {
		t.Fatalf("load the windows: %v", err)
	}
	if !compact {
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum full public.embeddings`); err != nil {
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

func newCutReadsCorpus(t *testing.T, counts asOfSyntheticCounts, options cutReadsCorpusOptions) cutReadsCorpus {
	t.Helper()
	return readCutReadsCorpus(t, storetest.OpenFilled(t, cutReadsCorpusFilled(t, counts, options)))
}

func cutReadsCorpusFilled(t testing.TB, counts asOfSyntheticCounts, options cutReadsCorpusOptions) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: fmt.Sprintf("the search-at-a-cut corpus of %+v, %+v (buildCutReadsCorpus)", counts, options),
		Fill: func(_ context.Context, database *store.Store) error {
			buildCutReadsCorpus(t, database, counts, options)
			return nil
		},
	}
}

func readCutReadsCorpus(t *testing.T, database *store.Store) cutReadsCorpus {
	t.Helper()
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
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

func buildCutReadsCorpus(t testing.TB, database *store.Store, counts asOfSyntheticCounts, options cutReadsCorpusOptions) {
	t.Helper()
	ctx := t.Context()
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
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
	setTableTriggers(t, ctx, database, "embeddings", "disable", cutReadsMirrorTriggers...)
	loadCutReadsWindows(t, database, corpus, (&apitest.FakeEmbedder{}).Identity(), options.compact)
	if options.ties {
		for _, kind := range searchKindsAsked(searchkit.SearchMeaningUnindexedKindsForTest) {
			if _, err := database.Pool.Exec(t.Context(), `update public.embeddings set embedding = $2::vector
				where kind = $1 and id in (select id from public.embeddings where kind = $1 and project_key = $3
					order by id limit 40)`,
				searchMeaningArmKinds[kind], embed.Literal(apitest.AngledVector(0.99, 2)), project); err != nil {
				t.Fatal(err)
			}
		}
	}
	setTableTriggers(t, ctx, database, "embeddings", "enable", cutReadsMirrorTriggers...)
	requireCorpusPostsCarried(t, database)
	apitest.FillMeaningVectors(t, ctx, database)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the corpus's meaning_vectors partitions: %v", err)
	}
	if !options.compact {
		cut := asof.CutAt(time.UnixMicro(corpus.newest).Add(time.Hour))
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
	if err := storetest.RunScript(ctx, database.Pool, `do $$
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

func requireCorpusPostsCarried(t testing.TB, database *store.Store) {
	t.Helper()
	var messages, uncarried int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where not exists (select from public.comments c where c.id = m.id and c.moved))
		  from public.messages m`).Scan(&messages, &uncarried); err != nil {
		t.Fatalf("read whether the corpus's messages are carried: %v", err)
	}
	if messages == 0 || uncarried != 0 {
		t.Fatalf("the corpus holds %d messages, %d of them with no moved comment, want every message carried", messages, uncarried)
	}
}

var cutReadsMirrorTriggers = []string{"meaning_vectors_insert", "meaning_vectors_update", "meaning_vectors_clear"}

func searchStatementSent(t *testing.T, statements *apitest.StatementCounter, handler http.Handler, target, cut, what string,
	match func(sql string) bool, check func(answer displaymodel.SearchResponse) string) explaintest.Statement {
	t.Helper()
	mark := statements.Mark()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut {
		t.Fatalf("GET %s: %s is %q, want %q", target, contracts.DispatchAsOfHeader, named, cut)
	}
	if problem := check(apitest.DecodeBody[displaymodel.SearchResponse](t, response)); problem != "" {
		t.Fatalf("GET %s %s", target, problem)
	}
	statements.Mu.Lock()
	defer statements.Mu.Unlock()
	var matched []apitest.SentStatement
	for _, sent := range statements.Sent[mark:] {
		if match(sent.Sql) {
			matched = append(matched, sent)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("GET %s sent %d %s, want 1", target, len(matched), what)
	}
	args := slices.DeleteFunc(slices.Clone(matched[0].Args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	return explaintest.Statement{SQL: matched[0].Sql, Args: args}
}

func TestASearchAtACutWhoseWordsRunOutOfTimeRecordsItsShape(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsFewerCounts, cutReadsCorpusOptions{})
	for name, failure := range map[string]error{"the query is embedded": nil, "the embedding fails": errors.New("the model service refused the query")} {
		t.Run(name, func(t *testing.T) {
			trace := &apitest.StatementTrace{}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: built.database, Tracer: trace, CutStatementBound: 2 * apitest.PastTheRun,
				Embedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutQuery: apitest.QueryVector()}, Err: failure}})
			(*api.ServerSearchCutKeywordBudgetForTest(served)) = apitest.PastTheRun
			agent := "dispatch/1.4.0 (" + strings.ReplaceAll(name, " ", "-") + ")"
			target := testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutQuery}, "project": {built.project}}.Encode(), built.cut)
			release := apitest.HoldLock(t, built.database, "lock table search_text_versions in access exclusive mode")
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", agent)) }()
			testwait.UntilPolling(t, 5*time.Millisecond, "the ranking of the words to wait and be ended", func() (bool, bool) {
				sent := trace.Recorded()
				at := slices.IndexFunc(sent, func(event apitest.StatementTraceEvent) bool {
					return strings.Contains(event.Sql, wordsStatement)
				})
				if at < 0 {
					return false, false
				}
				var ended bool
				if err := built.database.Pool.QueryRow(t.Context(), `
					select coalesce(bool_or(pg_cancel_backend(pid)), false) from pg_stat_activity where pid = $1 and wait_event_type = 'Lock'`,
					int64(sent[at].Pid)).Scan(&ended); err != nil {
					t.Fatal(err)
				}
				return ended, ended
			})
			release()
			answer := testwait.Receive(t, "the search to answer", answered)
			api.ServerDetachedForTest(served).Wait()
			record := oneSearchRecord(t, built.database, "client = $1", agent)
			fallback := "none"
			if record.FallbackReason != nil {
				fallback = *record.FallbackReason
			}
			if answer.Code != http.StatusServiceUnavailable || record.Shape != searchkit.SearchShapeMeaningAsOfScopedForTest || fallback != searchkit.SearchFallbackMeaningTimeout {
				t.Errorf("a search whose words ran out of time and are in no text answers %d %s and records the shape %q and the fallback %q, want %d, %q and %q",
					answer.Code, answer.Body.String(), record.Shape, fallback, http.StatusServiceUnavailable, searchkit.SearchShapeMeaningAsOfScopedForTest, searchkit.SearchFallbackMeaningTimeout)
			}
			if names := searchStepNames(record.Steps); !slices.Contains(names, searchkit.SearchStepWordsRead) || slices.Contains(names, searchkit.SearchStepStatementForTest) {
				t.Errorf("the record's steps are %v, want the read of the words and no statement of the page", names)
			}
		})
	}
}

type cutReadsArm struct {
	blocks, rows                float64
	walk, checked, versionReads float64
	reads                       string
	catalogReads                []int64
}

var cutReadsVersionTables = map[string]string{"issue": "search_text_versions"}

var cutReadsWalkLevel = regexp.MustCompile(`^e(_[0-9]+)?$`)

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
	types, literals := apitest.StatementLiterals(t, connection, statement.SQL, statement.Args)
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
	settings := append(searchkit.SearchScanSettingsForTest(scan, time.Minute), "set local jit = off", "set local plan_cache_mode = force_custom_plan")
	if fenced {
		settings = append(settings, explainOneBlockReads, "set local max_parallel_workers = 0")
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
	results, err := store.ConnForTest(tx).PgConn().Exec(ctx, strings.Join(message, ";\n")).ReadAll()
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

type cutReadsSampler struct {
	database   *store.Store
	inputsHeld bool
}

func (sampler cutReadsSampler) armBlocks(t *testing.T, statement explaintest.Statement) map[string]cutReadsArm {
	t.Helper()
	const warmups, countedRuns = 1, 2
	database := sampler.database
	plan, catalogReads := explainSearchSamplesWithPlannerFence(t, database, statement, *searchkit.SearchMeaningScanForTest, "analyze, buffers, verbose, timing off", "meaning statement", warmups, countedRuns, sampler.inputsHeld)
	tree := apitest.NewSearchPlanTree(t, plan)
	catalog := newPlanIndexCatalog(database)
	arms, found := tree.MeaningArms(t, catalog)
	if !found {
		t.Fatalf("the meaning statement's plan holds no kinds union:\n%s", explaintest.Outline(t, plan))
	}
	walkLevel := func(at int) bool {
		node := tree.Nodes[at]
		return (node.Type == "Subquery Scan" || looksAtTexts(node)) && cutReadsWalkLevel.MatchString(node.Alias)
	}
	read := make(map[string]cutReadsArm, len(arms))
	for kind, nodes := range arms {
		root := tree.Nodes[nodes[0]]
		arm := cutReadsArm{blocks: root.SharedHitBlocks + root.SharedReadBlocks, rows: root.Rows * root.Loops,
			reads: cutReadsByScan(tree, nodes), catalogReads: catalogReads}
		versions, counted := cutReadsVersionTables[kind]
		for _, at := range nodes {
			node := tree.Nodes[at]
			relation := tree.RelationOf(t, at, catalog)
			if relation == "embeddings" && !tree.UnderRelation(t, at, "embeddings", catalog) {
				arm.walk += node.SharedHitBlocks + node.SharedReadBlocks
				if apitest.ComparesTexts(node) {
					for _, check := range tree.Children[at] {
						arm.walk -= tree.Nodes[check].SharedHitBlocks + tree.Nodes[check].SharedReadBlocks
					}
				}
			}
			if walkLevel(at) && !tree.Above(at, walkLevel) {
				arm.checked += node.Rows * node.Loops
			}
			if counted && relation == versions && tree.PhysicalScanOf(t, at, relation, catalog) {
				arm.versionReads += node.Loops
			}
		}
		read[kind] = arm
	}
	return read
}

func cutReadsByScan(tree apitest.SearchPlanTree, nodes []int) string {
	type scan struct {
		name          string
		blocks, loops float64
	}
	byName := map[string]*scan{}
	for _, at := range nodes {
		node := tree.Nodes[at]
		own := node.SharedHitBlocks + node.SharedReadBlocks
		for _, child := range tree.Children[at] {
			own -= tree.Nodes[child].SharedHitBlocks + tree.Nodes[child].SharedReadBlocks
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

func probePlan(t *testing.T, label string, plan json.RawMessage) {
	t.Helper()
	var read any
	if err := json.Unmarshal(plan, &read); err != nil {
		t.Fatal(err)
	}
	var lines []string
	var walk func(at any, depth int, inside bool)
	walk = func(at any, depth int, inside bool) {
		switch v := at.(type) {
		case []any:
			for _, one := range v {
				walk(one, depth, inside)
			}
		case map[string]any:
			if of, is := v["Plan"]; is {
				walk(of, depth, inside)
				return
			}
			name, _ := v["Subplan Name"].(string)
			if name == "CTE text_visible" {
				inside, depth = true, 0
			} else if name == "CTE text_standing" || name == "CTE text_bounds" {
				lines = append(lines, fmt.Sprintf("%s expects %v, gives %v", name, v["Plan Rows"], v["Actual Rows"]))
			}
			if inside && depth < 4 {
				filter := fmt.Sprint(v["Filter"], " ", v["Join Filter"])
				lines = append(lines, fmt.Sprintf("%s%v %v %v | expects %v cost %v..%v | gives %v loops %v removed %v | %.90s", strings.Repeat("  ", depth), v["Parent Relationship"], v["Node Type"], v["CTE Name"], v["Plan Rows"], v["Startup Cost"], v["Total Cost"], v["Actual Rows"], v["Actual Loops"], v["Rows Removed by Filter"], filter))
			}
			walk(v["Plans"], depth+1, inside)
		}
	}
	walk(read, 0, false)
	t.Logf("PROBE %s\n%s", label, strings.Join(lines, "\n"))
}
