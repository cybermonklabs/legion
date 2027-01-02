//go:build testhooks

package search_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// copiedKinds are the kinds that a search at a cut compares by their copies.
var copiedKinds = []string{"ask_part", "issue", "message_block"}

type copiedSearch struct {
	cutReadsCorpus
	sql    string
	scope  string
	vector []float32
}

// textsByTheirCopies is what search_texts_copied answers, written as a plain join of each text with its copy.
const textsByTheirCopies = `create function public.texts_by_their_copies(p_kind text, p_model text, p_by timestamptz, p_project text, p_query vector, p_first bigint)
	returns table (id text, covers text[], distance double precision) language sql stable as $$
	select x.id, x.covers, c.embedding <=> p_query::public.halfvec(1536)
	  from public.embeddings x
	  join public.meaning_vectors c on c.project_key = x.project_key and c.kind = x.kind and c.id = x.id and c.model = x.model
	 where x.kind = p_kind and x.model = p_model and x.embedded_at <= p_by and (p_project is null or x.project_key = p_project)
	   and (c.embedding <=> p_query::public.halfvec(1536)) < 'NaN'
	 order by 3, x.id
	 limit p_first
	$$`

func newCopiedSearch(t *testing.T) *copiedSearch {
	t.Helper()
	var database string
	t.Cleanup(func() { untilDropped(t, database) })
	built := newCutReadsCorpus(t, cutScenarioCounts, cutReadsCorpusOptions{unindexed: true})
	if err := built.database.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, built.database, "the join of each text with its copy", textsByTheirCopies)
	sql, err := asof.Bind(searchkit.SearchAsOfMeaningQueryForTest(store.TextVersions{Cut: built.cut.Time()}, false, 0), built.cut)
	if err != nil {
		t.Fatal(err)
	}
	return &copiedSearch{cutReadsCorpus: built, sql: sql, vector: apitest.QueryVector()}
}

func untilDropped(t *testing.T, database string) {
	t.Helper()
	if database == "" {
		return
	}
	ctx, cancel := testdb.DropContext(t)
	defer cancel()
	server, err := testdb.Connect(ctx, storetest.DatabaseURLEnv, os.Getenv(storetest.DatabaseURLEnv))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(ctx) }()
	testwait.Eventually(t, "the test's database to be dropped, which the next test's needs the room of", func() bool {
		var stands bool
		if err := server.QueryRow(ctx, `select exists (select from pg_database where datname = $1)`, database).Scan(&stands); err != nil {
			t.Fatal(err)
		}
		return !stands
	})
}

func (s *copiedSearch) arguments(t *testing.T, limit int) []any {
	t.Helper()
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Project: s.scope, Limit: limit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	return searchkit.SearchMeaningQueryArgumentsForTest(asof.WithCut(t.Context(), s.cut), parameters, s.vector, (&apitest.FakeEmbedder{}).Identity())
}

func (s *copiedSearch) rows(t *testing.T, sql string, limit int) []string {
	t.Helper()
	return apitest.ReadStatementAnswer(t, t.Context(), s.database, sql, s.arguments(t, limit), searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, time.Minute)).Rows
}

// answersAsTheCopies tells whether sql answers the rows of the search in which each comparison by the
// copies is the plain join textsByTheirCopies.
func (s *copiedSearch) answersAsTheCopies(t *testing.T, sql string, limit int) bool {
	t.Helper()
	const copied = "public.search_texts_copied("
	if !strings.Contains(s.sql, copied) {
		t.Fatalf("the search calls no %s", copied)
	}
	want := s.rows(t, strings.ReplaceAll(s.sql, copied, "public.texts_by_their_copies("), limit)
	if len(want) == 0 {
		t.Fatal("the search finds nothing")
	}
	return slices.Equal(s.rows(t, sql, limit), want)
}

const nearestOfEachKind = `with near as (
	select c.kind, c.id, c.project_key, row_number() over (partition by c.kind order by c.embedding <=> $1::vector::halfvec(1536), c.id) as place
	  from public.meaning_vectors c where c.kind = any($2))
	`

