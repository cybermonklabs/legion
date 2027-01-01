//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type totalSearch struct {
	name    string
	served  *api.ServerForTest
	fields  searchkit.SearchParametersFieldsForTest
	kinds   []string
	meaning bool
}

func (search totalSearch) answer(t *testing.T, lists core.SearchKeywordListsForTest, change func(*searchkit.SearchParametersFieldsForTest)) displaymodel.SearchResponse {
	t.Helper()
	fields := search.fields
	change(&fields)
	parameters := keywordListSearch{name: search.name, fields: fields, kinds: search.kinds}.parameters(t, lists)
	ctx := core.WithHeldViewer(context.Background(), fields.Viewer)
	var response displaymodel.SearchResponse
	var err error
	if search.meaning {
		response, err = api.ServerRunMeaningSearchForTest(search.served, ctx, parameters, searchkit.ReadyEmbeddingForTest(apitest.QueryVector()))
	} else {
		response, err = api.ServerRunKeywordSearchForTest(search.served, ctx, parameters, searchkit.SearchStatementBound)
	}
	if err != nil {
		t.Fatalf("%s: %v", search.name, err)
	}
	return response
}

func (search totalSearch) requireOldTotal(t *testing.T) displaymodel.SearchResponse {
	t.Helper()
	old := search.answer(t, kindLists, func(*searchkit.SearchParametersFieldsForTest) {})
	one := search.answer(t, oneList, func(*searchkit.SearchParametersFieldsForTest) {})
	if one.Total != old.Total || one.TotalCapped != old.TotalCapped {
		t.Errorf("%s: the one list totals %d (capped: %t), a list for each kind %d (capped: %t)", search.name, one.Total, one.TotalCapped, old.Total, old.TotalCapped)
	}
	if old.Total < searchkit.SearchDefaultLimitForTest && !slices.Equal(resultNames(one), resultNames(old)) {
		t.Errorf("%s: the one list holds the rows %v, a list for each kind %v", search.name, resultNames(one), resultNames(old))
	}
	return one
}

func resultNames(response displaymodel.SearchResponse) []string {
	names := make([]string, 0, len(response.Results))
	for _, result := range response.Results {
		names = append(names, result.Kind+" "+result.ID)
	}
	slices.Sort(names)
	return names
}

var totalWords = []struct {
	word string
	rows int
}{{"borax", 1}, {"cobalt", 17}, {"feldspar", 1000}, {"garnet", 1001}}

