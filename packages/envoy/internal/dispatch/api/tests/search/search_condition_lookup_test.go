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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var lookupWays = []struct{ name, rows string }{
	{"complete", `select w.kind, w.item from search_condition_words_whole(condition, most, '1 hour') w`},
	{"cut off by its number of rows", `select w.kind, w.item from search_condition_words_whole(condition, most, '1 hour') w, generate_series(1, most) limit most`},
	{"cut off by its time", `select w.kind, w.item from search_condition_words_whole(condition, most, '0 milliseconds') w`},
	{"cut off and taken as complete", `select w.kind, w.item from search_condition_words_whole(condition, most, '0 milliseconds') w where w.kind is not null`},
}

// TestALookupCutOffChangesNoAnswerOfASearchWithQuotes asks the same searches while their lookup of
// the rows with all words is complete, while it ends at its limit of rows, and while it ends at its
// limit of time. A restricted member and a full one, who both may not read PRIV, get the same rows in
// the same order and the same total each time from a list for each kind. Of the kinds, one has so few
// matches that the complete lookup lists it, one has a little more than a list keeps, and one has more
// than the lookup may list.
func TestALookupCutOffChangesNoAnswerOfASearchWithQuotes(t *testing.T) {
	t.Parallel()
	database, searches := conditionWorld(t)
	apitest.SeedExec(t, database, "the lookup under a second name", `alter function search_condition_words(tsquery, integer, interval) rename to search_condition_words_whole`)
	hidden := hiddenItems(t, database, "PRIV")
	var complete map[string]string
	for at, way := range lookupWays {
		apitest.SeedExec(t, database, "the lookup "+way.name, `create or replace function search_condition_words(condition tsquery, most integer, budget interval)
			returns table(kind text, item tid) language sql stable as `+store.QuoteLiteral(way.rows))
		control := at == len(lookupWays)-1
		least := 100
		if control {
			least = 0
		}
		answers := lookupAnswers(t, database, searches, hidden, least)
		if at == 0 {
			complete = answers
			continue
		}
		requireTheCompleteAnswers := func(tb testing.TB) {
			tb.Helper()
			for name, want := range complete {
				if answers[name] != want {
					tb.Errorf("%s, with the lookup %s: the answer is %s\nwant that of the complete lookup, %s", name, way.name, answers[name], want)
				}
			}
		}
		if !control {
			requireTheCompleteAnswers(t)
			continue
		}
		explaintest.RequireControlFails(t, "the lookup "+way.name, "the control",
			"the same rows, order and total however the lookup ends from an answer that misses rows", nil, requireTheCompleteAnswers)
	}
}

// TestTheOneListOfAConditionIsTheExhaustiveOneWhereverItsLookupEnds asks the same searches of the one
// list while its lookup lists every match, while a kind holds more matches than it lists, and while it
// ends at its limit of rows. Each time a restricted member and a full one, who both may not read PRIV,
// get the rows, the order and the total of every row that meets the condition, scored one by one.
func TestTheOneListOfAConditionIsTheExhaustiveOneWhereverItsLookupEnds(t *testing.T) {
	t.Parallel()
	database, searches := conditionWorld(t)
	for way, looked := range map[string]int{"lists every match": 0, "scans the kinds of many matches": 130, "ends at its limit": 4} {
		for _, search := range searches {
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				name := search.name + ", where the lookup " + way
				engine, err := searchkit.ReadSearchEngine(ctx, tx, search.fields.Text)
				if err != nil {
					t.Fatal(err)
				}
				projects := []string{"HOME", "SIDE"}
				if search.fields.Project != "" {
					projects = projects[:1]
				}
				all := slices.DeleteFunc(scoredItems(t, ctx, tx, engine, projects), func(item scoredItem) bool { return len(search.kinds) > 0 && !slices.Contains(search.kinds, item.kind) })
				parameters := search.parameters(t, oneList)
				*searchkit.SearchParametersLookedRowsForTest(&parameters) = looked
				read := readKeywordList(t, ctx, tx, parameters)
				requireSameList(t, name, bm25BodyList(read), itemNames(bestItems(all, search.kinds, true)))
				if matched := *searchkit.SearchBM25ReadMatchedForTest(&read); matched == nil || *matched != int64(len(all)) {
					t.Errorf("%s: the read tells the total %v, want %d", name, matched, len(all))
				}
			})
		}
	}
}

