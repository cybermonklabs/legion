//go:build testhooks

package search_test

import (
	"encoding/json"
	"fmt"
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
<<<<<<< 67fb0b2af7dedd700c861a896af9c729b438a8ed
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
=======
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
>>>>>>> refs/scratch/main28
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// copiedKinds are the kinds that a search at a cut compares by their copies, in the order of the fill.
var copiedKinds = []string{"ask_part", "issue", "message_block"}

type copiedSearch struct {
	cutReadsCorpus
	sql    string
	scope  string
	vector []float32
}

func newCopiedSearch(t *testing.T) *copiedSearch {
	t.Helper()
	var database string
	t.Cleanup(func() { untilDropped(t, database) })
	built := newCutReadsCorpus(t, cutScenarioCounts, cutReadsCorpusOptions{unindexed: true})
	if err := built.database.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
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

// ofOneProject is the search of the corpus's largest project alone.
func (s *copiedSearch) ofOneProject(t *testing.T) *copiedSearch {
	t.Helper()
	sql, err := asof.Bind(searchkit.SearchAsOfMeaningScopedQueryForTest(store.TextVersions{Cut: s.cut.Time()}, false, 0), s.cut)
	if err != nil {
		t.Fatal(err)
	}
	return &copiedSearch{cutReadsCorpus: s.cutReadsCorpus, sql: sql, scope: s.project, vector: s.vector}
}

func (s *copiedSearch) arguments(t *testing.T, limit int) []any {
	t.Helper()
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: searchAtCutQuery, Project: s.scope, Limit: limit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	return searchkit.SearchMeaningQueryArgumentsForTest(asof.WithCut(t.Context(), s.cut), parameters, s.vector, (&apitest.FakeEmbedder{}).Identity())
}

func (s *copiedSearch) fillStandsAt(t *testing.T, kind string, done bool) {
	t.Helper()
	apitest.SeedExec(t, s.database, "how far the fill is", `update public.meaning_vectors_fill set done = $1, kind = $2, id = ''`, done, kind)
}

// answersTheSame tells whether a search with the copies of every kind made answers the rows of a search
// with none of them made.
func (s *copiedSearch) answersTheSame(t *testing.T, sql string, limit int) bool {
	t.Helper()
	var answers [2][]string
	for at, done := range []bool{false, true} {
		s.fillStandsAt(t, copiedKinds[0], done)
		answers[at] = apitest.ReadStatementAnswer(t, t.Context(), s.database, sql, s.arguments(t, limit), searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, time.Minute)).Rows
	}
	if len(answers[0]) == 0 {
		t.Fatal("the search finds nothing")
	}
	return slices.Equal(answers[0], answers[1])
}

const nearestOfEachKind = `with near as (
	select e.kind, e.id, e.project_key, row_number() over (partition by e.kind order by e.embedding <=> $1::vector, e.id) as place
	  from public.embeddings e where e.kind = any($3) and e.embedding is not null),
	far as (select $2::vector::halfvec(1536) as embedding)
	`

// faultsOfCopies stand among the nearest texts of each kind. without takes from search_texts_copied the
// one rule that stands against the fault.
var faultsOfCopies = []struct{ name, plant, rule, without string }{
	{
		"texts have no copy",
		`delete from public.meaning_vectors c using near where near.place between 11 and 14 and c.kind = near.kind and c.id = near.id`,
		`else (x.embedding <=> p_query) + 0 end`, `else 'NaN' end`,
	},
	{
		"copies with other vectors stand in a project that the texts left",
		`update public.meaning_vectors c set embedding = (select embedding from far), project_key = 'OLDPRJ' from near
			 where near.place between 21 and 24 and c.kind = near.kind and c.id = near.id and c.project_key = near.project_key`,
		` and v.project_key = x.project_key`, ``,
	},
	{
		"old copies wait for their repair",
		`, old as (
			update public.meaning_vectors c set embedding = (select embedding from far) from near
			 where near.place between 31 and 32 and c.kind = near.kind and c.id = near.id and c.project_key = near.project_key returning c.kind, split_part(c.id, '#', 1) as owner)
			insert into public.meaning_vectors_owner_repairs (kind, owner_id) select distinct kind, owner from old on conflict do nothing`,
		`hashtextextended(split_part(c.id, '#', 1), 0) <> all (v_queued)`, `true`,
	},
	{
		"copies are of another model",
		`update public.meaning_vectors c set embedding = (select embedding from far), model = 'another' from near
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

func TestASearchAtACutByTheCopiesAnswersAsByEveryFullVector(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	const limit = 200
	if !s.answersTheSame(t, s.sql, limit) {
		t.Fatal("with a right copy of every text, a search by the copies answers other rows")
	}
	function, query, opposite := s.function(t), embed.Literal(s.vector), embed.Literal(apitest.AngledVector(-1, 2))
	for _, fault := range faultsOfCopies {
		apitest.SeedExec(t, s.database, fault.name, nearestOfEachKind+fault.plant, query, opposite, copiedKinds)
		if !s.answersTheSame(t, s.sql, limit) {
			t.Errorf("where %s, a search by the copies answers other rows", fault.name)
		}
		apitest.SeedExec(t, s.database, "the control", replacedOnce(t, function, fault.rule, fault.without))
		if s.answersTheSame(t, s.sql, limit) {
			t.Errorf("where %s, the control without %q answers the same rows, so the fault shows nothing", fault.name, fault.rule)
		}
		apitest.SeedExec(t, s.database, "the function again", function)
	}
}

// TestASearchAtACutByTheCopiesAnswersTheSameWhileAProjectsVectorsMove: each project of the corpus has a
// partition of its own. While the vectors of one move (store.EnsureMeaningVectorPartitions), a part of them
// stands in the default partition and the rest in no partition. The control takes no vector of embeddings for
// a text without a copy.
func TestASearchAtACutByTheCopiesAnswersTheSameWhileAProjectsVectorsMove(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	searches := []struct {
		name string
		*copiedSearch
	}{{"every project", s}, {"the project", s.ofOneProject(t)}}
	const limit = 200
	for _, search := range searches {
		if !search.answersTheSame(t, search.sql, limit) {
			t.Errorf("where each project has its partition, a search of %s by the copies answers other rows", search.name)
		}
	}
	var part, columns string
	if err := s.database.Pool.QueryRow(t.Context(), `
		select p.part::text, (select string_agg(quote_ident(a.attname), ', ') from pg_attribute a
		                       where a.attrelid = p.part and a.attnum > 0 and not a.attisdropped and a.attgenerated = '')
		  from (select c.tableoid::regclass as part from public.meaning_vectors c where c.project_key = $1 limit 1) p`, s.project).Scan(&part, &columns); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, s.database, "the project's partition taken out", "alter table public.meaning_vectors detach partition "+part)
	apitest.SeedExec(t, s.database, "half of the project's vectors in the default partition, the rest in none",
		"insert into public.meaning_vectors ("+columns+") select "+columns+" from "+part+" where hashtext(id) % 2 = 0")
	var moved, missing int
	if err := s.database.Pool.QueryRow(t.Context(), `
		select count(c.id) filter (where c.tableoid = 'public.meaning_vectors_default'::regclass), count(*) filter (where c.id is null)
		  from public.embeddings e left join public.meaning_vectors c on c.project_key = e.project_key and c.kind = e.kind and c.id = e.id
		 where e.project_key = $1 and e.kind = any($2)`, s.project, copiedKinds).Scan(&moved, &missing); err != nil {
		t.Fatal(err)
	}
	if moved == 0 || missing == 0 {
		t.Fatalf("%d copies of the project stand in the default partition and %d are missing, want some of each", moved, missing)
	}
	function := s.function(t)
	for _, search := range searches {
		if !search.answersTheSame(t, search.sql, limit) {
			t.Errorf("while the project's vectors move, a search of %s by the copies answers other rows", search.name)
		}
		apitest.SeedExec(t, s.database, "the control", replacedOnce(t, function, `else (x.embedding <=> p_query) + 0 end`, `else 'NaN' end`))
		if search.answersTheSame(t, search.sql, limit) {
			t.Errorf("while the project's vectors move, the control of a search of %s answers the same rows, so the move shows nothing", search.name)
		}
		apitest.SeedExec(t, s.database, "the function again", function)
	}
}

// TestASearchAtACutTellsTheOrderThatTheCopiesCannot: the texts of each kind stand at nearly one distance
// from the query, each in a direction of its own, so the copies tell their order wrongly. The control
// allows for no error of a copy.
func TestASearchAtACutTellsTheOrderThatTheCopiesCannot(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	s.textsStandNearlyAt(t, "0.9")
	const limit = 100
	if !s.answersTheSame(t, s.sql, limit) {
		t.Error("where the copies tell the order of the texts wrongly, a search by them answers other rows")
	}
	if margin := searchkit.SearchCopiedMarginForTest; s.answersTheSame(t, strings.ReplaceAll(s.sql, margin, "0"), limit) {
		t.Errorf("without the margin of %s the search answers the same rows, so the texts show nothing", margin)
	}
}

// TestASearchAtACutByTheCopiesAnswersNoTextWithoutADistance: of each kind the 50 nearest texts keep their vectors and
// every other text has the zero vector, which has no distance. The function leaves those texts out, and none would pass
// the floor, since PostgreSQL ranks a distance that is not a number above every number. The control has neither rule.
func TestASearchAtACutByTheCopiesAnswersNoTextWithoutADistance(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	setTableTriggers(t, t.Context(), s.database, "embeddings", "disable", cutReadsMirrorTriggers...)
	for _, table := range []struct{ name, vector string }{{"embeddings", "vector"}, {"meaning_vectors", "halfvec(1536)"}} {
		apitest.SeedExec(t, s.database, "texts with the zero vector in "+table.name, `
			update public.`+table.name+` v set embedding = array_fill(0::real, array[1536])::`+table.vector+`
			  from (select kind, id, row_number() over (partition by kind order by embedding <=> $1::`+table.vector+`, id) as place
			          from public.`+table.name+` where kind = any($2)) n
			 where v.kind = n.kind and v.id = n.id and n.place > 50`, embed.Literal(s.vector), copiedKinds)
	}
	const limit = 100
	if !s.answersTheSame(t, s.sql, limit) {
		t.Error("where most texts have no distance, a search by the copies answers other rows")
	}
	apitest.SeedExec(t, s.database, "the control", replacedOnce(t, s.function(t), `where compared.distance < 'NaN'`, ""))
	if s.answersTheSame(t, replacedInEachArm(t, s.sql, "where t.distance <= (select copies.floor", "where true or t.distance <= (select copies.floor"), limit) {
		t.Error("the control without either rule answers the same rows, so the texts show nothing")
	}
}

const copiedOwner = `split_part(split_part(%s.id, '#', 1), '/', case %[1]s.kind when 'issue' then 1 else 2 end)`

func (s *copiedSearch) textsStandNearlyAt(t *testing.T, toward string) {
	t.Helper()
	setTableTriggers(t, t.Context(), s.database, "embeddings", "disable", cutReadsMirrorTriggers...)
	apitest.SeedExec(t, s.database, "texts at nearly one distance", `
		update public.embeddings e set embedding = ('[' || `+toward+` - n.place * 2e-7 || ',0,' || 0.43 * cos(n.turn) || ',' || 0.43 * sin(n.turn) || repeat(',0', 1532) || ']')::vector
		  from (select x.kind, x.id, dense_rank() over (partition by x.kind order by md5(`+fmt.Sprintf(copiedOwner, "x")+`)) as place,
		               ('x' || substr(md5('turn' || x.id), 1, 7))::bit(28)::int / 268435456.0 * pi() / 2 as turn
		          from public.embeddings x where x.kind = any($1)) n
		 where e.kind = n.kind and e.id = n.id`, copiedKinds)
	apitest.SeedExec(t, s.database, "their copies", `
		update public.meaning_vectors c set embedding = e.embedding::halfvec(1536)
		  from public.embeddings e where e.kind = c.kind and e.id = c.id and c.kind = any($1)`, copiedKinds)
}

func (s *copiedSearch) readsFirst(t *testing.T, texts string) string {
	t.Helper()
	sql := s.sql
	for _, first := range []string{searchkit.SearchCopiedTextsForTest, searchkit.SearchCopiedIssuesForTest} {
		for _, place := range []string{"$9::vector, %) n", "f.place = %)", "offset %\n"} {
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
	if !s.answersTheSame(t, sql, limit) {
		t.Error("a search that reads 40 copies of each kind first answers other rows than one that compares every full vector")
	}
	if s.answersTheSame(t, strings.ReplaceAll(sql, "offset 40\n", "offset 45\n"), limit) {
		t.Error("a search that passes over five copies answers the same rows, so the texts show nothing")
	}
}

// TestASearchAtACutCountsItsBestAmongTheItemsThatItsReaderMaySee: of the 120 nearest items of a kind 80 are for
// their author alone, and 20 have no row of graph_nodes, which hides nothing. The best are counted without the
// hidden ones, so that each of them takes its exact distance. The control counts the hidden ones too, and then
// the copies order the texts behind the 120. The last texts that the search keeps stand farther away again, since
// it reads the exact distance of each text near its last one.
func TestASearchAtACutCountsItsBestAmongTheItemsThatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	facts.LetRowsDiffer(t, s.database.Pool)
	s.textsStandNearlyAt(t, "case when n.place <= 120 then 0.9 when n.place <= 250 then 0.84 else 0.78 end")
	cutReadsWriteNodes(t, s.database, func() {
		apitest.SeedExec(t, s.database, "items for their author alone", `
			insert into public.graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select near.kind, near.id, near.kind, case when near.place % 6 = 5 then 'project' else 'author' end, 'live', now(), '{"kind": "user", "id": "mallory"}', 0
			  from (select distinct case x.kind when 'ask_part' then 'ask' when 'message_block' then 'message' else 'issue' end as kind, `+fmt.Sprintf(copiedOwner, "x")+` as id,
			               dense_rank() over (partition by x.kind order by md5(`+fmt.Sprintf(copiedOwner, "x")+`)) as place
			          from public.embeddings x where x.kind = any($1)) near
			 where near.place <= 120 and near.place % 6 > 0
			on conflict (kind, id) do update set visibility = excluded.visibility, made_by = excluded.made_by`, copiedKinds)
	})
	const limit = 300
	if !s.answersTheSame(t, s.sql, limit) {
		t.Error("where some of the nearest items are hidden and some have no node, a search by the copies answers other rows")
	}
	if s.answersTheSame(t, replacedInEachArm(t, s.sql, "from found f group by f.item", "from tested f group by f.item"), limit) {
		t.Error("a search that counts hidden items among its best answers the same rows, so the items show nothing")
	}
}

// TestASearchAtACutReadsFewExactDistancesAndLooksAtNoTextUnderTheFloor: the exact distance is read for the
// nearest items, and for the texts near the last one and near the floor. The first control reads it for every
// text that the search keeps. An issue has one text, so each issue that is kept is one of the nearest items.
// Where few texts stand over the floor, the search looks at those alone, and the second control looks past them.
func TestASearchAtACutReadsFewExactDistancesAndLooksAtNoTextUnderTheFloor(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	s.fillStandsAt(t, copiedKinds[0], true)
	catalog := newPlanIndexCatalog(s.database)
	work := func(sql string, arguments []any) (looks, exact map[string]float64) {
		t.Helper()
		looks, exact = map[string]float64{}, map[string]float64{}
		tree := apitest.NewSearchPlanTree(t, searchPlanAtTheCut(t, s.database, explaintest.Statement{SQL: sql, Args: arguments}, *searchkit.SearchMeaningScanForTest, "analyze, verbose, timing off"))
		arms, found := tree.MeaningArms(t, catalog)
		if !found {
			t.Fatal("the plan holds no arms")
		}
		for kind, nodes := range arms {
			for _, at := range nodes {
				switch node := tree.Nodes[at]; {
				case looksAtTexts(node):
					looks[kind] += node.Rows * node.Loops
				case node.Relation == "embeddings" && strings.HasPrefix(node.Alias, "x"):
					exact[kind] += node.Loops
				}
			}
		}
		return looks, exact
	}
	arguments := s.arguments(t, 20)
	looks, exact := work(s.sql, arguments)
	_, every := work(replacedInEachArm(t, s.sql, "or f.distance > best.distance", "or false and f.distance > best.distance"), arguments)
	t.Logf("the search looks at %v texts and reads %v exact distances, and %v of every kept text", looks, exact, every)
	for _, kind := range copiedKinds {
		most := every[kind] / 2
		if kind == "issue" {
			most = every[kind]
		}
		if exact[kind] == 0 || exact[kind] > most {
			t.Errorf("the search reads the exact distance of %.0f texts of %s, want some and at most %.0f of the %.0f that it keeps", exact[kind], kind, most, every[kind])
		}
	}

	const few = 40
	past, _ := work(replacedInEachArm(t, s.sql, "where t.distance <= (select copies.floor", "where t.distance <= 2 + (select copies.floor"), arguments)
	for _, kind := range copiedKinds {
		var floor, over float64
		if err := s.database.Pool.QueryRow(t.Context(), `
			with n as (select distance from public.search_texts_nearest($1, $2, $3, null, $4::vector)),
			     floor as (select distance from n order by distance offset $5 - 1 limit 1)
			select 1 - floor.distance, (select count(*) from n where n.distance <= floor.distance + 2 * $6::text::float8) from floor`,
			kind, (&apitest.FakeEmbedder{}).Identity(), s.cut.Time(), embed.Literal(s.vector), few, searchkit.SearchCopiedMarginForTest).Scan(&floor, &over); err != nil {
			t.Fatal(err)
		}
		arguments := slices.Clone(arguments)
		arguments[9] = floor
		looks, _ := work(s.sql, arguments)
		if looks[kind] < few || looks[kind] > over {
			t.Errorf("the search looks at %.0f texts of %s, want the %d over the floor and at most the %.0f near it", looks[kind], kind, few, over)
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

// TestASearchAtACutReadsTheCopiesOfTheKindsThatTheFillLeft: a kind is read by its copies from the batch that
// leaves it, whether the fill is done or not, and the nearest of them suffice: the comparison of every full
// vector is never begun. Any other kind is read as before, and its function for the copies is never begun.
// A query of an unusual length is compared by the full vectors alone.
func TestASearchAtACutReadsTheCopiesOfTheKindsThatTheFillLeft(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	scaled := func(by float32) []float32 {
		vector := slices.Clone(s.vector)
		for at := range vector {
			vector[at] *= by
		}
		return vector
	}
	for _, test := range []struct {
		name   string
		stands string
		done   bool
		vector []float32
		copied []string
	}{
		{"the fill stands at its first kind", copiedKinds[0], false, s.vector, nil},
		{"the fill left the parts of asks", copiedKinds[1], false, s.vector, copiedKinds[:1]},
		{"the fill left the issues too", copiedKinds[2], false, s.vector, copiedKinds[:2]},
		{"the fill waits before the comments", "comment_block", false, s.vector, copiedKinds},
		{"the fill is done", "document_block", true, s.vector, copiedKinds},
		{"the query is too short", "document_block", true, scaled(0.05), nil},
		{"the query is too long", "document_block", true, scaled(2000), nil},
	} {
		s.fillStandsAt(t, test.stands, test.done)
		query := *s
		query.vector = test.vector
		plan := searchPlanAtTheCut(t, s.database, explaintest.Statement{SQL: s.sql, Args: query.arguments(t, 20)}, *searchkit.SearchMeaningScanForTest, "analyze, verbose, timing off")
		begun := map[string][]string{}
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Loops == 0 {
				continue
			}
			for _, kind := range copiedKinds {
				if node.FunctionName != "" && strings.Contains(node.FunctionCall, "'"+kind+"'") {
					begun[node.FunctionName] = append(begun[node.FunctionName], kind)
				}
			}
		}
		for _, kinds := range begun {
			slices.Sort(kinds)
		}
		if got := begun[apitest.SearchTextsCopied]; !slices.Equal(got, test.copied) {
			t.Errorf("where %s, the search reads the copies of %v, want %v", test.name, got, test.copied)
		}
		for _, kind := range copiedKinds {
			if full := slices.Contains(begun[apitest.SearchTextsNearest], kind); full == slices.Contains(test.copied, kind) {
				t.Errorf("where %s, the search compares every full vector of %v, want of each kind that it does not read by its copies, and %s is wrong", test.name, begun[apitest.SearchTextsNearest], kind)
			}
		}
	}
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
		"v_query", "$5::vector::halfvec(1536)", "v_queued", "'{}'::bigint[]",
		"v_partitions", "array(select h.inhrelid from pg_catalog.pg_inherits h where h.inhparent = 'public.meaning_vectors'::regclass)", "p_first", "6000").Replace(query)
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
		if width := widest(replacedOnce(t, query, "coalesce(c.item_vector <=> $5::vector::halfvec(1536), 'NaN')", "c.item_vector <=> $5::vector::halfvec(1536)")); width < 1000 {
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
