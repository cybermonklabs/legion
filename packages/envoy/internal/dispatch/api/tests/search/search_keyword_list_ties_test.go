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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const equalRowsOfOnePiece = 150

func seedEqualRowsInPieces(t *testing.T, database *store.Store, pieces int, indexes ...string) {
	t.Helper()
	for _, index := range indexes {
		apitest.SeedExec(t, database, index+" without joins of its own", `alter index `+index+` set (compaction = 'manual')`)
	}
	draw := rand.New(rand.NewPCG(17, 17))
	for range pieces {
		rows := make([]keywordRow, equalRowsOfOnePiece)
		for at := range rows {
			rows[at] = keywordRow{kind: "comment", project: "HOME", text: "aurora sentinel", at: keywordRowsEpoch.Add(time.Duration(draw.IntN(60)) * time.Hour)}
		}
		seedKeywordRows(t, database, rows)
	}
}

func readLists(t *testing.T, database *store.Store, searches []keywordListSearch) [][]string {
	t.Helper()
	lists := make([][]string, len(searches))
	for at, search := range searches {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			lists[at] = bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t)))
		})
	}
	return lists
}

// TestAJoinOfAnIndexsPiecesLeavesTheKeywordListAsItWas joins the three pieces of each keyword index
// that hold more rows of one score than the list keeps. No row changes, so the list must not either:
// it holds the rows written last, then those of the lower id. The control is the read with a list for
// each kind, which takes equal rows as the index gives them.
func TestAJoinOfAnIndexsPiecesLeavesTheKeywordListAsItWas(t *testing.T) {
	t.Parallel()
	const pieces = 3
	database := newKeywordListWorld(t, nil, "HOME")
	indexes := []string{core.SearchBM25IndexForTest, core.SearchBM25KindIndexForTest("comment")}
	seedEqualRowsInPieces(t, database, pieces, indexes...)
	everyProject := core.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}
	home := core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	searches := []keywordListSearch{
		{name: "wide", fields: everyProject, path: pathOneWide},
		{name: "narrow", fields: home, path: pathOneNarrow},
		{name: "comments, wide", fields: everyProject, kinds: []string{"comment"}, path: pathOneWide},
		{name: "comments, narrow", fields: home, kinds: []string{"comment"}, path: pathOneNarrow},
	}
	controls := slices.Clone(searches)
	for at := range controls {
		controls[at].fields.KindLists = true
	}
	before, controlsBefore := readLists(t, database, searches), readLists(t, database, controls)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := core.ReadSearchEngineForTest(ctx, tx, keywordListQuery)
		if err != nil {
			t.Fatal(err)
		}
		all := scoredItems(t, ctx, tx, engine, []string{"HOME"})
		for _, item := range all {
			if len(all) != pieces*equalRowsOfOnePiece || item.exact != all[0].exact || item.ownExact != all[0].ownExact {
				t.Fatalf("%d rows match and %s %s scores %v, want the fixture's %d rows of one score", len(all), item.kind, item.id, item.exact, pieces*equalRowsOfOnePiece)
			}
		}
		for at, search := range searches {
			requireSameList(t, search.name+", before the join", before[at], itemNames(bestItems(all, search.kinds, search.path == pathOneNarrow)))
		}
	})
	for _, index := range indexes {
		count := func() (held int) {
			t.Helper()
			if err := database.Pool.QueryRow(t.Context(), `select sum(level) from unnest(bm25_level_counts($1::text::regclass)) level`, index).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return held
		}
		if held := count(); held < pieces {
			t.Fatalf("%s holds %d pieces, want at least %d to join", index, held, pieces)
		}
		apitest.SeedExec(t, database, "the join of "+index, `select bm25_force_merge($1::text)`, index)
		if held := count(); held != 1 {
			t.Fatalf("%s holds %d pieces after the join, want 1", index, held)
		}
	}
	after, controlsAfter := readLists(t, database, searches), readLists(t, database, controls)
	for at, search := range searches {
		requireSameList(t, search.name+", after the join", after[at], before[at])
		if slices.Equal(controlsBefore[at], controlsAfter[at]) {
			t.Errorf("%s: a list for each kind is the same after the join, so the join moves no equal rows and shows nothing", search.name)
		}
	}
}

