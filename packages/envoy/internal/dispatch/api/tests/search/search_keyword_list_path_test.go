//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	pathFlipAurora    = contracts.SearchKindDepth + 20
	pathFlipTidewater = pathFlipAurora + 40
	pathFlipIssues    = 320
	pathFlipRows      = pathFlipAurora + pathFlipTidewater + pathFlipIssues
	pathFlipHidden    = 9000
)

func pathFlipWorld(t *testing.T, options testserver.TestServerOptions) *store.Store {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, options)
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	draw := rand.New(rand.NewPCG(2, 2))
	var rows []keywordRow
	add := func(kind, word string, count int) {
		for range count {
			rows = append(rows, keywordRow{kind: kind, project: "HOME", text: word + " " + keywordFiller(12, draw),
				at: keywordRowsEpoch.Add(time.Duration(len(rows)) * time.Minute)})
		}
	}
	add("comment", "aurora", pathFlipAurora)
	add("comment", "tidewater", pathFlipTidewater)
	add("issue", "aurora", pathFlipIssues)
	seedKeywordRows(t, database, rows)
	return database
}

type pathAnswer struct {
	path    string
	list    []string
	matched int64
}

func readPathAnswer(t *testing.T, database *store.Store, parameters searchkit.SearchParametersForTest) pathAnswer {
	t.Helper()
	var answer pathAnswer
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		read := readKeywordList(t, ctx, tx, parameters)
		read, err := searchkit.CountBM25ForTest(ctx, tx, parameters, read)
		if err != nil {
			t.Fatal(err)
		}
		answer = pathAnswer{path: searchkit.SearchBM25ReadPathForTest(&read), list: bm25BodyList(read), matched: **searchkit.SearchBM25ReadMatchedForTest(&read)}
	})
	return answer
}

// TestHiddenRowsDoNotChooseTheWayASearchIsRead searches one project as a reader of it alone, before
// and after another project gains rows that hold no word of the search, more than enough to take the
// project under the wide share of the table's statistics. Among the project's comments the first
// word is rarer, and among all its rows the second, so the two ways of reading keep other comments:
// with DISPATCH_SEARCH_KEYWORD_LIST=kinds a list for each kind chooses by those statistics and changes
// its answer. With "one", a search that still reads a list for each kind chooses by its reader's rows.
func TestHiddenRowsDoNotChooseTheWayASearchIsRead(t *testing.T) {
	t.Parallel()
	database := pathFlipWorld(t, serverOnLists(oneList))
	apitest.DrainThenAnalyze(t, context.Background(), database, "analyze search_items")
	home := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	search := func(lists searchkit.SearchKeywordListsForTest, wideRows int) searchkit.SearchParametersForTest {
		fields := home
		fields.WideRows = wideRows
		return keywordListSearch{fields: fields}.parameters(t, lists)
	}
	rows := []struct {
		name       string
		parameters searchkit.SearchParametersForTest
		path       string
		flips      bool
	}{
		{name: "fewer rows than the wide read takes", parameters: search(oneList, 0), path: pathOneNarrow},
		{name: "as many rows as the wide read takes", path: pathOneWide,
			parameters: search(oneList, pathFlipRows)},
		{name: "fewer rows than the wide read takes, by a few", path: pathOneNarrow,
			parameters: search(oneList, pathFlipRows+50)},
		{name: "a list for each kind", parameters: search(kindLists, 0), path: "wide", flips: true},
		{name: "a list for each kind by the reader's rows, as many as the wide read takes", path: "wide",
			parameters: search(searchkit.SearchKindListsByOwnRowsForTest, pathFlipRows)},
		{name: "a list for each kind by the reader's rows, fewer than the wide read takes", path: "narrow",
			parameters: search(searchkit.SearchKindListsByOwnRowsForTest, 0)},
	}
	share := func() (held float64) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), searchkit.SearchBM25ProjectSharesForTest, []string{"HOME"}).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	shareBefore := share()
	var before []pathAnswer
	for _, row := range rows {
		answer := readPathAnswer(t, database, row.parameters)
		if answer.path != row.path || answer.matched != pathFlipRows || len(answer.list) < contracts.SearchKindDepth {
			t.Errorf("%s: before the hidden rows the search read on the path %q, counted %d rows and listed %d, want the path %q, %d rows and at least %d",
				row.name, answer.path, answer.matched, len(answer.list), row.path, pathFlipRows, contracts.SearchKindDepth)
		}
		before = append(before, answer)
	}
	apitest.SeedExec(t, database, "rows of PRIV that hold no word of the search", `
		insert into comments (issue_key, author, body)
		select 'PRIV-1', '{"kind":"user","id":"alice"}', 'Concealed padaa padbb padcc entry ' || n from generate_series(1, $1::int) n`, pathFlipHidden)
	apitest.DrainThenAnalyze(t, context.Background(), database, "analyze search_items")
	if shareAfter := share(); shareBefore < searchkit.SearchBM25WideShareForTest || shareAfter <= 0 || shareAfter >= searchkit.SearchBM25WideShareForTest {
		t.Fatalf("HOME holds the share %v of the table before the hidden rows and %v after, want them to take it from at least %v to less", shareBefore, shareAfter, searchkit.SearchBM25WideShareForTest)
	}
	for at, row := range rows {
		after := readPathAnswer(t, database, row.parameters)
		same := after.path == before[at].path && after.matched == before[at].matched && slices.Equal(after.list, before[at].list)
		switch {
		case row.flips && same:
			t.Errorf("%s: the control answers as before beside %d hidden rows, on the path %q: the fixture tests nothing", row.name, pathFlipHidden, after.path)
		case !row.flips && !same:
			t.Errorf("%s: beside %d hidden rows the search read on the path %q and counted %d, want %q and %d",
				row.name, pathFlipHidden, after.path, after.matched, before[at].path, before[at].matched)
			requireSameList(t, row.name, after.list, before[at].list)
		}
	}
}

