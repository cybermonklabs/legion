//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

func readPathAnswer(t *testing.T, database *store.Store, parameters core.SearchParametersForTest) pathAnswer {
	t.Helper()
	var answer pathAnswer
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		read := readKeywordList(t, ctx, tx, parameters)
		read, err := core.CountBM25ForTest(ctx, tx, parameters, read)
		if err != nil {
			t.Fatal(err)
		}
		answer = pathAnswer{path: core.SearchBM25ReadPathForTest(&read), list: bm25BodyList(read), matched: **core.SearchBM25ReadMatchedForTest(&read)}
	})
	return answer
}

// TestHiddenRowsDoNotChooseTheWayASearchIsRead searches one project as a reader of it alone, before
// and after another project gains rows that hold no word of the search, more than enough to take the
// project under the wide share of the table's statistics. Among the project's comments the first
// word is rarer, and among all its rows the second, so the two ways of reading keep other comments:
// a list for each kind, which chooses by those statistics, changes its answer.
func TestHiddenRowsDoNotChooseTheWayASearchIsRead(t *testing.T) {
	t.Parallel()
	database := pathFlipWorld(t, testserver.TestServerOptions{})
	apitest.DrainThenAnalyze(t, context.Background(), database, "analyze search_items")
	home := core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	search := func(change func(*core.SearchParametersFieldsForTest)) core.SearchParametersForTest {
		fields := home
		change(&fields)
		return keywordListSearch{fields: fields}.parameters(t)
	}
	rows := []struct {
		name       string
		parameters core.SearchParametersForTest
		path       string
		flips      bool
	}{
		{name: "fewer rows than the wide read takes", parameters: search(func(*core.SearchParametersFieldsForTest) {}), path: pathOneNarrow},
		{name: "as many rows as the wide read takes", path: pathOneWide,
			parameters: search(func(f *core.SearchParametersFieldsForTest) { f.WideRows = pathFlipRows })},
		{name: "fewer rows than the wide read takes, by a few", path: pathOneNarrow,
			parameters: search(func(f *core.SearchParametersFieldsForTest) { f.WideRows = pathFlipRows + 50 })},
		{name: "a list for each kind", parameters: search(func(f *core.SearchParametersFieldsForTest) { f.KindLists = true }), path: "wide", flips: true},
	}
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
	database := pathFlipWorld(t, testserver.TestServerOptions{})
	apitest.DrainThenAnalyze(t, context.Background(), database, "vacuum analyze search_items")
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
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

// TestNoSearchableItemMayBeReservedForItsAuthor holds the rule by which the count of a project's
// rows holds no row that a reader of the project may not read.
func TestNoSearchableItemMayBeReservedForItsAuthor(t *testing.T) {
	t.Parallel()
	reservable := graphstore.AuthorOnlyKinds()
	if len(reservable) == 0 {
		t.Fatal("the store names no kind that may be reserved for its author, so this test holds nothing")
	}
	for _, kind := range core.SearchRowNodeKinds {
		if slices.Contains(reservable, kind) {
			t.Errorf("a %s may be reserved for its author, so a project's count holds rows that its readers may not read", kind)
		}
	}
}
