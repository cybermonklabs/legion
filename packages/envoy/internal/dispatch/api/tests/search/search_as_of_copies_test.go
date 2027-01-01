//go:build testhooks

package search_test

import (
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/explaintest"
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
	built := newCutReadsCorpus(t, cutScenarioCounts, cutReadsCorpusOptions{unindexed: true})
	sql, err := asof.Bind(searchkit.SearchAsOfMeaningQueryForTest(store.TextVersions{Cut: built.cut.Time()}, false, 0), built.cut)
	if err != nil {
		t.Fatal(err)
	}
	return &copiedSearch{cutReadsCorpus: built, sql: sql, vector: apitest.QueryVector()}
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
// allows for no error of a copy. Where the list of the first comparison is full, its last text sets the
// border: the second control takes no border from it, and loses the texts behind the list.
func TestASearchAtACutTellsTheOrderThatTheCopiesCannot(t *testing.T) {
	t.Parallel()
	s := newCopiedSearch(t)
	setTableTriggers(t, t.Context(), s.database, "embeddings", "disable", cutReadsMirrorTriggers...)
	apitest.SeedExec(t, s.database, "texts at nearly one distance", `
		update public.embeddings e set embedding = ('[' || 0.9 - n.place * 2e-7 || ',0,' || 0.43 * cos(n.turn) || ',' || 0.43 * sin(n.turn) || repeat(',0', 1532) || ']')::vector
		  from (select kind, id, row_number() over (partition by kind order by md5(id)) as place,
		               ('x' || substr(md5('turn' || id), 1, 7))::bit(28)::int / 268435456.0 * pi() / 2 as turn
		          from public.embeddings where kind = any($1)) n
		 where e.kind = n.kind and e.id = n.id`, copiedKinds)
	apitest.SeedExec(t, s.database, "their copies", `
		update public.meaning_vectors c set embedding = e.embedding::halfvec(1536)
		  from public.embeddings e where e.kind = c.kind and e.id = c.id and c.kind = any($1)`, copiedKinds)
	const limit = 100
	if !s.answersTheSame(t, s.sql, limit) {
		t.Error("where the copies tell the order of the texts wrongly, a search by them answers other rows")
	}
	if margin := searchkit.SearchCopiedMarginForTest; s.answersTheSame(t, strings.ReplaceAll(s.sql, margin, "0"), limit) {
		t.Errorf("without the margin of %s the search answers the same rows, so the texts show nothing", margin)
	}

	const few = "400"
	full := s.sql
	for _, list := range []string{searchkit.SearchCopiedTextsForTest, searchkit.SearchCopiedIssuesForTest} {
		for _, place := range []string{"$9::vector, %) n", "f.place = %)"} {
			old := strings.Replace(place, "%", list, 1)
			if !strings.Contains(full, old) {
				t.Fatalf("the search holds no %q", old)
			}
			full = strings.ReplaceAll(full, old, strings.Replace(place, "%", few, 1))
		}
	}
	if !s.answersTheSame(t, full, limit) {
		t.Errorf("where the first comparison lists %s texts and no more, the search answers other rows", few)
	}
	last := "(select f.distance from first f where f.place = " + few + ")"
	if count := strings.Count(full, last); count != len(copiedKinds) {
		t.Fatalf("the search holds %q %d times, want once for each of %q", last, count, copiedKinds)
	}
	if s.answersTheSame(t, strings.ReplaceAll(full, last, "null"), limit) {
		t.Error("a search that takes no border from the last text of a full list answers the same rows, so the texts show nothing")
	}
}

// TestASearchAtACutByTheCopiesAnswersNoTextWithoutADistance: of each kind the 50 nearest texts keep their vectors and
// every other text has the zero vector, which has no distance. So the place that sets the border of the first comparison
// holds such a text. The control keeps them in the first list: their distance sets the border, and every text passes it.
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
	const rule = `where compared.distance < 'NaN'`
	apitest.SeedExec(t, s.database, "the control", replacedOnce(t, s.function(t), rule, ""))
	if s.answersTheSame(t, s.sql, limit) {
		t.Errorf("the control without %q answers the same rows, so the texts show nothing", rule)
	}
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