// TestAHiddenRowOfEqualScoreChangesNothingInTheReadersList adds rows that the reader may not read,
// with the text of the rows at the cut and newer than each of them. The reader's list, page and total
// stay the same while the new rows stand in the memory of the index and after the write-out. The
// control is a reader of every project, whose list begins with them.
func TestAHiddenRowOfEqualScoreChangesNothingInTheReadersList(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	seedEqualRowsInPieces(t, database, 3)
	fields := func(viewer model.Viewer, project string, wideRows int) core.SearchParametersFieldsForTest {
		return core.SearchParametersFieldsForTest{Viewer: viewer, Project: project, WideRows: wideRows, Text: keywordListQuery}
	}
	searches := []keywordListSearch{
		{name: "narrow", fields: fields(readerOf("HOME"), "HOME", 0)},
		{name: "wide", fields: fields(readerOf("HOME"), "HOME", 1)},
		{name: "no project named", fields: fields(readerOf("HOME"), "", 0)},
		{name: "comments", fields: fields(readerOf("HOME"), "HOME", 0), kinds: []string{"comment"}},
	}
	everyProject := []keywordListSearch{{name: "a reader of every project", fields: fields(apitest.EveryProjectViewer, "", 0)}}
	type answer struct {
		page   []string
		total  int
		capped bool
	}
	answers := func() []answer {
		t.Helper()
		answers := make([]answer, len(searches))
		for at, search := range searches {
			response := totalSearch{name: search.name, served: served, fields: search.fields, kinds: search.kinds}.answer(t, func(*core.SearchParametersFieldsForTest) {})
			answers[at] = answer{resultNames(response), response.Total, response.TotalCapped}
		}
		return answers
	}
	lists, first := readLists(t, database, searches), answers()
	for _, hidden := range []int{1, core.SearchKeywordListRows + 1} {
		apitest.SeedExec(t, database, "rows that the reader may not read", `
			insert into comments (issue_key, author, body, created_at)
			select 'PRIV-1', '{"kind":"user","id":"alice"}', 'aurora sentinel', $1::timestamptz + n * interval '1 hour' from generate_series(1, $2::int) n`,
			keywordRowsEpoch.Add(1000*time.Hour), hidden)
		apitest.DrainSearchItems(t, t.Context(), database)
		for _, moment := range []string{"in the memory of the index", "written out"} {
			if moment == "written out" {
				spillSearchIndexes(t, database)
			}
			now, answered := readLists(t, database, searches), answers()
			for at, search := range searches {
				requireSameList(t, search.name+", hidden rows "+moment, now[at], lists[at])
				if !slices.Equal(answered[at].page, first[at].page) || answered[at].total != first[at].total || answered[at].capped != first[at].capped {
					t.Errorf("%s, hidden rows %s: the answer is %v, want the first one, %v", search.name, moment, answered[at], first[at])
				}
			}
			if held := readLists(t, database, everyProject)[0]; slices.Contains(lists[0], held[0]) {
				t.Errorf("hidden rows %s: the list of a reader of every project begins with %s, which the first reader reads too, so the hidden rows are not the newest", moment, held[0])
			}
		}
	}
}

func shortTextBesideALongOne(t *testing.T, kind string) (database *store.Store, under, over string) {
	t.Helper()
	words := func(bytes int, letters ...string) string {
		var text strings.Builder
		for _, letter := range letters {
			text.WriteString(" " + strings.Repeat(letter, bytes))
		}
		return text.String()
	}
	row := func(kind, text string) keywordRow {
		return keywordRow{kind: kind, project: "HOME", text: text, at: keywordRowsEpoch}
	}
	rows := []keywordRow{
		row("comment", strings.Repeat("aurora ", 5)), row("comment", strings.Repeat("aurora ", 4)),
		row(kind, "aurora"+words(1000, "b", "d", "f", "g")), row(kind, "aurora"+words(820, "b", "d", "f", "g", "h")),
	}
	for filler := range 16 {
		var text strings.Builder
		for at := range 30000 {
			fmt.Fprintf(&text, "w%05d ", at)
		}
		rows = append(rows, row("comment", text.String()+strconv.Itoa(filler)))
	}
	database = newKeywordListWorld(t, rows, "HOME")
	if kind == "document" {
		apitest.SeedExec(t, database, "one name for both documents", `update artifacts set name = 'aurora'`)
		apitest.DrainSearchItems(t, t.Context(), database)
		spillSearchIndexes(t, database)
	}
	if tag, err := database.Pool.Exec(t.Context(), `update search_items_bm25_terms w set length = w.length - 2 from search_items s
		where s.kind = w.kind and s.id = w.id and octet_length(s.text) between 4097 and 5000`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("shorten the stored length of the text over 4,096 bytes: %d rows, %v", tag.RowsAffected(), err)
	}
	var underText, overText, underOwn, overOwn float64
	score := func(bytes string, id *string, text, own *float64) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `with `+core.SearchBM25ProbeForTest()+`
			select c.id, `+core.SearchBM25TextScoreForTest(core.SearchBM25IndexForTest)+`, `+core.SearchKeywordListScoreForTest()+`
			  from (select s.kind, s.id, s.ctid as item from search_items s where s.search @@ 'aurora'::tsquery and octet_length(s.text) between `+bytes+`) c`,
			"aurora").Scan(id, text, own); err != nil {
			t.Fatalf("score the text of %s bytes: %v", bytes, err)
		}
	}
	score("4000 and 4096", &under, &underText, &underOwn)
	score("4097 and 5000", &over, &overText, &overOwn)
	off := (overText - overOwn) / -overText
	if underText >= overText || overOwn >= underOwn || underOwn != underText || off > core.SearchBM25StoredScoreErrorForTest {
		t.Fatalf("the text under 4,096 bytes scores %v and %v of its own, the one over them %v and %v, a part of %v apart: want the first better by its text and the second by its own score, within %v",
			underText, underOwn, overText, overOwn, off, core.SearchBM25StoredScoreErrorForTest)
	}
	return database, under, over
}