// faultsOfCopies stand among the nearest texts of each kind. without takes from search_texts_copied the
// one rule that stands against the fault.
var faultsOfCopies = []struct{ name, plant, rule, without string }{
	{
		"texts have no copy",
		`delete from public.meaning_vectors c using near where near.place between 11 and 14 and c.kind = near.kind and c.id = near.id`,
		`coalesce(v.distance, 'NaN')`, `coalesce(v.distance, 0)`,
	},
	{
		"copies that hold the query stand in a project that their texts left",
		`update public.meaning_vectors c set embedding = $1::vector::halfvec(1536), project_key = 'OLDPRJ' from near
			 where near.place between 21 and 24 and c.kind = near.kind and c.id = near.id and c.project_key = near.project_key`,
		` and v.project_key = x.project_key`, ``,
	},
	{
		"copies that hold the query are of another model",
		`update public.meaning_vectors c set embedding = $1::vector::halfvec(1536), model = 'another' from near
			 where near.place between 41 and 42 and c.kind = near.kind and c.id = near.id and c.project_key = near.project_key`,
		`c.model = p_model`, `true`,
	},
}

func (s *copiedSearch) function(t *testing.T) string {
	t.Helper()
	var function string
	if err := s.database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(p.oid) from pg_proc p where p.proname = 'search_texts_copied'`).Scan(&function); err != nil {
		t.Fatal(err)
	}
	return function
}

func replacedOnce(t *testing.T, text, old, by string) string {
	t.Helper()
	if count := strings.Count(text, old); count != 1 {
		t.Fatalf("the text holds %q %d times, want once:\n%s", old, count, text)
	}
	return strings.Replace(text, old, by, 1)
}

// TestASearchAtACutAnswersByTheCopiesOfItsTexts: a search at a cut answers as the plain join of each text
// with its copy, where a text has no copy, where a copy stands in a project that its text left, and where
// a copy is of another model. Each control takes from search_texts_copied the one rule that stands
// against its fault.
func TestASearchAtACutAnswersByTheCopiesOfItsTexts(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	const limit = 200
	if !s.answersAsTheCopies(t, s.sql, limit) {
		t.Fatal("with a copy of every text, the search answers other rows than the join of each text with its copy")
	}
	function, query := s.function(t), embed.Literal(s.vector)
	for _, fault := range faultsOfCopies {
		apitest.SeedExec(t, s.database, fault.name, nearestOfEachKind+fault.plant, query, copiedKinds)
		if !s.answersAsTheCopies(t, s.sql, limit) {
			t.Errorf("where %s, the search answers other rows than the join of each text with its copy", fault.name)
		}
		apitest.SeedExec(t, s.database, "the control", replacedOnce(t, function, fault.rule, fault.without))
		if s.answersAsTheCopies(t, s.sql, limit) {
			t.Errorf("where %s, the control without %q answers the same rows, so the fault shows nothing", fault.name, fault.rule)
		}
		apitest.SeedExec(t, s.database, "the function again", function)
	}
}

// TestASearchAtACutByTheCopiesAnswersNoTextWithoutADistance: of each kind the 50 nearest copies keep their
// vectors and every other copy has the zero vector, which has no distance. The function leaves those texts
// out, and none would pass the floor, since PostgreSQL ranks a distance that is not a number above every
// number. The control has neither rule.
func TestASearchAtACutByTheCopiesAnswersNoTextWithoutADistance(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	apitest.SeedExec(t, s.database, "copies with the zero vector", `
		update public.meaning_vectors v set embedding = array_fill(0::real, array[1536])::halfvec(1536)
		  from (select kind, id, project_key, row_number() over (partition by kind order by embedding <=> $1::vector::halfvec(1536), id) as place
		          from public.meaning_vectors where kind = any($2)) n
		 where v.kind = n.kind and v.id = n.id and v.project_key = n.project_key and n.place > 50`, embed.Literal(s.vector), copiedKinds)
	const limit = 100
	if !s.answersAsTheCopies(t, s.sql, limit) {
		t.Error("where most copies have no distance, the search answers other rows than the join of each text with its copy")
	}
	apitest.SeedExec(t, s.database, "the control", replacedOnce(t, s.function(t), `where compared.distance < 'NaN'`, ""))
	if s.answersAsTheCopies(t, replacedInEachArm(t, s.sql, "where t.distance <= 1 - $10::float8", "where true or t.distance <= 1 - $10::float8"), limit) {
		t.Error("the control without either rule answers the same rows, so the copies show nothing")
	}
}

func (s *copiedSearch) readsFirst(t *testing.T, texts string) string {
	t.Helper()
	sql := s.sql
	for _, first := range []string{searchkit.SearchCopiedTextsForTest, searchkit.SearchCopiedIssuesForTest} {
		for _, place := range []string{"$9::vector, %) n", "f.place = %)", "offset %)"} {
			old := strings.Replace(place, "%", first, 1)
			if !strings.Contains(sql, old) {
				t.Fatalf("the search holds no %q", old)
			}
			sql = strings.ReplaceAll(sql, old, strings.Replace(place, "%", texts, 1))
		}
	}
	return sql
}

// TestASearchAtACutGoesOnPastTheFirstOfItsCopies: where the first copies give too few texts, the search goes
// on with the next copy. The control leaves out five of them.
func TestASearchAtACutGoesOnPastTheFirstOfItsCopies(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	const limit = 200
	sql := s.readsFirst(t, "40")
	if !s.answersAsTheCopies(t, sql, limit) {
		t.Error("a search that reads 40 copies of each kind first answers other rows than the join of each text with its copy")
	}
	if s.answersAsTheCopies(t, strings.ReplaceAll(sql, "offset 40)", "offset 45)"), limit) {
		t.Error("a search that passes over five copies answers the same rows, so the texts show nothing")
	}
}

// TestASearchAtACutLooksAtNoTextUnderTheFloor: where few texts stand over the floor, the search looks at
// those alone. The control looks past them.
func TestASearchAtACutLooksAtNoTextUnderTheFloor(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	catalog := newPlanIndexCatalog(s.database)
	looks := func(sql string, arguments []any) map[string]float64 {
		t.Helper()
		looked := map[string]float64{}
		tree := apitest.NewSearchPlanTree(t, searchPlanAtTheCut(t, s.database, explaintest.Statement{SQL: sql, Args: arguments}, *searchkit.SearchMeaningScanForTest, "analyze, verbose, timing off"))
		arms, found := tree.MeaningArms(t, catalog)
		if !found {
			t.Fatal("the plan holds no arms")
		}
		for kind, nodes := range arms {
			for _, at := range nodes {
				if node := tree.Nodes[at]; looksAtTexts(node) {
					looked[kind] += node.Rows * node.Loops
				}
			}
		}
		return looked
	}
	const few = 40
	arguments := s.arguments(t, 20)
	past := looks(replacedInEachArm(t, s.sql, "where t.distance <= 1 - $10::float8", "where t.distance <= 2 + 1 - $10::float8"), arguments)
	for _, kind := range copiedKinds {
		var floor, over float64
		if err := s.database.Pool.QueryRow(t.Context(), `
			with n as (select distance from public.texts_by_their_copies($1, $2, $3, null, $4::vector, null)),
			     floor as (select distance from n order by distance offset $5 - 1 limit 1)
			select 1 - (floor.distance + 1e-9), (select count(*) from n where n.distance <= floor.distance + 2e-9) from floor`,
			kind, (&apitest.FakeEmbedder{}).Identity(), s.cut.Time(), embed.Literal(s.vector), few).Scan(&floor, &over); err != nil {
			t.Fatal(err)
		}
		arguments := slices.Clone(arguments)
		arguments[9] = floor
		looked := looks(s.sql, arguments)
		if looked[kind] < few || looked[kind] > over {
			t.Errorf("the search looks at %.0f texts of %s, want the %d over the floor and at most the %.0f at it", looked[kind], kind, few, over)
		}
		if past[kind] <= over {
			t.Errorf("with the floor open the search looks at %.0f texts of %s, want more than %.0f", past[kind], kind, over)
		}
	}
}

func looksAtTexts(node explaintest.Node) bool {
	return node.Type == "CTE Scan" && node.CTE == "texts" && cutReadsWalkLevel.MatchString(node.Alias)
}

func replacedInEachArm(t *testing.T, text, old, by string) string {
	t.Helper()
	if count := strings.Count(text, old); count != len(copiedKinds) {
		t.Fatalf("the text holds %q %d times, want once for each of %v", old, count, copiedKinds)
	}
	return strings.ReplaceAll(text, old, by)
}

// TestASearchAtACutReadsTheStoredTextsOfTheMessagesEditedSinceAlone: a search by meaning finds a message whose
// text is the one of the cut. Where neither an edit nor a stored version is later than the cut, no stored text
// is read for it. The second of two edits to one text can have begun before the first: it is the message's
// edit, and no version is stored for it, so the version of the text starts later than the edit. A later edit
// can have no version yet. No reader finds a message with no stored version.
func TestASearchAtACutReadsTheStoredTextsOfTheMessagesEditedSinceAlone(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	everyProject, oneProject := apitest.EveryProjectViewer, model.Viewer{Restricted: true, Sees: []string{s.project}}
	arguments := func(viewer model.Viewer) []any {
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "unheardword", Limit: 100,
			Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: viewer})
		return searchkit.SearchMeaningQueryArgumentsForTest(asof.WithCut(t.Context(), s.cut), parameters, s.vector, (&apitest.FakeEmbedder{}).Identity())
	}
	messages := func(sql string, viewer model.Viewer) []string {
		t.Helper()
		var found []string
		for _, item := range apitest.ReadStatementAnswer(t, t.Context(), s.database, sql, arguments(viewer), searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, time.Minute)).Items {
			if id, ok := strings.CutPrefix(item, "message/"); ok {
				found = append(found, id)
			}
		}
		return found
	}
	nearest := messages(s.sql, oneProject)
	if len(nearest) < 7 {
		t.Fatalf("the reader of %s finds %d messages, want seven to change", s.project, len(nearest))
	}
	changed, restored, earlier, crossed, unread, unstored, untouched := nearest[0], nearest[1], nearest[2], nearest[3], nearest[4], nearest[5], nearest[6]
	const edit = `with edited as (
			update public.messages set body = body || $2, edited_at = $3 where id = $1::uuid returning id::text as id, body, edited_at)
		insert into public.search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq + 1, $4, edited.body, v.body_from, v.search
		  from edited join lateral (select * from public.search_text_versions v where v.kind = 'message' and v.id = edited.id order by v.event_seq desc limit 1) v on true`
	after := s.cut.Time().Add(time.Hour)
	apitest.SeedExec(t, s.database, "another text since", edit, changed, " again", after, after)
	apitest.SeedExec(t, s.database, "an edit since that left the text", edit, restored, "", after, after)
	apitest.SeedExec(t, s.database, "an edit at the cut", edit, earlier, "", s.cut.Time(), s.cut.Time())
	apitest.SeedExec(t, s.database, "two edits to one text, of which the second began at the cut and the first since", edit, crossed, " again", s.cut.Time(), after)
	apitest.SeedExec(t, s.database, "another text since, with no version yet", `update public.messages set body = body || ' again', edited_at = $2 where id = $1::uuid`, unread, after)
	apitest.SeedExec(t, s.database, "no stored version", `delete from public.search_text_versions where kind = 'message' and id = $1`, unstored)

	finds := func(sql string, viewer model.Viewer) string {
		t.Helper()
		found := messages(sql, viewer)
		var names []string
		for _, message := range []struct{ name, id string }{{"changed", changed}, {"restored", restored}, {"earlier", earlier}, {"crossed", crossed}, {"unread", unread}, {"unstored", unstored}, {"untouched", untouched}} {
			if slices.Contains(found, message.id) {
				names = append(names, message.name)
			}
		}
		return strings.Join(names, " ")
	}
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
	}{{"who sees every project", everyProject}, {"who sees one project", oneProject}} {
		if found := finds(s.sql, reader.viewer); found != "restored earlier untouched" {
			t.Errorf("a reader %s finds the messages %q, want those whose stored text at the cut is today's", reader.name, found)
		}
	}
	const newest = "(select max(n.started_at) from public.search_text_versions n where n.kind = 'message' and n.id = m.id::text) <="
	for _, control := range []struct{ old, by, want string }{
		{"case when coalesce(m.edited_at, m.created_at) <=", "case when m.created_at <=", "restored earlier unread untouched"},
		{newest, strings.Replace(newest, "max", "min", 1), "restored earlier crossed untouched"},
		{newest, "coalesce(" + strings.Replace(newest, ") <=", "), '-infinity') <=", 1), "restored earlier unstored untouched"},
	} {
		if found := finds(replacedOnce(t, s.sql, control.old, control.by), everyProject); found != control.want {
			t.Errorf("with %q in place of %q the search finds the messages %q, want %q", control.by, control.old, found, control.want)
		}
	}

	var texts float64
	if err := s.database.Pool.QueryRow(t.Context(), `select count(*) from public.embeddings where kind = 'message_block' and split_part(split_part(id, '#', 1), '/', 2) = any($1)`,
		[]string{changed, restored, crossed, unread, unstored}).Scan(&texts); err != nil {
		t.Fatal(err)
	}
	stored := func(sql string) (read float64) {
		t.Helper()
		for _, node := range explaintest.Nodes(t, searchPlanAtTheCut(t, s.database, explaintest.Statement{SQL: sql, Args: arguments(everyProject)}, *searchkit.SearchMeaningScanForTest, "analyze, verbose, timing off")) {
			if node.Relation == "search_text_versions" && node.Type != "Index Only Scan" && strings.Contains(node.IndexCond, "'message'") {
				read += node.Loops
			}
		}
		return read
	}
	if read := stored(s.sql); read < 5 || read > texts {
		t.Errorf("the search reads the stored text for %.0f texts of messages, want it for the five whose row does not tell it and for no more than their %.0f", read, texts)
	}
	const since = "case when coalesce(m.edited_at, m.created_at) <="
	if read := stored(replacedOnce(t, s.sql, since, strings.Replace(since, "when", "when false and", 1))); read <= texts {
		t.Errorf("a search that reads the stored text of every message reads %.0f, want more than %.0f", read, texts)
	}
}

// TestTheComparisonByTheCopiesCarriesNoVectorIntoItsJoin: the join takes a distance for each copy and no
// vector, which a hash of the copies would hold for each of them. The control joins the bare distance, which
// PostgreSQL works out above the join.
func TestTheComparisonByTheCopiesCarriesNoVectorIntoItsJoin(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	apitest.SeedExec(t, s.database, "how wide each column is", `analyze public.meaning_vectors`)
	_, query, begun := strings.Cut(s.function(t), "return query")
	query, _, ended := strings.Cut(query, ";")
	if !begun || !ended {
		t.Fatal("search_texts_copied answers no single query")
	}
	query = strings.NewReplacer("p_kind", "$1", "p_model", "$2", "p_by", "$3::timestamptz", "p_project", "$4::text", "p_query", "$5::vector",
		"v_query", "$5::vector::halfvec(1536)", "v_partitions", "array(select h.inhrelid from pg_catalog.pg_inherits h where h.inhparent = 'public.meaning_vectors'::regclass)", "p_first", "6000").Replace(query)
	for _, kind := range copiedKinds {
		widest := func(query string) int {
			t.Helper()
			plan := searchPlanAtTheCut(t, s.database, explaintest.Statement{SQL: query, Args: []any{kind, (&apitest.FakeEmbedder{}).Identity(), s.cut.Time(), nil, embed.Literal(s.vector)}},
				[]string{"set local enable_indexscan = off"}, "costs")
			width := widestRowOfTheCopies(t, plan)
			if width == 0 {
				t.Fatalf("the comparison of %s reads no copy:\n%s", kind, explaintest.Outline(t, plan))
			}
			return width
		}
		if width := widest(query); width > 200 {
			t.Errorf("the join takes rows of %d bytes from the copies of %s, want no vector in them", width, kind)
		}
		if width := widest(replacedOnce(t, query, "coalesce(coalesce(c.item_vector, c.embedding) <=> $5::vector::halfvec(1536), 'NaN')", "c.item_vector <=> $5::vector::halfvec(1536)")); width < 1000 {
			t.Errorf("the control's join takes rows of %d bytes from the copies of %s, want the vectors in them", width, kind)
		}
	}
}

func widestRowOfTheCopies(t *testing.T, plan json.RawMessage) int {
	t.Helper()
	widest := 0
	for queue := []json.RawMessage{plan}; len(queue) > 0; queue = queue[1:] {
		var node struct {
			Relation string `json:"Relation Name"`
			Width    int    `json:"Plan Width"`
			Plans    []json.RawMessage
		}
		if err := json.Unmarshal(queue[0], &node); err != nil {
			t.Fatalf("read a node of the plan: %v", err)
		}
		if strings.HasPrefix(node.Relation, "meaning_vectors") {
			widest = max(widest, node.Width)
		}
		queue = append(queue, node.Plans...)
	}
	return widest
}
