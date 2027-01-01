//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// lookupWays are the endings of the lookup that a search with quotes or an exclusion makes first:
// the rows that hold all its words. The first three are the function's own; the last one is the
// control, a lookup cut short that looks complete.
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
	for way, looked := range map[string]int{"lists every match": 0, "scans the kinds of many matches": 130, "ends at its limit": 16} {
		for _, search := range searches {
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				name := search.name + ", where the lookup " + way
				engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, search.fields.Text)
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
			engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, fields.Text)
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
			if text := strings.Join(plan, "\n"); !strings.Contains(text, "Workers Planned: ") || !strings.Contains(text, "search_items_search") {
				t.Errorf("%s: the lookup is planned without workers or without the word index:\n%s", name, text)
			}
		})
	}
}

// conditionWorld holds rows that meet a quote and an exclusion, of each kind another number, rows that
// hold the words alone, and rows of PRIV that no reader of the searches may read.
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
	matches := map[string]int{"issue": 7, "document": 20, "ask": 110, "comment": 150, "message": 125}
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
		for _, text := range []string{`"aurora tidewater"`, `aurora tidewater -sentinel`, `"aurora tidewater" or sentinel`} {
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

// lookupAnswers gives for each search every row of a list for each kind in its order, and the total. It
// wants at least so many rows, so that a kind's list is cut.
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