// TestTheLookupOfAConditionMayTakeWorkers holds the lookup's first statement, with and without the
// filters of a search, to functions and tables that PostgreSQL lets a worker process read: one that it
// does not would leave a phrase of very many rows to one process, and every answer as it was.
func TestTheLookupOfAConditionMayTakeWorkers(t *testing.T) {
	t.Parallel()
	database, _ := conditionWorld(t)
	since := keywordRowsEpoch
	for name, fields := range map[string]searchkit.SearchParametersFieldsForTest{
		"alone":        {Viewer: readerOf("HOME"), Text: `"aurora tidewater"`},
		"with filters": {Viewer: readerOf("HOME"), Text: `"aurora tidewater"`, Project: "HOME", Status: "todo", Author: "alice", Since: &since, Until: &since},
	} {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := searchkit.ReadSearchEngine(ctx, tx, fields.Text)
			if err != nil {
				t.Fatal(err)
			}
			settings, statement, arguments := searchkit.SearchConditionMetForTest(keywordListSearch{fields: fields}.parameters(t, oneList), engine, 100)
			for _, setting := range append(slices.Clip(settings), "set local enable_seqscan = off", "set local min_parallel_table_scan_size = 0") {
				if _, err := tx.Exec(ctx, setting); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := tx.Query(ctx, "explain "+statement, arguments...)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if text := strings.Join(plan, "\n"); !strings.Contains(text, "Workers Planned: ") {
				t.Errorf("%s: the lookup is planned without workers:\n%s", name, text)
			}
		})
	}
}

// TestAConditionOpensTheWordListOfARowNoOftenerThanItsWordsNeed reads rows whose word lists lie apart
// from the table, in a project where few rows hold the words. The lookup's first statement reads no more
// pages than the condition alone: none of the word lists where the index by words answers it, and each
// one once for the order of a phrase's words.
//
// Negative control: with its second test on each row the statement reads each word list once more.
func TestAConditionOpensTheWordListOfARowNoOftenerThanItsWordsNeed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const rows = 60
	apitest.SeedExec(t, database, "rows with long word lists", `insert into search_items (project_key, kind, id, written_at, node_kind, node_id, text, search)
		select 'HOME', 'comment', 'long' || n, now(), 'comment', 'long' || n, 'aurora tidewater', to_tsvector('english', 'aurora tidewater ' || w.text)
		  from generate_series(1, 60) n cross join lateral (select string_agg(md5(n || ' ' || m), ' ') as text from generate_series(1, 600) m) w`)
	apitest.SeedExec(t, database, "more rows of the project without the words", `insert into search_items (project_key, kind, id, written_at, node_kind, node_id, text, search)
		select 'HOME', 'comment', 'quiet' || n, now(), 'comment', 'quiet' || n, 'low tide', to_tsvector('english', 'low tide') from generate_series(1, 1200) n`)
	apitest.SeedExec(t, database, "every row in the index by words itself", `select gin_clean_pending_list('search_items_search')`)
	apitest.SeedExec(t, database, "the statistics of the rows", `analyze search_items`)
	for text, opens := range map[string]bool{
		`"aurora" "tidewater"`:           false,
		`aurora tidewater -sentinel`:     false,
		`aurora OR sentinel`:             false,
		`"aurora tidewater"`:             true,
		`"aurora tidewater" OR sentinel`: true,
	} {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			settings, statement, arguments := conditionLookup(t, ctx, tx, text)
			pages := func(statement string, arguments ...any) int {
				t.Helper()
				root := explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, ctx, tx, statement, settings, arguments...))[0]
				if root.Rows != rows {
					t.Fatalf("%s: the statement finds %v rows, want %d:\n%s", text, root.Rows, rows, statement)
				}
				return int(root.SharedHitBlocks + root.SharedReadBlocks)
			}
			alone, read := pages(`select s.ctid from search_items s where s.search @@ $1::tsquery`, arguments[2]), pages(statement, arguments...)
			if opened := alone >= 2*rows; opened != opens {
				t.Fatalf("%s: the condition alone reads %d pages for %d rows; it opens their word lists: %t, want %t", text, alone, rows, opened, opens)
			}
			if read > alone+rows/2 {
				t.Errorf("%s: the lookup reads %d pages and the condition alone %d, want no word list opened once more", text, read, alone)
			}
			if control := pages(strings.Replace(statement, searchkit.SearchConditionRanksEveryWordForTest("$3::tsquery"), "false", 1), arguments...); control < alone+2*rows {
				t.Errorf("%s: with its second test on each row the lookup reads %d pages and the condition alone %d, so the pages cannot tell the two apart", text, control, alone)
			}
		})
	}
}