func TestTheRowsOfASearchsProjectsAreCountedInAnIndexAlone(t *testing.T) {
	t.Parallel()
	database := pathFlipWorld(t, serverOnLists(oneList))
	apitest.DrainThenAnalyze(t, context.Background(), database, "vacuum analyze search_items")
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanSettingsForTest); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (analyze, format json) "+core.SearchKeywordListRowsReachedForTest, []string{"HOME"}, 100).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		scans := explaintest.ScanReads(t, explaintest.OnePlan(t, json.RawMessage(raw)))
		if len(scans) != 1 || scans[0].Node.Type != "Index Only Scan" || scans[0].RowsRead > 100 {
			t.Errorf("the count reads %s, want one index-only scan of at most 100 rows", fmt.Sprint(scans))
		}
	})
}

// TestNoSearchableItemMayBeReservedForItsAuthor holds the rule by which the number of a project's
// rows, kept or counted, holds no row that a reader of the project may not read.
func TestNoSearchableItemMayBeReservedForItsAuthor(t *testing.T) {
	t.Parallel()
	reservable := graphstore.AuthorOnlyKinds()
	if len(reservable) == 0 {
		t.Fatal("the store names no kind that may be reserved for its author, so this test holds nothing")
	}
	for _, kind := range searchkit.SearchRowNodeKinds {
		if slices.Contains(reservable, kind) {
			t.Errorf("a %s may be reserved for its author, so a project's count holds rows that its readers may not read", kind)
		}
	}
}