// The wide read of every kind counts the rows of its own scan. The total is that of a search that
// sends a count beside a list for each kind: for a word of one row, for rows on both sides of the cap,
// for quoted words and exclusions, for readers of one project and of all, beside more hidden rows
// than the scan reads and while the index holds changed rows in its memory. A word of more rows than
// the cap is counted by the first read, which is not sent again for it.
func TestTheScansCountIsTheCountOfEveryReadableMatch(t *testing.T) {
	t.Parallel()
	const hidden = 1100
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}, SearchOneKeywordList: true}})
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	draw := rand.New(rand.NewPCG(10, 1))
	var rows []keywordRow
	most := totalWords[len(totalWords)-1].rows
	for at := range most {
		var words []string
		for _, word := range totalWords {
			if at < word.rows {
				words = append(words, word.word)
			}
		}
		rows = append(rows, keywordRow{kind: keywordListKinds[at%len(keywordListKinds)], project: "HOME", at: keywordRowsEpoch.Add(time.Duration(at) * time.Minute),
			text: strings.Join(words, " ") + " " + keywordFiller(4+draw.IntN(30), draw)})
	}
	crowd := ""
	for _, word := range totalWords {
		crowd += strings.Repeat(word.word+" ", 3)
	}
	for range hidden {
		rows = append(rows, keywordRow{kind: "message", project: "PRIV", at: keywordRowsEpoch, text: crowd + keywordFiller(2, draw)})
	}
	seedKeywordRows(t, database, rows)
	served := testserver.DirectServer(deps)
	home := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	wide, noProject := home, home
	wide.WideRows, noProject.Project = 1, ""
	type reader struct {
		name   string
		fields searchkit.SearchParametersFieldsForTest
		every  int
	}
	oneWide := reader{"a reader of one project, wide", wide, 0}
	oneNarrow := reader{"a reader of one project, narrow", home, 0}
	namesNone := reader{"a reader of one project who names none", noProject, 0}
	everyProject := reader{"a reader of every project", searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}, hidden}
	type query struct {
		text         string
		home, hidden int
	}
	words := []query{{"nonesuch", 0, 0}, {"the and of", 0, 0}}
	for _, word := range totalWords {
		words = append(words, query{word.word, word.rows, hidden})
	}
	conditions := []query{
		{`"feldspar garnet"`, 1000, hidden}, {`"garnet"`, 1001, hidden}, {`"cobalt" garnet`, 17, hidden},
		{"feldspar -borax", 999, 0}, {"garnet -feldspar", 1, 0}, {`"cobalt" -borax`, 16, 0},
	}
	check := func(state string, readers []reader, queries []query, more map[string]int) {
		for _, reader := range readers {
			for _, query := range queries {
				search := totalSearch{name: fmt.Sprintf("%s, %s, %s", query.text, reader.name, state), served: served, fields: reader.fields}
				search.fields.Text = query.text
				answer := search.requireOldTotal(t)
				want := query.home + more[query.text] + min(reader.every, query.hidden)
				if answer.Total != min(want, 1000) || answer.TotalCapped != (want > 1000) {
					t.Errorf("%s: the total is %d (capped: %t), want %d rows", search.name, answer.Total, answer.TotalCapped, want)
				}
			}
		}
	}
	check("written out", []reader{oneWide, oneNarrow, namesNone, everyProject}, words, nil)
	check("written out", []reader{oneWide, everyProject}, conditions, nil)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		search := keywordListSearch{fields: wide}
		search.fields.Text = "garnet"
		parameters := search.parameters(t, oneList)
		engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, search.fields.Text)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanSettingsForTest); err != nil {
			t.Fatal(err)
		}
		sent, names := searchkit.SearchParametersBm25ReadForTest(parameters, searchkit.SearchBM25WideForTest)
		rows, err := tx.Query(ctx, sent, searchkit.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
		if err != nil {
			t.Fatal(err)
		}
		if _, again, err := searchkit.ScanKeywordListForTest(rows, engine); err != nil || again {
			t.Errorf("the first read of %d matching rows has to be sent again: %t, %v; want it to be the only one", most, again, err)
		}
	})
	for _, kinds := range [][]string{{"issue"}, {"comment", "message"}} {
		search := totalSearch{name: fmt.Sprintf("garnet, %v", kinds), served: served, fields: wide, kinds: kinds}
		search.fields.Text = "garnet"
		search.requireOldTotal(t)
	}
	apitest.SeedExec(t, database, "a word more in seven comments", `
		update comments set body = body || ' borax' where id in (
			select id from comments where body like '%feldspar%' and body not like '%cobalt%' and issue_key = 'HOME-1' order by id limit 7)`)
	apitest.SeedExec(t, database, "three comments that hold every word", `
		insert into comments (issue_key, author, body)
		select 'HOME-1', '{"kind":"user","id":"alice"}', 'Late borax cobalt feldspar garnet ' || n from generate_series(1, 3) n`)
	apitest.DrainSearchItems(t, context.Background(), database)
	check("with rows in the index's memory", []reader{oneWide, everyProject}, append(words, conditions[0], conditions[3]), map[string]int{
		"borax": 10, "cobalt": 3, "feldspar": 3, "garnet": 3, `"feldspar garnet"`: 3, "feldspar -borax": -7,
	})
}

const (
	namedAlone   = 130
	namedAndHeld = 3
)

type nearEmbedder struct{ apitest.FakeEmbedder }

func (*nearEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for at := range vectors {
		vectors[at] = apitest.AngledVector(0.9, 1)
	}
	return vectors, nil
}

func seedDocument(t testing.TB, database *store.Store, project, slug, name, markdown string) {
	t.Helper()
	apitest.SeedExec(t, database, "the document "+slug, `with made as (
		insert into artifacts (project_key, slug, name, kind, created_by) values ($1, $2, $3, 'doc', '{"kind":"user","id":"alice"}') returning id)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, $4, '[]' from made`, project, slug, name, markdown)
}

