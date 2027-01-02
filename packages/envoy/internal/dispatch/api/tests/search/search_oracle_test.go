//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/searchresults"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const mainAt4975SearchQuery = `
with q as (select
         case when $9 = '' then websearch_to_tsquery('english', $1)
              when $10 = '' then websearch_to_tsquery('english', $9)
              else websearch_to_tsquery('english', $9) && websearch_to_tsquery('english', $10)
         end as tsq,
         $4::text as term, $11::text[] as own_keys,
         $12::text as status_filter, $13::text as author_filter, $14::timestamptz as updated_since),
kinds as (select * from (` + apitest.MainAt4975SearchKeywordLegs + `
) arms where /* visibility predicate: every kind */` + apitest.MainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($15::jsonb)->>'kind', 'id', case when ($15::jsonb)->>'kind' = 'person' then user_threads_login(($15::jsonb)->>'id') else ($15::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case arms.kind when 'document' then 'artifact' else arms.kind end and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true)
),
ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id, bool_or(own) as own_lead,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable
),
page as (
  select l.*, f.score, f.own_lead
    from legs l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ` + apitest.MainHeadlineColumns + `
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched.
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options, k.answer) from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  ) txt on true
  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select search_text(case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then substr(txt.text, greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500), 4000)
             else left(txt.text, 4000) end) as text
  ) src on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_history x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where /* visibility predicate: every kind */` + apitest.MainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($15::jsonb)->>'kind', 'id', case when ($15::jsonb)->>'kind' = 'person' then user_threads_login(($15::jsonb)->>'id') else ($15::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case r.kind when 'document' then 'block' else r.kind || '_block' end and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true)
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
`

var mainAt4975KindNames = [...]string{"issue", "document", "comment", "ask", "message"}

const mainAt4975KindsFilter = "\n) arms where "

func mainAt4975Statement(base string, set uint8) string {
	if set >= 1<<len(mainAt4975KindNames) {
		panic(fmt.Sprintf("mainAt4975Statement: set %d has a bit past the five kinds", set))
	}
	if set == 0 {
		return base
	}
	if count := strings.Count(base, mainAt4975KindsFilter); count != 1 {
		panic(fmt.Sprintf("mainAt4975Statement: the statement holds %q %d times; want once", mainAt4975KindsFilter, count))
	}
	var left []string
	for bit, kind := range mainAt4975KindNames {
		if set&(1<<bit) != 0 {
			left = append(left, "'"+kind+"'")
		}
	}
	return strings.Replace(base, mainAt4975KindsFilter,
		mainAt4975KindsFilter+"not (kind in ("+strings.Join(left, ", ")+")) and ", 1)
}

func mainAt4975Statements(set uint8) *searchkit.SearchStatementsForTest {
	return searchkit.NewSearchStatementsForTest(core.SearchStatementsFieldsForTest{
		Keyword:       mainAt4975Statement(mainAt4975SearchQuery, set),
		MeaningEvery:  mainAt4975Statement(apitest.MainAt4975SearchQueryMeaning, set),
		MeaningScoped: mainAt4975Statement(apitest.MainAt4975SearchQueryMeaningScoped, set),
		MeaningJoined: mainAt4975Statement(apitest.MainAt4975SearchQueryMeaningJoined, set),
	})
}

func mainKindsWithoutMessages(set searchkit.SearchKinds) uint8 {
	return uint8(set) | 1<<4
}

type searchResultsFixture struct {
	database *store.Store
	embedder *apitest.FakeEmbedder
	projects [2]string
	since    time.Time
	oldest   map[string]string
}

func searchResultsFilled(t testing.TB) storetest.Filled {
	t.Helper()
	testserver.RequireEagerUser(t, searchResultsUsers)
	return storetest.Filled{Key: "R3's corpus (searchresults.Write)", Fill: func(_ context.Context, database *store.Store) error {
		searchresults.Write(t, database, searchresults.Embedder())
		return nil
	}}
}

func newSearchResultsFixture(t *testing.T) searchResultsFixture {
	t.Helper()
	embedder := searchresults.Embedder()
	var database *store.Store
	if searchresults.InSnapshot() {
		database = storetest.OpenSnapshot(t, searchresults.Template)
	} else {
		database = storetest.OpenFilled(t, searchResultsFilled(t))
	}
	fixture := searchResultsFixture{
		database: database, embedder: embedder, projects: searchresults.Projects,
		since: searchresults.Base.Add(searchresults.Items/2*time.Minute + 30*time.Second),
	}
	var issue, document, comment, ask, message string
	if err := database.Pool.QueryRow(context.Background(), `
		select (select key from issues where number = 1),
		       (select id::text from artifacts where slug = 'ibex-notes-1'),
		       (select id::text from comments where body = 'Okapi okapi okapi.'),
		       (select id::text from asks where question = 'Quokka quokka quokka?'),
		       (select id::text from messages where body = 'Tapir tapir tapir.')`).Scan(&issue, &document, &comment, &ask, &message); err != nil {
		t.Fatalf("read each kind's oldest item: %v", err)
	}
	fixture.oldest = map[string]string{"issue": issue, "document": document, "comment": comment, "ask": ask, "message": message}
	return fixture
}

type searchFilterTotal int

const (
	totalOpen searchFilterTotal = iota
	totalEvery
	totalNone
)

type searchFilter struct {
	name        string
	narrow      func(*searchkit.SearchParameters)
	keepsOldest bool
	total       searchFilterTotal
}

func searchKindFilters(index int) []searchFilter {
	row := func(asked ...int) searchFilter {
		var named searchkit.SearchKinds
		var names []string
		holds := false
		for _, kind := range asked {
			named |= 1 << searchResultsBuildKind(kind)
			names = append(names, searchresults.Kinds[kind].Kind)
			holds = holds || searchResultsBuildKind(kind) == searchResultsBuildKind(index)
		}
		filter := searchFilter{
			name: "kinds " + strings.Join(names, " and "),
			narrow: func(p *searchkit.SearchParameters) {
				(*searchkit.SearchParametersKindsForTest(p)) = searchkit.SearchNoKind &^ named
			},
			total: totalNone,
		}
		if holds {
			filter.keepsOldest, filter.total = true, totalEvery
		}
		return filter
	}
	next := func(by int) int { return (index + by) % len(searchresults.Kinds) }
	var filters []searchFilter
	for kind := range searchresults.Kinds {
		filters = append(filters, row(kind))
	}
	return append(filters, row(index, next(1)), row(next(1), next(2)))
}

func searchResultsBuildKind(index int) int {
	if index >= len(searchkit.SearchIndexedKinds) {
		return searchkit.SearchCommentKindForTest
	}
	return index
}

const searchGenericPlanSetting = `set local plan_cache_mode = force_generic_plan`

func searchWithoutUnkeptWindows(keep []string) string {
	owners := []string{}
	for _, item := range keep {
		switch kind, id, _ := strings.Cut(item, "/"); kind {
		case "document":
			owners = append(owners, "'"+id+"'")
		case "comment":
			owners = append(owners, "'comment/"+id+"'")
		}
	}
	return "delete from embeddings where kind in ('document_block', 'comment_block') and split_part(id, '#', 1) <> all (array[" +
		strings.Join(owners, ", ") + "]::text[])"
}

func searchKeywordCandidates(t *testing.T, ctx context.Context, database *store.Store, parameters searchkit.SearchParameters) apitest.StatementAnswer {
	t.Helper()
	(*searchkit.SearchParametersLimitForTest(&parameters)), (*searchkit.SearchParametersOffsetForTest(&parameters)) = len(searchkit.SearchIndexedKinds)*contracts.SearchKindDepth, 0
	answer := apitest.ReadStatementAnswer(t, ctx, database, searchkit.SearchStatementsKeywordForTest(mainAt4975Statements(mainKindsWithoutMessages((*searchkit.SearchParametersKindsForTest(&parameters))))),
		apitest.MainAt4975Arguments(searchkit.SearchQueryArgumentsForTest(ctx, parameters), false), searchkit.SearchScanSettingsForTest((*searchkit.SearchKeywordScanForTest), searchkit.SearchStatementBoundForAPI))
	if int64(len(answer.Items)) != answer.Reachable {
		t.Fatalf("main's keyword page of %d rows holds %d items, want all %d it reaches", (*searchkit.SearchParametersLimitForTest(&parameters)), len(answer.Items), answer.Reachable)
	}
	return answer
}

func searchKeptByKeywords(candidates apitest.StatementAnswer) []string {
	fit := map[string]int{
		"document": min(contracts.SearchKindDepth, searchkit.SearchOwnWindowDocumentWindows),
		"comment":  min(contracts.SearchKindDepth, searchkit.SearchOwnWindowCommentWindows),
	}
	var kept []string
	taken := map[string]int{}
	for _, item := range candidates.Items {
		if kind, _, _ := strings.Cut(item, "/"); (kind == "document" || kind == "comment") && taken[kind] < fit[kind] {
			taken[kind]++
			kept = append(kept, item)
		}
	}
	return kept
}

type searchReferenceRead struct {
	statement string
	arguments []any
	settings  []string
}

func readMeaningReferences(t *testing.T, ctx context.Context, database *store.Store, keep []string, reads []searchReferenceRead) []apitest.StatementAnswer {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references' transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{"set local statement_timeout = 0", apitest.SearchWithoutApproximateIndexes, searchWithoutUnkeptWindows(keep)} {
		if _, err := store.ConnForTest(tx).Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	answers := make([]apitest.StatementAnswer, len(reads))
	for index, read := range reads {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatalf("open the savepoint of reference %d: %v", index, err)
		}
		answer := apitest.StatementAnswer{Rows: []string{}}
		apitest.RunSearchStatementIn(t, ctx, savepoint, read.statement, read.arguments, read.settings, answer.Read)
		if err := store.RollbackAndRelease(ctx, savepoint); err != nil {
			t.Fatalf("end the savepoint of reference %d: %v", index, err)
		}
		answers[index] = answer
	}
	return answers
}

// TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForIssues compares the answers for the word of one
// kind with main's stored meaning statements, with DISPATCH_SEARCH_KEYWORD_LIST=one, whose wide read of every
// kind reaches the rows of the one list. It sends one meaning statement for every project and one for one
// project, and names no single kind that lacks the word: the other forms take the keyword list the same way.
// Each kind has a test of its own, since the kinds would wait for each other's locks in one database.
func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForIssues(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "issue", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForDocuments(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "document", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForComments(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "comment", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForAsks(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "ask", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForMessages(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "message", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForKeywords(t *testing.T) {
	t.Parallel()
	fixture := drainedSearchResultsFixture(t)
	for _, kind := range searchresults.Kinds {
		t.Run(kind.Kind, func(t *testing.T) {
			t.Parallel()
			searchAnswersMainsRowsOnTheOneKeywordList(t, fixture, kind.Kind, false)
		})
	}
}

func drainedSearchResultsFixture(t *testing.T) searchResultsFixture {
	t.Helper()
	fixture := newSearchResultsFixture(t)
	apitest.DrainSearchItems(t, t.Context(), fixture.database)
	return fixture
}

func searchAnswersMainsRowsOnTheOneKeywordList(t *testing.T, fixture searchResultsFixture, only string, meaningStatements bool) {
	t.Helper()
	ctx := context.Background()
	for bit, kind := range searchresults.Kinds {
		if kind.Kind != mainAt4975KindNames[bit] || bit < len(searchkit.SearchIndexedKinds) && kind.Kind != searchkit.SearchIndexedKinds[bit] {
			t.Fatalf("kind %d of the fixture is %q, but main's bit %d names %q and this build's place for it %q",
				bit, kind.Kind, bit, mainAt4975KindNames[bit], searchkit.SearchIndexedKinds[searchResultsBuildKind(bit)])
		}
	}
	every, one := "", searchresults.Projects[0]
	type answeredStatement struct {
		name       string
		meaning    bool
		projects   []string
		generic    bool
		selectText func(*searchkit.SearchStatementsForTest) string
	}
	statements := []answeredStatement{
		{"keyword", false, []string{every, one}, false,
			func(s *searchkit.SearchStatementsForTest) string { return searchkit.SearchStatementsKeywordForTest(s) }},
		{"meaningEvery", true, []string{every}, false,
			func(s *searchkit.SearchStatementsForTest) string {
				return searchkit.SearchStatementsMeaningEveryForTest(s)
			}},
		{"meaningJoined", true, []string{one}, true,
			func(s *searchkit.SearchStatementsForTest) string {
				return searchkit.SearchStatementsMeaningJoinedForTest(s)
			}},
	}
	statements = slices.DeleteFunc(statements, func(s answeredStatement) bool { return s.meaning != meaningStatements })
	index := slices.Index(mainAt4975KindNames[:], only)
	kind := searchresults.Kinds[index]
	vectors, err := fixture.embedder.Embed(ctx, []string{kind.Word}, embed.InputQuery)
	if err != nil {
		t.Fatalf("embed %q: %v", kind.Word, err)
	}
	oldest := searchkit.SearchIndexedKinds[searchResultsBuildKind(index)] + "/" + fixture.oldest[kind.Kind]
	filters := append([]searchFilter{
		{"no filter", nil, true, totalEvery},
		{"status todo", func(p *searchkit.SearchParameters) { (*searchkit.SearchParametersStatusForTest(p)) = "todo" }, true, totalOpen},
		{"author alice", func(p *searchkit.SearchParameters) { (*searchkit.SearchParametersAuthorForTest(p)) = "alice" }, true, totalOpen},
		{"updated since", func(p *searchkit.SearchParameters) {
			(*searchkit.SearchParametersSinceForTest(p)) = &fixture.since
		}, false, totalOpen},
	}, searchKindFilters(index)...)
	filters = slices.DeleteFunc(filters, func(f searchFilter) bool { return f.total == totalNone && !strings.Contains(f.name, " and ") })
	parametersOf := func(project string, filter int) searchkit.SearchParameters {
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: kind.Word, Project: project, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer, Lists: oneList})
		if narrow := filters[filter].narrow; narrow != nil {
			narrow(&parameters)
		}
		return parameters
	}
	offsetsOf := func(filter searchFilter) []int {
		if filter.total == totalNone {
			return []int{0}
		}
		return []int{0, 50}
	}
	settingsOf := func(statement int, project string) []string {
		settings := searchkit.SearchScanSettingsForTest((*searchkit.SearchKeywordScanForTest), searchkit.SearchStatementBoundForAPI)
		if statements[statement].meaning {
			settings = searchkit.SearchScanSettingsForTest((*searchkit.SearchMeaningScanForTest), searchkit.SearchStatementBoundForAPI)
		}
		if statements[statement].generic && project != every {
			settings = append(settings, searchGenericPlanSetting)
		}
		return settings
	}
	bindOf := func(statement int) func(searchkit.SearchParameters) []any {
		return func(parameters searchkit.SearchParameters) []any {
			if statements[statement].meaning {
				return searchkit.SearchMeaningQueryArgumentsForTest(ctx, parameters, vectors[0], fixture.embedder.Identity())
			}
			return searchkit.SearchQueryArgumentsForTest(ctx, parameters)
		}
	}
	type form struct {
		project string
		filter  int
	}
	type referenceKey struct {
		statement int
		form
	}
	candidates := map[form]apitest.StatementAnswer{}
	candidatesOf := func(t *testing.T, at form) apitest.StatementAnswer {
		t.Helper()
		answer, read := candidates[at]
		if !read {
			answer = searchKeywordCandidates(t, ctx, fixture.database, parametersOf(at.project, at.filter))
			candidates[at] = answer
		}
		return answer
	}
	keptOf := func(t *testing.T, at form) []string {
		t.Helper()
		return slices.Sorted(slices.Values(searchKeptByKeywords(candidatesOf(t, at))))
	}
	var cases []referenceKey
	for at, statement := range statements {
		for _, project := range statement.projects {
			for filter := range filters {
				cases = append(cases, referenceKey{at, form{project, filter}})
			}
		}
	}
	meaning := map[referenceKey]apitest.StatementAnswer{}
	reference := func(t *testing.T, key referenceKey) apitest.StatementAnswer {
		t.Helper()
		if !statements[key.statement].meaning {
			return candidatesOf(t, key.form)
		}
		if answer, read := meaning[key]; read {
			return answer
		}
		kept := keptOf(t, key.form)
		var group []referenceKey
		var reads []searchReferenceRead
		for _, other := range cases {
			statement := statements[other.statement]
			if !statement.meaning {
				continue
			}
			if _, read := meaning[other]; read || !slices.Equal(keptOf(t, other.form), kept) {
				continue
			}
			through := parametersOf(other.project, other.filter)
			(*searchkit.SearchParametersLimitForTest(&through)) = 1 << 20
			group = append(group, other)
			reads = append(reads, searchReferenceRead{
				statement: statement.selectText(mainAt4975Statements(mainKindsWithoutMessages((*searchkit.SearchParametersKindsForTest(&through))))),
				arguments: apitest.MainAt4975Arguments(bindOf(other.statement)(through), true),
				settings:  append(settingsOf(other.statement, other.project), "set local statement_timeout = 0"),
			})
		}
		for at, answer := range readMeaningReferences(t, ctx, fixture.database, kept, reads) {
			meaning[group[at]] = answer
		}
		answer, read := meaning[key]
		if !read {
			t.Fatalf("no read of main's meaning statements answered %+v, so its subtests have no reference", key)
		}
		return answer
	}
	for _, key := range cases {
		statement := statements[key.statement]
		scope := "every project"
		if key.project != every {
			scope = key.project
		}
		settings := settingsOf(key.statement, key.project)
		bind := bindOf(key.statement)
		filter := filters[key.filter]
		parameters := parametersOf(key.project, key.filter)
		live := statement.selectText(searchkit.SearchKindsStatementsOfForTest((*searchkit.SearchParametersKindsForTest(&parameters)), oneList))
		var added []string
		var addedRead bool
		for _, offset := range offsetsOf(filter) {
			t.Run(fmt.Sprintf("%s, %s, %s, offset %d", statement.name, scope, filter.name, offset), func(t *testing.T) {
				page := parameters
				(*searchkit.SearchParametersOffsetForTest(&page)) = offset
				arguments := testserver.Bm25ReadAnswered(t, ctx, fixture.database, page, bind(page))
				original := reference(t, key)
				if !addedRead {
					whole := parameters
					(*searchkit.SearchParametersLimitForTest(&whole)) = 1 << 20
					reachable := apitest.ReadStatementAnswer(t, ctx, fixture.database, live,
						testserver.Bm25ReadAnswered(t, ctx, fixture.database, whole, bind(whole)), settings)
					requireWholeAnswer(t, reachable)
					added = re9AddedIssues(t, ctx, fixture.database, reachable.Items, original.Items, (*searchkit.SearchParametersTextForTest(&parameters)))
					addedRead = true
				}
				want := original.Page(offset, (*searchkit.SearchParametersLimitForTest(&page)))
				if !statement.meaning && *searchkit.SearchParametersKindsForTest(&page) == 0 && testserver.SearchPathOf(t, fixture.database, page) == searchkit.SearchBM25WideForTest {
					want.Reachable = min(want.Total, searchkit.SearchKeywordListRows)
				}
				got := apitest.ReadStatementAnswer(t, ctx, fixture.database, live, arguments, settings)
				testserver.RequirePresentAnswer(t, ctx, fixture.database, page, got, want, added, !statement.meaning)
				switch filter.total {
				case totalEvery:
					matches := int64(searchresults.Items)
					if key.project != every {
						matches /= 2
					}
					if counted := min(matches, searchkit.SearchTotalCapForTest); got.Total != counted {
						t.Fatalf("total = %d, want %d: every one of the %d matches of %q up to the cap of %d",
							got.Total, counted, matches, kind.Word, searchkit.SearchTotalCapForTest)
					}
				case totalNone:
					if got.Total != 0 || got.Reachable != 0 || len(got.Items) != 0 {
						t.Fatalf("a search naming no kind that holds %q answered total %d, reachable %d and items %v, want none:\n%s",
							kind.Word, got.Total, got.Reachable, got.Items, strings.Join(got.Rows, "\n"))
					}
				}
				if offset == 0 && filter.keepsOldest && !slices.Contains(got.Items, oldest) {
					t.Fatalf("the first page holds no %s, the oldest item and the best match:\n%s", oldest, strings.Join(got.Rows, "\n"))
				}
			})
		}
	}
}