// TestALongTextStandsByTheScoreOfItsStoredWords puts two texts beside each other: one just under
// 4,096 bytes, and one just over them, which has stored words. By the index the shorter text is the
// better one. The score of stored words may differ from the text's by searchBM25StoredScoreError;
// here the stored length is two words short, so by its own score the longer text is the better one.
// The keyword list goes by that score at its last place and before it, and so does the list of
// titles among names that score alike.
func TestALongTextStandsByTheScoreOfItsStoredWords(t *testing.T) {
	t.Parallel()
	parameters := keywordListSearch{fields: core.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora"}}.parameters(t)
	read := func(t *testing.T, database *store.Store, rows int) core.SearchBM25ReadForTest {
		t.Helper()
		statement, _ := core.SearchKeywordListReadSQLForTest(core.SearchOneProjectForTest, core.SearchSinceForTest, 0, 0, core.SearchBM25WideForTest,
			core.SearchKeywordListDepthsForTest{Rows: rows, Scan: core.SearchKeywordListScanForTest, KindRows: rows, KindScan: core.SearchKeywordListScanForTest})
		return bm25ReadAnswerOf(t, t.Context(), database, statement, core.SearchBM25WideForTest, parameters)
	}
	t.Run("in the keyword list", func(t *testing.T) {
		t.Parallel()
		database, under, over := shortTextBesideALongOne(t, "comment")
		for _, rows := range []int{3, core.SearchKeywordListRows} {
			want := []string{"comment " + over, "comment " + under}[:min(2, rows-2)]
			if list := bm25BodyList(read(t, database, rows)); len(list) != 2+len(want) || !slices.Equal(list[2:], want) {
				t.Errorf("the list of at most %d rows is %v, want two rows and then %v", rows, list, want)
			}
		}
	})
	t.Run("in the list of titles", func(t *testing.T) {
		t.Parallel()
		database, under, over := shortTextBesideALongOne(t, "document")
		if titles, want := bm25List(read(t, database, core.SearchKeywordListRows), core.SearchListTitleForTest), []string{"document " + over, "document " + under}; !slices.Equal(titles, want) {
			t.Errorf("the list of titles is %v, want %v", titles, want)
		}
	})
}

// TestAnEndlessTextStandsByItsExactScoreInASearchForOneWord puts a text of 70,000 words among short
// ones. In a search for one word, pg_textsearch reads the length of a written text in 16 bits, so its
// score takes a text of more words for a very short one.
func TestAnEndlessTextStandsByItsExactScoreInASearchForOneWord(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(7302, 5))
	var rows []keywordRow
	for _, filler := range []int{4, 9, 30, 60, 120, 20_000, 70_000} {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(2, 0, filler, draw), at: keywordRowsEpoch})
	}
	database := newKeywordListWorld(t, rows, "HOME")
	parameters := keywordListSearch{fields: core.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora"}}.parameters(t)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := core.ReadSearchEngineForTest(ctx, tx, "aurora")
		if err != nil {
			t.Fatal(err)
		}
		want := itemNames(bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, false))
		if len(want) != len(rows) {
			t.Fatalf("%d texts match, want %d", len(want), len(rows))
		}
		read := readKeywordList(t, ctx, tx, parameters)
		requireSameList(t, "a text of 70,000 words", bm25BodyList(read), want)
	})
}