func unheldTextWorld(t *testing.T) (*testserver.PrivateProjectRig, model.Viewer) {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: &nearEmbedder{}, SearchOneKeywordList: true}})
	project := apitest.BrokerTestProject
	parent := rig.Issue(t, project, "Parent of status changes", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	for range 3 {
		testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	}
	rig.MakePrivate(t)
	rig.Issue(t, project, "Rework of quartz_vein table", nil)
	rig.Issue(t, project, "Repair api_flint.go again", nil)
	for n := range namedAlone {
		seedDocument(t, rig.Database, project, "basalt-ledger-"+strconv.Itoa(n), "Basalt ledger "+strconv.Itoa(n)+".md", "Plain words of a ledger")
	}
	for n := range namedAndHeld {
		seedDocument(t, rig.Database, project, "strata-"+strconv.Itoa(n), "Strata "+strconv.Itoa(n)+".md", "Layers of basalt")
	}
	var comments []keywordRow
	for _, text := range []string{
		"moved the ticket " + parent + " to the rollout", "release v1.5.20 shipped", "front-end gate moved", "docs/site/path.md moved", "port 5432 open",
		"pi is 3.14", "a snake_case_name here", "mail someone@example.com", "see https://example.com/docs/page?x=1", "the front gate and the rear end",
	} {
		comments = append(comments, keywordRow{project: project, text: text, at: keywordRowsEpoch})
	}
	apitest.SeedExec(t, rig.Database, "comments with keys, numbers, hyphens and slashes", `insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"alice"}', t, now() from unnest($2::text[]) t`, parent, keywordTexts(comments))
	apitest.SeedExec(t, rig.Database, "an ask", `insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Which cart carries the gneiss?')`, parent)
	apitest.SeedExec(t, rig.Database, "a message", `insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'The gneiss waits at the gate')`, parent)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	apitest.ProcessAllPending(t, rig.Database, &nearEmbedder{})
	apitest.SeedExec(t, rig.Database, "a text too long for its search column", `with made as (
		insert into artifacts (project_key, slug, name, kind, created_by) values ($1, 'long', 'Long.md', 'doc', '{"kind":"user","id":"alice"}') returning id)
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 1, 'jasper ' || (select string_agg(md5(n::text), ' ' order by n) from generate_series(1, 60000) n) || ' obsidian', '[]' from made`, project)
	apitest.SeedExec(t, rig.Database, "a comment too long for its search column", `insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"alice"}', 'jasper ' || (select string_agg(md5(n::text), ' ' order by n) from generate_series(1, 60000) n) || ' tourmaline', now()`, parent)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	spillSearchIndexes(t, rig.Database)
	return rig, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{project}}
}

func keywordTexts(rows []keywordRow) []string {
	texts := make([]string, len(rows))
	for at, row := range rows {
		texts[at] = row.text
	}
	return texts
}