// TestOnlyTheSettingOfOneListTakesTheWayOfAListForEachKindFromTheReadersRows searches a project of a
// table without statistics while the stored words are being filled, so that both settings read a list
// for each kind. By its rows the project is read wide, and by its share of the table narrow.
func TestOnlyTheSettingOfOneListTakesTheWayOfAListForEachKindFromTheReadersRows(t *testing.T) {
	t.Parallel()
	for setting, path := range map[string]string{"kinds": "narrow", "one": "wide"} {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{SearchOneKeywordList: setting == "one", KeywordListWideRows: 1}})
		apitest.CreateInteractionIssue(t, handler, "HOME", "Aurora over the harbour", "")
		apitest.DrainSearchItems(t, t.Context(), database)
		apitest.SeedExec(t, database, "a fill that is not done", `update search_items_bm25_terms_fill set done = false, completed_at = null`)
		core.FillRecordReadRereadAtForTest(&served.KeywordListReady).Store(0)
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=aurora&keywords_only=true&project=HOME", "alice", "dispatch/1.4.0 (way)"))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: the search answered %d %s, want 200", setting, response.Code, response.Body)
		}
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", apitest.SearchIDOf(t, setting, response))
		read := slices.IndexFunc(record.Steps, func(step searchkit.SearchStepForTest) bool { return step.Name == searchkit.SearchStepBM25ReadForTest })
		if read < 0 || record.Steps[read].Path != path {
			t.Errorf("%s: a search of one project took the steps %+v, want %s on %s", setting, record.Steps, searchkit.SearchStepBM25ReadForTest, path)
		}
	}
}

