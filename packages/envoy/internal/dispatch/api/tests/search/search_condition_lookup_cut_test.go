//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
// the same order and the same total each time, from a list for each kind and from the one list. Of
// the kinds, one has so few matches that the complete lookup lists it, one has a little more than a
// list keeps, and one has more than the lookup may list.
func TestALookupCutOffChangesNoAnswerOfASearchWithQuotes(t *testing.T) {
	t.Parallel()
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
	database := newKeywordListWorld(t, rows, "HOME", "SIDE", "PRIV")
	apitest.SeedExec(t, database, "the lookup under a second name", `alter function search_condition_words(tsquery, integer, interval) rename to search_condition_words_whole`)

	restricted, full := readerOf("HOME", "SIDE"), model.Viewer{Person: "bob@example.com", Open: true, AnyPrivate: true, Sees: []string{"HOME", "SIDE"}}
	var searches []keywordListSearch
	for reader, viewer := range map[string]model.Viewer{"a restricted member": restricted, "a full member": full} {
		for _, text := range []string{`"aurora tidewater"`, `aurora tidewater -sentinel`} {
			searches = append(searches,
				keywordListSearch{name: reader + ", " + text, fields: searchkit.SearchParametersFieldsForTest{Viewer: viewer, Text: text}},
				keywordListSearch{name: reader + ", " + text + " in HOME", fields: searchkit.SearchParametersFieldsForTest{Viewer: viewer, Text: text, Project: "HOME"}},
				keywordListSearch{name: reader + ", " + text + " among asks", fields: searchkit.SearchParametersFieldsForTest{Viewer: viewer, Text: text}, kinds: []string{"ask"}})
		}
	}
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

// lookupAnswers gives for each search, on each kind of list, every row of the read in its order, and
// the total. It wants at least so many rows, so that a kind's list is cut.
func lookupAnswers(t testing.TB, database *store.Store, searches []keywordListSearch, hidden map[string]bool, least int) map[string]string {
	t.Helper()
	answers := map[string]string{}
	for lists, name := range map[core.SearchKeywordListsForTest]string{kindLists: "a list for each kind", oneList: "the one list"} {
		for _, search := range searches {
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				parameters := search.parameters(t, lists)
				read := readKeywordList(t, ctx, tx, parameters)
				read, err := searchkit.CountBM25ForTest(ctx, tx, parameters, read)
				if err != nil {
					t.Fatalf("count the matches of %s: %v", search.name, err)
				}
				matched := *searchkit.SearchBM25ReadMatchedForTest(&read)
				ids, kinds, of := searchkit.SearchBM25ReadIdsForTest(&read), searchkit.SearchBM25ReadKindsForTest(&read), searchkit.SearchBM25ReadListsForTest(&read)
				if matched == nil || len(ids) < least {
					t.Fatalf("%s from %s: %d rows, total known %t, want at least %d rows and a total", search.name, name, len(ids), matched != nil, least)
				}
				answer := make([]string, len(ids))
				for at := range ids {
					if hidden[kinds[at]+" "+ids[at]] {
						t.Errorf("%s from %s: place %d holds %s %s of PRIV", search.name, name, at+1, kinds[at], ids[at])
					}
					answer[at] = of[at] + " " + kinds[at] + " " + ids[at]
				}
				answers[name+": "+search.name] = fmt.Sprintf("total %d, %d rows: %s", *matched, len(ids), strings.Join(answer, ", "))
			})
		}
	}
	return answers
}