// TestTextsOfOneLengthClassStandAsEqualsInTheKeywordList puts texts of 42 and 43 words beside texts of
// 44 and 45. A written row and the exact score take the length of its class, which starts at 42 and at
// 44, so the two texts of a class are equal and the newer one stands first. A row in the index's memory
// has the score of its true length there, so the list has to be the same with the longer text of each
// class written out and with it still in the memory.
func TestTextsOfOneLengthClassStandAsEqualsInTheKeywordList(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(7302, 6))
	row := func(words int) keywordRow {
		return keywordRow{kind: "comment", project: "HOME", text: keywordText(1, 0, words-1, draw), at: keywordRowsEpoch.Add(time.Duration(words) * time.Hour)}
	}
	for _, longerInMemory := range []bool{false, true} {
		shorter, longer := []keywordRow{row(42), row(44)}, []keywordRow{row(43), row(45)}
		if !longerInMemory {
			shorter, longer = append(shorter, longer...), nil
		}
		database := newKeywordListWorld(t, shorter, "HOME")
		for _, later := range longer {
			apitest.SeedExec(t, database, "a text in the index's memory", `insert into comments (issue_key, author, body, created_at) values ('HOME-1', '{"kind":"user","id":"alice"}', $1, $2)`, later.text, later.at)
		}
		apitest.DrainSearchItems(t, t.Context(), database)
		for _, wideRows := range []int{1, 1 << 20} {
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				var noted int
				if err := tx.QueryRow(ctx, `select count(*) from search_items_unwritten`).Scan(&noted); err != nil || noted != len(longer) {
					t.Fatalf("%d rows are noted in the index's memory (%v), want %d", noted, err, len(longer))
				}
				engine, err := core.ReadSearchEngineForTest(ctx, tx, "aurora")
				if err != nil {
					t.Fatal(err)
				}
				best := bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, false)
				var order []int
				for _, item := range best {
					order = append(order, int(item.written.Sub(keywordRowsEpoch).Hours()))
				}
				if want := []int{43, 42, 45, 44}; !slices.Equal(order, want) || best[0].exact != best[1].exact || best[2].exact != best[3].exact || best[1].exact == best[2].exact {
					t.Fatalf("by their exact scores the texts stand %v with %v, want %v in two classes of equal score", order, best, want)
				}
				read := readKeywordList(t, ctx, tx, keywordListSearch{fields: core.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora", WideRows: wideRows}}.parameters(t))
				requireSameList(t, fmt.Sprintf("longer texts in memory %t, wide from %d rows on", longerInMemory, wideRows), bm25BodyList(read), itemNames(best))
			})
		}
	}
}

// TestEqualScoresOfAKindsIndexAreNoTieWhereTheSharedIndexTellsThemApart gives two comments the same
// score in the index of comments, where both words are as frequent, although each holds another word
// twice. Over all kinds one of the words is rarer, so its comment is the better one, and the narrow read
// has to list it first although it is the older one.
func TestEqualScoresOfAKindsIndexAreNoTieWhereTheSharedIndexTellsThemApart(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(7302, 7))
	filler := keywordFiller(9, draw)
	rows := []keywordRow{
		{kind: "comment", project: "HOME", text: "aurora tidewater tidewater " + filler, at: keywordRowsEpoch},
		{kind: "comment", project: "HOME", text: "aurora aurora tidewater " + filler, at: keywordRowsEpoch.Add(time.Hour)},
	}
	for range 12 {
		rows = append(rows, keywordRow{kind: "message", project: "HOME", text: keywordText(1, 0, 12, draw), at: keywordRowsEpoch})
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordFiller(12, draw), at: keywordRowsEpoch})
	}
	database := newKeywordListWorld(t, rows, "HOME")
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := core.ReadSearchEngineForTest(ctx, tx, keywordListQuery)
		if err != nil {
			t.Fatal(err)
		}
		best := bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, true)
		if len(best) != 14 || best[0].ownExact != best[1].ownExact || best[0].exact == best[1].exact || !best[0].written.Before(best[1].written) {
			t.Fatalf("the two comments stand %v, want equal scores of their own index, and the older one first by the shared index", best[:2])
		}
		read := readKeywordList(t, ctx, tx, keywordListSearch{fields: core.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}}.parameters(t))
		requireSameList(t, "two comments of equal score in their own index", bm25BodyList(read), itemNames(best))
	})
}