// TestARowThatMeetsAConditionHoldsARankedWordWhereItsSecondTestIsDropped takes for each search a row
// with every word that its condition asks for and none that it excludes. Without the words that the
// search ranks by, the row no longer meets the condition, so no row without one of them does.
func TestARowThatMeetsAConditionHoldsARankedWordWhereItsSecondTestIsDropped(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for text, row := range map[string]string{
		`"aurora tidewater"`:                        "aurora tidewater",
		`"aurora" "tidewater"`:                      "aurora tidewater",
		`aurora tidewater -sentinel`:                "aurora tidewater",
		`aurora -"low tide" -aurora-borealis`:       "aurora",
		`"aurora tidewater" OR sentinel`:            "aurora tidewater sentinel",
		`"low tide" OR aurora -sentinel`:            "low tide aurora",
		`"state of the art"`:                        "state of the art",
		`"the aurora"`:                              "the aurora",
		`INFRA-7302 -draft`:                         "INFRA-7302",
		`"exit code" --dry-run`:                     "exit code --dry-run",
		`"exit code" status:failed`:                 "exit code status:failed",
		`user@example.com -copy`:                    "user@example.com",
		`https://example.com/guide/search -archive`: "https://example.com/guide/search",
		`"release 2027.01.01" 3.14`:                 "release 2027.01.01 3.14",
		`"köln straße"`:                             "köln straße",
	} {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			_, _, arguments := conditionLookup(t, ctx, tx, text)
			var dropped, meets, without bool
			if err := tx.QueryRow(ctx, `select `+searchkit.SearchConditionRanksEveryWordForTest("$2::tsquery")+`,
				       w.words @@ $2::tsquery, ts_delete(w.words, tsvector_to_array(to_tsvector('english', $1))) @@ $2::tsquery
				  from (select to_tsvector('english', $3) as words) w`, arguments[0], arguments[2], row).Scan(&dropped, &meets, &without); err != nil {
				t.Fatal(err)
			}
			if !dropped || !meets || without {
				t.Errorf("%s: its second test is dropped: %t, want true; its row meets the condition: %t, want true; without the ranked words %q: %t, want false", text, dropped, meets, arguments[0], without)
			}
		})
	}
}