// The total and the rows of a search do not change with the read where an item's text and its search
// column differ: a document that holds the word in its name alone, beside more of them than a title
// list takes, whose hundred count and no more; a text whose word lies behind the cut of the column; a title that holds the word inside
// a file name; a status comment, which a reader finds by the text that they may see; and the
// spellings that the parser splits. A comment, an ask and a message count by their text in the index alone,
// so an ask whose text held a word that its search column lacks would count for it. Rows that the search by
// meaning alone finds count as before.
func TestTheScanCountsTheRowsThatTheSearchTextHolds(t *testing.T) {
	t.Parallel()
	rig, viewer := unheldTextWorld(t)
	var indexed, held int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) filter (where text like '%obsidian%'), count(*) filter (where search @@ 'obsidian'::tsquery)
		from search_items`).Scan(&indexed, &held); err != nil || indexed != 1 || held != 0 {
		t.Fatalf("%d texts and %d search columns hold the last word of the long text (%v), want 1 and 0", indexed, held, err)
	}
	wide := searchkit.SearchParametersFieldsForTest{Viewer: viewer, Project: apitest.BrokerTestProject, WideRows: 1}
	narrow := wide
	narrow.WideRows = 0
	totals := map[string]int{
		"basalt": contracts.SearchKindDepth + namedAndHeld, "basalt ledger": namedAlone + namedAndHeld, "ledger": namedAlone, "obsidian": 0, "tourmaline": 0, "jasper": 2, "quartz": 1, "vein": 1, "flint": 1, "moved": 6, "gneiss": 2, "schist": 0,
	}
	for at, text := range []string{
		"basalt", "basalt ledger", `"basalt" ledger`, "obsidian", "tourmaline", "jasper obsidian", "vein", "flint", "flint repair", "moved", "gneiss", "schist",
		"ledger -basalt", "ledger", "quartz", "quartz_vein", "api_flint.go", `"moved"`, "include_children", "BRK-1", "1.5.20", "front-end", "docs/site/path.md", "path.md",
		"5432", "3.14", "snake_case_name", "someone@example.com", "https://example.com/docs/page?x=1",
	} {
		forms := []totalSearch{{name: text + ", wide", fields: wide}}
		if at < 12 {
			forms = append(forms, totalSearch{name: text + ", narrow", fields: narrow},
				totalSearch{name: text + ", documents and issues", fields: wide, kinds: []string{"document", "issue"}},
				totalSearch{name: text + ", wide, by meaning too", fields: wide, meaning: true})
		}
		for _, form := range forms {
			form.served, form.fields.Text = rig.Served, text
			answer := form.requireOldTotal(t)
			want, fixed := totals[text]
			switch {
			case form.meaning && answer.Total <= want:
				t.Errorf("%s: the total is %d, want the rows that the meaning alone finds besides %d", form.name, answer.Total, want)
			case fixed && !form.meaning && len(form.kinds) == 0 && answer.Total != want:
				t.Errorf("%s: the total is %d, want %d", form.name, answer.Total, want)
			}
		}
	}
}

// After an interrupted vacuum a bm25 index can name one row by two entries. Here every entry comes
// twice: the row takes one place of the list and counts once.
//
// Negative controls: a count of the entries doubles the total, and a list of the entries loses rows.
func TestARowThatTheIndexNamesTwiceStandsAndCountsOnce(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(5, 69))
	database := newKeywordListWorld(t, randomKeywordRows(draw, map[string]int{"HOME": 8}), "HOME")
	parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}}.parameters(t, oneList)
	depths := core.SearchKeywordListDepthsForTest{Rows: 12, Scan: 1001, KindRows: 12, KindScan: 1001}
	once, _ := searchkit.SearchKeywordListReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, 0, 0, searchkit.SearchBM25WideForTest, depths)
	const opens, closes = "from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, octet_length", "limit 1001) read)) e\n"
	if strings.Count(once, opens) != 1 || strings.Count(once, closes) != 1 {
		t.Fatalf("the read's text does not hold one scan to double:\n%s", once)
	}
	twice := strings.Replace(strings.Replace(once, opens, "from (select entry.* from generate_series(1, 2) cross join ("+strings.TrimPrefix(opens, "from ("), 1), closes, "limit 1001) entry) read)) e\n", 1)
	want := bm25ReadAnswerOf(t, t.Context(), database, once, searchkit.SearchBM25WideForTest, parameters)
	got := bm25ReadAnswerOf(t, t.Context(), database, twice, searchkit.SearchBM25WideForTest, parameters)
	counted, wanted := *searchkit.SearchBM25ReadMatchedForTest(&got), *searchkit.SearchBM25ReadMatchedForTest(&want)
	var matching int64
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items s where s.search @@ `+searchkit.SearchBM25AnyWordForTest("$1"), keywordListQuery).Scan(&matching); err != nil {
		t.Fatal(err)
	}
	if counted == nil || wanted == nil || *counted != matching || *wanted != matching || matching <= 12 {
		t.Errorf("the read counts %v rows by two entries of each and %v by one, want %d both times and more than the list takes", counted, wanted, matching)
	}
	requireSameList(t, "two entries of each row", bm25BodyList(got), bm25BodyList(want))
}

// TestAKindsScanThatEndsOnDoubledEntriesIsReadAgain names every row of each kind's own index twice.
// A scan that ends behind twelve entries has found six rows, too few for a list of twelve, and says
// that it must go on. One that ends behind twenty-four has found the twelve best.
func TestAKindsScanThatEndsOnDoubledEntriesIsReadAgain(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(5, 71))
	database := newKeywordListWorld(t, randomKeywordRows(draw, map[string]int{"HOME": 60}), "HOME")
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Project: "HOME"}}.parameters(t, oneList)
	read := func(entries int, twice bool) (list []string, open bool) {
		t.Helper()
		sent, names := searchkit.SearchKeywordListReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, 0, 0, searchkit.SearchBM25NarrowForTest,
			core.SearchKeywordListDepthsForTest{Rows: 60, Scan: 1001, KindRows: 12, KindScan: entries})
		const opens, closes = "from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, octet_length", ")) ordered) read\n"
		if scans := strings.Count(sent, opens); scans != len(searchkit.SearchIndexedKinds) || strings.Count(sent, closes) != scans {
			t.Fatalf("the read's text does not hold one scan of each kind to double:\n%s", sent)
		}
		if twice {
			sent = strings.ReplaceAll(strings.ReplaceAll(sent, opens, "from (select entry.* from ("+strings.TrimPrefix(opens, "from (")), closes, ")) entry cross join generate_series(1, 2)) ordered) read\n")
		}
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, keywordListQuery)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanSettingsForTest); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(ctx, sent, searchkit.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
			if err != nil {
				t.Fatal(err)
			}
			answer, deeper, err := searchkit.ScanKeywordListForTest(rows, engine)
			if err != nil {
				t.Fatal(err)
			}
			list, open = bm25BodyList(answer), deeper
		})
		return list, open
	}
	want, open := read(12, false)
	if len(want) != 60 || open {
		t.Fatalf("one entry of each row: a list of %d rows, to be read again: %t; want 60 rows and a settled list", len(want), open)
	}
	if _, open := read(12, true); !open {
		t.Error("twelve entries of six rows settle a list of twelve")
	}
	list, open := read(24, true)
	if open {
		t.Error("twenty-four entries of twelve rows do not settle a list of twelve")
	}
	requireSameList(t, "two entries of each row", list, want)
}