// TestTheNumberKeptForAProjectChoosesTheWayAsACountOfItsRows compares the number that the triggers of
// search_items keep for each project with a count of its rows that hold a word, after inserts, after
// deletes, after documents moved to another project, while a recount is owed and after it. A search
// reads wide from exactly that many rows on. While the recount is owed the kept number is not whole,
// and the search counts the rows.
func TestTheNumberKeptForAProjectChoosesTheWayAsACountOfItsRows(t *testing.T) {
	t.Parallel()
	database := newKeywordListWorld(t, randomKeywordRows(rand.New(rand.NewPCG(31, 31)), map[string]int{"HOME": 9, "SIDE": 4}), "HOME", "SIDE")
	counted := map[string]int{}
	requireCount := func(moment, owed string) {
		t.Helper()
		for _, project := range []string{"HOME", "SIDE"} {
			var rows, worded, kept int
			var listed bool
			if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from search_items where project_key = $1), (select count(*) from search_items where project_key = $1 and length(search) > 0), items, listed
				from search_word_projects where project_key = $1`, project).Scan(&rows, &worded, &kept, &listed); err != nil {
				t.Fatal(err)
			}
			if listed != (project == owed) || !listed && kept != worded || listed && kept == worded {
				t.Errorf("%s: %d items are kept for %s, listed for a recount %t, and it holds %d rows with words", moment, kept, project, listed, worded)
			}
			if !listed {
				rows = worded
			}
			counted[project] = worded
			for limit, path := range map[int]string{rows: pathOneWide, rows + 1: pathOneNarrow} {
				parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME", "SIDE"), Project: project, WideRows: limit}}.parameters(t, oneList)
				inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
					read := readKeywordList(t, ctx, tx, parameters)
					if got := searchkit.SearchBM25ReadPathForTest(&read); got != path {
						t.Errorf("%s: with %d rows in %s and wide from %d rows on, the path is %q, want %q", moment, rows, project, limit, got, path)
					}
				})
			}
		}
	}
	requireCount("after the inserts", "")
	inserted := maps.Clone(counted)
	apitest.SeedExec(t, database, "deleted comments", `update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id in (select id from comments where issue_key = 'HOME-1' order by id limit 3)`)
	apitest.DrainSearchItems(t, t.Context(), database)
	requireCount("after the deletes", "")
	if counted["HOME"] != inserted["HOME"]-3 {
		t.Fatalf("HOME holds %d rows with words after three comments were deleted, and %d before", counted["HOME"], inserted["HOME"])
	}
	apitest.SeedExec(t, database, "documents in another project", `update artifacts set project_key = 'SIDE' where project_key = 'HOME'`)
	apitest.DrainSearchItems(t, t.Context(), database)
	requireCount("after the move", "")
	if counted["SIDE"] <= inserted["SIDE"] {
		t.Fatalf("SIDE holds %d rows with words after HOME's documents moved there, and %d before", counted["SIDE"], inserted["SIDE"])
	}
	if err := database.RecountSearchWordCounts(t.Context(), "HOME"); err != nil {
		t.Fatal(err)
	}
	requireCount("while a recount is owed", "HOME")
	if _, err := database.FillSearchWordCounts(t.Context(), map[string]int{}); err != nil {
		t.Fatal(err)
	}
	requireCount("after the recount", "")
}

// TestTwoReadersOfAProjectFindEveryRowThatChoosesTheirWay gives one project the rows that come nearest
// to being seen by one of its readers alone: a comment and a document of one author, a question to one
// person, a message to one session, and a status comment that names an issue of a project that only one
// of them may read. Both readers find each row that is counted, and both read on the same way. The
// comment and the question on a session's own file have no project and are counted for none.
func TestTwoReadersOfAProjectFindEveryRowThatChoosesTheirWay(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, serverOnLists(oneList))
	const project = apitest.BrokerTestProject
	parent := rig.Issue(t, project, "Parent moved", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	rig.MakePrivate(t)
	const alice = `'{"kind":"user","id":"alice@example.com"}'`
	apitest.SeedExec(t, rig.Database, "a comment of one author", `insert into comments (issue_key, author, body) values ($1, `+alice+`, 'moved by one author')`, parent)
	apitest.SeedExec(t, rig.Database, "a question to one person", `insert into asks (issue_key, author, question, asked_of) values ($1, `+alice+`, 'moved for one person?', 'alice@example.com')`, parent)
	apitest.SeedExec(t, rig.Database, "a message to one session", `insert into messages (issue_key, author, body, target) values ($1, `+alice+`, 'moved for one session', 'session:ses_alice')`, parent)
	apitest.SeedExec(t, rig.Database, "a document of one author", `with made as (
		insert into artifacts (project_key, slug, name, kind, created_by) values ($1, 'moved', 'moved.md', 'doc', `+alice+`) returning id)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'moved words', '[]' from made`, project)
	apitest.SeedExec(t, rig.Database, "a session's own file with a comment and a question", `with file as (
		insert into artifacts (session_id, slug, name, kind, created_by) values ('ses_alice', 'photo-png', 'photo.png', 'image', `+alice+`) returning id),
		said as (insert into comments (artifact_id, author, body) select id, `+alice+`, 'moved on the photo' from file)
		insert into asks (artifact_id, author, question) select id, `+alice+`, 'Is it moved on the photo?' from file`)
	seedTextFiles(t, rig.Database, "moved in an uploaded text", project, apitest.PrivateTestProject)
	var rows, kinds []string
	var kept, elsewhere int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select array_agg(kind || ' ' || id order by kind || ' ' || id collate "C") filter (where project_key = $1 and length(search) > 0), array_agg(distinct kind) filter (where project_key = $1),
		(select items from search_word_projects where project_key = $1), count(*) filter (where project_key is null and text like '%moved%') from search_items`, project).Scan(&rows, &kinds, &kept, &elsewhere); err != nil {
		t.Fatal(err)
	}
	if len(kinds) != len(keywordListKinds) || kept != len(rows) || elsewhere != 2 {
		t.Fatalf("the project holds %v of the kinds %v, %d are kept for it, and %d rows have no project, want a row of every kind, each kept, and two without a project", rows, kinds, kept, elsewhere)
	}
	for _, viewer := range []model.Viewer{
		{Person: "bob@example.com", Restricted: true, Sees: []string{project}},
		{Person: "alice@example.com", Session: "ses_alice", Restricted: true, Sees: []string{project, apitest.PrivateTestProject}},
	} {
		for limit, path := range map[int]string{len(rows): pathOneWide, len(rows) + 1: pathOneNarrow} {
			fields := searchkit.SearchParametersFieldsForTest{Viewer: viewer, Project: project, Text: "moved", WideRows: limit}
			if found := resultNames(totalSearch{name: viewer.Person, served: rig.Served, fields: fields}.answer(t, oneList, func(*searchkit.SearchParametersFieldsForTest) {})); !slices.Equal(found, rows) {
				t.Errorf("%s, wide from %d rows on, finds %v, want each counted row, %v", viewer.Person, limit, found, rows)
			}
			inTransaction(t, rig.Database, func(ctx context.Context, tx pgx.Tx) {
				read := readKeywordList(t, ctx, tx, keywordListSearch{fields: fields}.parameters(t, oneList))
				if got := searchkit.SearchBM25ReadPathForTest(&read); got != path {
					t.Errorf("%s: with %d rows and wide from %d on, the path is %q, want %q", viewer.Person, len(rows), limit, got, path)
				}
			})
		}
	}
}