// TestAConditionStillNeedsARankedWordWhereTheSearchLeavesSomeOut asks for any of more words than a
// search ranks by. A row that holds only a word that the ranking leaves out is not found, and a row
// with a ranked word is.
//
// Negative control: without the second test the statement finds both rows.
func TestAConditionStillNeedsARankedWordWhereTheSearchLeavesSomeOut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	words := make([]string, searchkit.SearchRankedWordsMax+10)
	for at := range words {
		words[at] = "word" + strconv.Itoa(at)
	}
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		settings, statement, arguments := conditionLookup(t, ctx, tx, strings.Join(words, " OR "))
		if _, err := tx.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			select 'comment', r.id, now(), 'comment', r.id, r.word, to_tsvector('english', r.word)
			  from (select case when w.word = any(tsvector_to_array(to_tsvector('english', $1))) then 'ranked' else 'left out' end as id, min(w.word) as word
			          from unnest($2::text[]) w(word) group by 1) r`, arguments[0], words); err != nil {
			t.Fatal(err)
		}
		for _, setting := range settings {
			if _, err := tx.Exec(ctx, setting); err != nil {
				t.Fatal(err)
			}
		}
		for second, want := range map[string][]string{"false": {"ranked"}, "true": {"left out", "ranked"}, "": {"ranked"}} {
			read := statement
			if second != "" {
				read = strings.Replace(statement, searchkit.SearchConditionRanksEveryWordForTest("$3::tsquery"), second, 1)
			}
			rows, err := tx.Query(ctx, `select id from search_items where ctid = any(array(`+read+`)::tid[]) order by id`, arguments...)
			if err != nil {
				t.Fatal(err)
			}
			if found, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(found, want) {
				t.Errorf("with %q in place of the test of the ranked words the lookup finds %q (%v), want %q", second, found, err, want)
			}
		}
	})
}

// conditionLookup is the lookup's first statement for a search of text, in one process.
func conditionLookup(t *testing.T, ctx context.Context, tx pgx.Tx, text string) (settings []string, statement string, arguments []any) {
	t.Helper()
	engine, err := searchkit.ReadSearchEngine(ctx, tx, text)
	if err != nil {
		t.Fatal(err)
	}
	fields := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Text: text}
	settings, statement, arguments = searchkit.SearchConditionMetForTest(keywordListSearch{fields: fields}.parameters(t, oneList), engine, 100)
	return append(slices.Clip(settings), "set local enable_seqscan = off", "set local max_parallel_workers_per_gather = 0"), statement, arguments
}

func conditionWorld(t *testing.T) (database *store.Store, searches []keywordListSearch) {
	t.Helper()
	draw := rand.New(rand.NewPCG(7302, 500))
	var rows []keywordRow
	add := func(project, kind string, count, strength int, text func(words string) string) {
		for range count {
			words := strings.TrimSpace(strings.Repeat("aurora tidewater ", strength+draw.IntN(3)))
			rows = append(rows, keywordRow{kind: kind, project: project, text: text(words), at: keywordRowsEpoch.Add(time.Duration(draw.IntN(40)) * time.Hour)})
		}
	}
	plain := func(words string) string { return words + " " + keywordFiller(3+draw.IntN(120), draw) }
	excluded := func(words string) string { return "sentinel " + plain(words) }
	apart := func(string) string { return "tidewater " + keywordFiller(3+draw.IntN(60), draw) + " aurora" }
	matches := map[string]int{"issue": 7, "document": 70, "ask": 110, "comment": 150, "message": 125}
	for _, kind := range keywordListKinds {
		add("HOME", kind, matches[kind], 1, plain)
		add("HOME", kind, 12, 1, excluded)
		add("SIDE", kind, 12, 1, apart)
		add("PRIV", kind, 40, 4, plain)
	}
	database = newKeywordListWorld(t, rows, "HOME", "SIDE", "PRIV")
	spillSearchIndexes(t, database)
	restricted, full := readerOf("HOME", "SIDE"), model.Viewer{Person: "bob@example.com", Open: true, AnyPrivate: true, Sees: []string{"HOME", "SIDE"}}
	for reader, viewer := range map[string]model.Viewer{"a restricted member": restricted, "a full member": full} {
		for _, text := range []string{`"aurora tidewater"`, `aurora tidewater -sentinel`, `"aurora tidewater" OR sentinel`} {
			searches = append(searches,
				keywordListSearch{name: reader + ", " + text, fields: searchkit.SearchParametersFieldsForTest{Viewer: viewer, Text: text}},
				keywordListSearch{name: reader + ", " + text + " in HOME", fields: searchkit.SearchParametersFieldsForTest{Viewer: viewer, Text: text, Project: "HOME"}},
				keywordListSearch{name: reader + ", " + text + " among asks", fields: searchkit.SearchParametersFieldsForTest{Viewer: viewer, Text: text}, kinds: []string{"ask"}})
		}
	}
	return database, searches
}

func hiddenItems(t testing.TB, database *store.Store, project string) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select kind || ' ' || id from search_items where project_key = $1`, project)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(names) == 0 {
		t.Fatalf("%s holds %d items (%v), want some", project, len(names), err)
	}
	hidden := map[string]bool{}
	for _, name := range names {
		hidden[name] = true
	}
	return hidden
}

func lookupAnswers(t testing.TB, database *store.Store, searches []keywordListSearch, hidden map[string]bool, least int) map[string]string {
	t.Helper()
	answers := map[string]string{}
	for _, search := range searches {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			parameters := search.parameters(t, kindLists)
			read := readKeywordList(t, ctx, tx, parameters)
			read, err := searchkit.CountBM25ForTest(ctx, tx, parameters, read)
			if err != nil {
				t.Fatalf("count the matches of %s: %v", search.name, err)
			}
			matched := *searchkit.SearchBM25ReadMatchedForTest(&read)
			ids, kinds, of := searchkit.SearchBM25ReadIdsForTest(&read), searchkit.SearchBM25ReadKindsForTest(&read), searchkit.SearchBM25ReadListsForTest(&read)
			if matched == nil || len(ids) < least {
				t.Fatalf("%s: %d rows, total known %t, want at least %d rows and a total", search.name, len(ids), matched != nil, least)
			}
			answer := make([]string, len(ids))
			for at := range ids {
				if hidden[kinds[at]+" "+ids[at]] {
					t.Errorf("%s: place %d holds %s %s of PRIV", search.name, at+1, kinds[at], ids[at])
				}
				answer[at] = of[at] + " " + kinds[at] + " " + ids[at]
			}
			answers[search.name] = fmt.Sprintf("total %d, %d rows: %s", *matched, len(ids), strings.Join(answer, ", "))
		})
	}
	return answers
}