// The count of a search in one small project finds the project's rows in the index by the project
// and the word together, so that it does not read the word's rows in every other project.
func TestTheCountOfASmallProjectReadsTheIndexByItsProject(t *testing.T) {
	t.Parallel()
	database := pathFlipWorld(t, serverOnLists(oneList))
	apitest.SeedExec(t, database, "rows of another project that hold the word", `
		insert into comments (issue_key, author, body)
		select 'PRIV-1', '{"kind":"user","id":"alice"}', 'Concealed aurora entry ' || n from generate_series(1, 2000) n`)
	apitest.DrainThenAnalyze(t, t.Context(), database, "vacuum analyze search_items")
	parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Project: "HOME", Text: "aurora"}}.parameters(t, oneList)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		read := readKeywordList(t, ctx, tx, parameters)
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+searchkit.SearchParametersBm25CountForTest(parameters),
			searchkit.SearchBM25CountArgumentsForTest(parameters, searchkit.SearchBM25ReadEngineForTest(&read))...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		conditions := map[string]string{}
		for _, scan := range explaintest.IndexScans(t, explaintest.OnePlan(t, raw)) {
			conditions[scan.Index] = scan.Cond
		}
		if cond := conditions["search_items_search"]; !strings.Contains(cond, "project_key") || !strings.Contains(cond, "@@") {
			t.Errorf("the count reads the indexes %v, want search_items_search by the project and the word", conditions)
		}
	})
}

// TestTheScanOfAKeywordIndexScoresNoTextAgain holds each statement of the one keyword list to a plan
// that takes the score of a scanned row from the index. The planner hook of pg_textsearch 1.5.1 looks
// for its scans in the main plan alone: a scan in a WITH part, or in a subquery that stands as a value,
// also scores the whole text of every row that it gives. The words that tell rows of one score apart
// are counted at one place of the plan, since a second place counts them again for each such row.
func TestTheScanOfAKeywordIndexScoresNoTextAgain(t *testing.T) {
	t.Parallel()
	database := pathFlipWorld(t, serverOnLists(oneList))
	until := time.Now().Add(time.Hour)
	for _, search := range []keywordListSearch{
		{name: "every kind"},
		{name: "every kind until a time", fields: searchkit.SearchParametersFieldsForTest{Until: &until}},
		{name: "a condition", fields: searchkit.SearchParametersFieldsForTest{Text: `aurora "aurora entry" -concealed`}},
		{name: "one project", fields: searchkit.SearchParametersFieldsForTest{Project: "HOME"}},
		{name: "two projects", projects: []string{"HOME", "PRIV"}},
		{name: "named kinds", kinds: []string{"comment", "document"}},
		{name: "a restricted reader", fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME")}},
		{name: "a restricted reader of one project", fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}},
	} {
		if search.fields.Viewer.Person == "" {
			search.fields.Viewer = apitest.EveryProjectViewer
		}
		search.fields.Projects = search.projects
		parameters := onLists(t, database, search.parameters(t, oneList), oneList)
		for _, path := range []searchkit.SearchBM25PathForTest{searchkit.SearchBM25WideForTest, searchkit.SearchBM25NarrowForTest} {
			sent, _ := searchkit.SearchParametersBm25ReadForTest(parameters, path)
			plan := testserver.ExplainBM25ReadOnCurrentItems(t, t.Context(), database, "explain (verbose, format json) ", sent, path, parameters)
			scans, counted := 0, 0
			for _, node := range explaintest.Nodes(t, plan) {
				if strings.HasPrefix(node.Alias, "held") && node.Relation == "search_items" {
					counted++
				}
				if strings.Contains(node.OrderBy, "<@>") {
					scans++
				}
				if again := slices.IndexFunc(node.Output, func(column string) bool { return strings.Contains(column, "<@>") }); again >= 0 {
					t.Errorf("%s, %s: %s scores each row's text again: %s", search.name, path, node, node.Output[again])
				}
			}
			if scans == 0 {
				t.Errorf("%s, %s: no scan is ordered by a keyword index, so the plan shows nothing:\n%s", search.name, path, explaintest.Outline(t, plan))
			}
			if counted != 1 {
				t.Errorf("%s, %s: the plan counts the words of a row at %d places, want one:\n%s", search.name, path, counted, explaintest.Outline(t, plan))
			}
		}
	}
}