// TestARowWhoseItemLeftTheProjectIsNotInTheNumberThatChoosesTheWay searches one project before the search
// items worker takes a change, and after it: comments written anew, comments deleted, and documents moved
// to another project. Each change is made twice, so the worker owes a row two reads. The number of rows
// that the choice between the narrow and the wide read goes by is the one that the project has after the
// worker. At a limit that the project reaches only with the rows that wait, both searches list the same
// items.
//
// Control: before the worker, search_items still holds the deleted and the moved rows in the project, and
// the wide read lists 5 comments more than the narrow one.
func TestARowWhoseItemLeftTheProjectIsNotInTheNumberThatChoosesTheWay(t *testing.T) {
	t.Parallel()
	const beyond = 5
	var rows []keywordRow
	for n := range contracts.SearchKindDepth + beyond {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: "aurora over the harbour", at: keywordRowsEpoch.Add(time.Duration(n) * time.Minute)})
	}
	for range 9 {
		for _, quiet := range []keywordRow{{kind: "comment", project: "HOME"}, {kind: "document", project: "HOME"}, {kind: "comment", project: "SIDE"}} {
			quiet.text, quiet.at = "quiet water", keywordRowsEpoch
			rows = append(rows, quiet)
		}
	}
	database := newKeywordListWorld(t, rows, "HOME", "SIDE")
	held := func() (rows int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items where project_key = 'HOME' and length(search) > 0`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	search := func(limit int) pathAnswer {
		t.Helper()
		fields := searchkit.SearchParametersFieldsForTest{Text: "aurora", Viewer: readerOf("HOME", "SIDE"), Project: "HOME", WideRows: limit}
		return readPathAnswer(t, database, keywordListSearch{fields: fields}.parameters(t, oneList))
	}
	if wide, narrow := search(1), search(held()+1); len(wide.list) != contracts.SearchKindDepth+beyond || len(narrow.list) != contracts.SearchKindDepth {
		t.Fatalf("control: the wide read lists %d comments and the narrow one %d, want %d and %d", len(wide.list), len(narrow.list), contracts.SearchKindDepth+beyond, contracts.SearchKindDepth)
	}
	for _, change := range []struct {
		name, statement string
		leaves          bool
	}{
		{"comments written anew", `update comments set body = body || ' again' where issue_key = 'HOME-1' and body like 'quiet%'`, false},
		{"deleted comments", `update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'
			where id in (select id from comments where issue_key = 'HOME-1' and (body like 'quiet%' or deleted_at is not null) order by id limit 3)`, true},
		{"comments of SIDE written anew", `update comments set body = body || ' again' where issue_key = 'SIDE-1' and body like 'quiet%'`, false},
		{"documents in another project", `update artifacts set project_key = 'SIDE' where project_key = 'HOME'`, true},
	} {
		for range 2 {
			apitest.SeedExec(t, database, change.name, change.statement)
		}
		before := held()
		number := sort.Search(before+1, func(rows int) bool { return search(rows+1).path == pathOneNarrow })
		waiting := search(before)
		apitest.DrainSearchItems(t, t.Context(), database)
		after, settled := held(), search(before)
		if number != after {
			t.Errorf("%s: before the worker the way is chosen by %d rows, want the %d of after it", change.name, number, after)
		}
		if waiting.matched != settled.matched || !slices.Equal(waiting.list, settled.list) {
			t.Errorf("%s: at a limit of %d rows the search lists %d of %d matches before the worker and %d of %d after it, want the same list", change.name, before, len(waiting.list), waiting.matched, len(settled.list), settled.matched)
		}
		if left := after < before; left != change.leaves {
			t.Errorf("control: %s: search_items holds %d rows of the project before the worker and %d after, want fewer after: %t", change.name, before, after, change.leaves)
		}
	}
}