// TestASearchByAnAuthorListsAndCountsTheirRows searches by three authors: one with 40 matches, one
// with 130 comments and 20 asks, and one with 1,150 matches over three kinds. The first two are read
// from the author's own rows where a kind holds at most 100 of them, the third by the index of each
// kind. The list is each kind's best 100 of the author's readable rows, then the best 300, and the
// total is the one of the read with a list for each kind.
func TestASearchByAnAuthorListsAndCountsTheirRows(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, serverOnLists(oneList))
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	for _, rows := range []struct {
		table, column, issue, author string
		count                        int
	}{
		{"comments", "body", "HOME-1", "few", 25}, {"messages", "body", "HOME-1", "few", 15}, {"comments", "body", "PRIV-1", "few", 90},
		{"comments", "body", "HOME-1", "some", 130}, {"asks", "question", "HOME-1", "some", 20},
		{"comments", "body", "HOME-1", "many", 350}, {"asks", "question", "HOME-1", "many", 400}, {"messages", "body", "HOME-1", "many", 400},
	} {
		apitest.SeedExec(t, database, rows.author+"'s "+rows.table, `
			insert into `+rows.table+` (issue_key, author, `+rows.column+`, created_at)
			select $1, jsonb_build_object('kind', 'user', 'id', $2::text), 'aurora entry' || repeat(' aurora', n % 7) || repeat(' tidewater', n % 3) || repeat(' ledger' || n % 5, n % 40),
			       $3::timestamptz + (n % 50) * interval '1 hour' from generate_series(1, $4::int) n`, rows.issue, rows.author, keywordRowsEpoch, rows.count)
	}
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	paths := map[string]int{}
	for _, author := range []struct {
		name  string
		total int
	}{{"few", 40}, {"some", 150}, {"many", searchkit.SearchTotalCapForTest}} {
		for _, text := range []string{"aurora", keywordListQuery, `"aurora entry" tidewater`} {
			for _, kinds := range [][]string{nil, {"comment"}, {"ask", "message"}} {
				fields := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: text, Author: author.name}
				name := fmt.Sprintf("%s, by %s, %v", text, author.name, kinds)
				answer := totalSearch{name: name, served: served, fields: fields, kinds: kinds}.requireOldTotal(t)
				if kinds == nil && text == "aurora" && answer.Total != author.total {
					t.Errorf("%s: the total is %d, want %d", name, answer.Total, author.total)
				}
				inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
					read := readKeywordList(t, ctx, tx, keywordListSearch{name: name, fields: fields, kinds: kinds}.parameters(t, oneList))
					want := pathOneAuthor
					if answer.TotalCapped || len(kinds) == 1 && answer.Total > contracts.SearchKindDepth {
						want = pathOneNarrow
					}
					paths[want]++
					if path := searchkit.SearchBM25ReadPathForTest(&read); path != want {
						t.Errorf("%s: read on %q, want %q", name, path, want)
					}
					rows, err := tx.Query(ctx, `select kind || ' ' || id from search_items where author->>'id' = $1`, author.name)
					if err != nil {
						t.Fatal(err)
					}
					theirs, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					all := slices.DeleteFunc(scoredItems(t, ctx, tx, searchkit.SearchBM25ReadEngineForTest(&read), []string{"HOME"}), func(item scoredItem) bool {
						return !slices.Contains(theirs, item.kind+" "+item.id)
					})
					requireSameList(t, name, bm25BodyList(read), itemNames(bestItems(all, kinds, true)))
				})
			}
		}
	}
	if paths[pathOneAuthor] == 0 || paths[pathOneNarrow] == 0 {
		t.Errorf("the searches were read on the ways %v, want some on each", paths)
	}
}

// TestAQuotedSearchCountsItsMatchesInItsRead holds that the read of a quoted search tells a reader of
// every project its total,
// also where a kind holds more matches than the read lists without a scan, and up to the cap of a
// count where the kinds together hold more.
func TestAQuotedSearchCountsItsMatchesInItsRead(t *testing.T) {
	t.Parallel()
	var rows []keywordRow
	for _, group := range []struct {
		kind, text string
		rows       int
	}{{"comment", "aurora sentinel", 40}, {"message", "aurora sentinel", 20}, {"comment", "tidewater sentinel", core.SearchKeywordListMatches}, {"ask", "tidewater ledger", core.SearchKeywordListMatches + 1},
		{"comment", "beacon harbour", contracts.SearchTotalCap - 100}, {"message", "beacon harbour", 99}, {"ask", "beacon harbour", 1}, {"comment", "beacon lantern", contracts.SearchTotalCap - 100}, {"message", "beacon lantern", 300}} {
		for at := range group.rows {
			rows = append(rows, keywordRow{kind: group.kind, project: "HOME", text: group.text, at: keywordRowsEpoch.Add(time.Duration(at) * time.Hour)})
		}
	}
	database := newKeywordListWorld(t, rows, "HOME")
	for _, search := range []struct {
		text  string
		kinds []string
		total int64
	}{
		{`"aurora sentinel"`, nil, 60}, {`"aurora sentinel"`, []string{"comment"}, 40},
		{`"tidewater sentinel"`, nil, core.SearchKeywordListMatches}, {`"tidewater ledger"`, nil, core.SearchKeywordListMatches + 1},
		{`"beacon harbour"`, nil, contracts.SearchTotalCap}, {`"beacon lantern"`, nil, contracts.SearchTotalCap + 1}, {`"beacon lantern"`, []string{"message"}, 300},
	} {
		parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Project: "HOME", Text: search.text}, kinds: search.kinds}.parameters(t, oneList)
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			read := readKeywordList(t, ctx, tx, parameters)
			matched := *searchkit.SearchBM25ReadMatchedForTest(&read)
			if matched == nil {
				t.Fatalf("%s of %v: the read tells no total, want %d", search.text, search.kinds, search.total)
			}
			if *matched != search.total {
				t.Errorf("%s of %v: the read tells the total %d, want %d", search.text, search.kinds, *matched, search.total)
			}
		})
	}
}

// TestAPrivateProjectTakesNoTotalFromTheReadOfItsNonReaders searches as one person with every form of
// search, while another project is open and empty, once it is private, and once it holds many matches.
// The rows, their order, the total and the way stay the same, and beside a private project no search
// counts apart. While every project is open, a search of one small project without a condition still
// sends a count of its own.
func TestAPrivateProjectTakesNoTotalFromTheReadOfItsNonReaders(t *testing.T) {
	t.Parallel()
	const readable, hidden = 12, 300
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, serverOnLists(oneList))
	home := apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "").Key
	private := apitest.CreateInteractionIssue(t, handler, "PRIV", "Host thread", "").Key
	seed := func(issue string, count int) {
		t.Helper()
		apitest.SeedExec(t, database, "matches of "+issue, `
			insert into comments (issue_key, author, body, created_at)
			select $1, '{"kind":"user","id":"alice"}', repeat('tidewater ', 1 + n % 6) || repeat('harbour ', 5 - n % 6), $3::timestamptz + n * interval '1 hour'
			  from generate_series(1, $2::int) n`, issue, count, keywordRowsEpoch)
		apitest.DrainSearchItems(t, t.Context(), database)
		spillSearchIndexes(t, database)
	}
	seed(home, readable)
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	type answered struct {
		path string
		rows []string
	}
	first := map[string]answered{}
	require := func(moment string, open bool) {
		t.Helper()
		for _, text := range []string{"tidewater", `"tidewater"`, "tidewater -ferry"} {
			for _, project := range []string{"", "HOME"} {
				query := apitest.Keywords(text)
				if project != "" {
					query.Set("project", project)
				}
				name := fmt.Sprintf("%s in %q", text, project)
				response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?"+query.Encode(), "bob", ""))
				id := apitest.SearchIDOf(t, name, response)
				api.ServerDetachedForTest(served).Wait()
				answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				if answer.Total != readable || answer.TotalCapped {
					t.Errorf("%s, %s: the total is %d (capped: %t), want %d", moment, name, answer.Total, answer.TotalCapped, readable)
				}
				record := oneSearchRecord(t, database, "id = $1::uuid", id)
				got := answered{}
				for _, step := range record.Steps {
					if step.Name == searchkit.SearchStepBM25ReadForTest {
						got.path = step.Path
					}
				}
				for _, result := range answer.Results {
					got.rows = append(got.rows, result.Kind+" "+result.ID)
				}
				if _, seen := first[name]; !seen {
					first[name] = got
				}
				if want := first[name]; got.path != want.path || !slices.Equal(got.rows, want.rows) {
					t.Errorf("%s, %s: the search on %q finds %v, while every project was open on %q %v", moment, name, got.path, got.rows, want.path, want.rows)
				}
				countedApart := open && project != "" && text == "tidewater"
				if counted := slices.Contains(searchStepNames(record.Steps), searchkit.SearchStepCountForTest); counted != countedApart {
					t.Errorf("%s, %s: the search took the steps %v, want a count of its own: %t", moment, name, searchStepNames(record.Steps), countedApart)
				}
			}
		}
	}
	require("while every project is open", true)
	testserver.MakeProjectPrivate(t, database, deps, "PRIV")
	require("beside a private project", false)
	seed(private, hidden)
	require("beside a private project with matches", false)
}

// TestAReadThatTellsNoTotalLooksUpNoMatchPastItsList searches for a quote that 400 comments of HOME
// hold. The read of a reader of every project looks each of them up, because it tells the total. The
// read of a reader of HOME alone tells none, so it stops at the first match past those that it lists
// without a scan. Both lists are the same.
func TestAReadThatTellsNoTotalLooksUpNoMatchPastItsList(t *testing.T) {
	t.Parallel()
	const comments = 400
	rows := make([]keywordRow, comments)
	for at := range rows {
		rows[at] = keywordRow{kind: "comment", project: "HOME", text: "aurora sentinel" + strings.Repeat(" ledger", at%9), at: keywordRowsEpoch.Add(time.Duration(at) * time.Hour)}
	}
	database := newKeywordListWorld(t, rows, "HOME")
	var lists [2][]string
	for at, reader := range []struct {
		name   string
		viewer model.Viewer
		looked float64
		total  bool
	}{
		{"a reader of every project", apitest.EveryProjectViewer, comments, true},
		{"a reader of HOME alone", readerOf("HOME"), core.SearchKeywordListMatches + 1, false},
	} {
		parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: reader.viewer, Project: "HOME", Text: `"aurora sentinel"`}}.parameters(t, oneList)
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			read := readKeywordList(t, ctx, tx, parameters)
			lists[at] = bm25BodyList(read)
			if matched := *searchkit.SearchBM25ReadMatchedForTest(&read); (matched != nil) != reader.total || matched != nil && *matched != comments {
				t.Errorf("%s: the read tells the total %v, want one of %d rows: %t", reader.name, matched, comments, reader.total)
			}
		})
		parameters = onLists(t, database, parameters, oneList)
		sent, _ := searchkit.SearchParametersBm25ReadForTest(parameters, searchkit.SearchBM25NarrowForTest)
		plan := testserver.ExplainBM25ReadOnCurrentItems(t, t.Context(), database, "explain (analyze, format json) ", sent, searchkit.SearchBM25NarrowForTest, parameters)
		nodes := explaintest.Nodes(t, plan)
		at := slices.IndexFunc(nodes, func(node explaintest.Node) bool { return node.SubplanName == "CTE condition_comment" })
		if at < 0 {
			t.Fatalf("%s: the plan holds no part condition_comment:\n%s", reader.name, explaintest.Outline(t, plan))
		}
		if nodes[at].Rows != reader.looked {
			t.Errorf("%s: the read looked %v matches of the quote up, want %v", reader.name, nodes[at].Rows, reader.looked)
		}
	}
	if len(lists[0]) != contracts.SearchKindDepth {
		t.Errorf("a reader of every project gets %d comments, want %d", len(lists[0]), contracts.SearchKindDepth)
	}
	requireSameList(t, "a reader of HOME alone", lists[1], lists[0])
}
