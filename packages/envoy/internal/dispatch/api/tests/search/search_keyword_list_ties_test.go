//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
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

func readLists(t *testing.T, database *store.Store, searches []keywordListSearch, lists core.SearchKeywordListsForTest) [][]string {
	t.Helper()
	read := make([][]string, len(searches))
	for at, search := range searches {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			read[at] = bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, lists)))
		})
	}
	return read
}

// TestAJoinOfAnIndexsPiecesLeavesTheKeywordListAsItWas joins the three pieces of each keyword index
// that hold more rows of one score than the list keeps. No row changes, so the list must not either:
// it holds the rows written last, then those of the lower id. The control is the read with a list for
// each kind, which takes equal rows as the index gives them.
func TestAJoinOfAnIndexsPiecesLeavesTheKeywordListAsItWas(t *testing.T) {
	t.Parallel()
	const pieces = 3
	database := newKeywordListWorld(t, nil, "HOME")
	indexes := []string{searchkit.SearchBM25IndexForTest, searchkit.SearchBM25KindIndexForTest("comment")}
	seedEqualRowsInPieces(t, database, pieces, indexes...)
	everyProject := searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}
	home := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	searches := []keywordListSearch{
		{name: "wide", fields: everyProject, path: pathOneWide},
		{name: "narrow", fields: home, path: pathOneNarrow},
		{name: "comments, wide", fields: everyProject, kinds: []string{"comment"}, path: pathOneWide},
		{name: "comments, narrow", fields: home, kinds: []string{"comment"}, path: pathOneNarrow},
	}
	before, controlsBefore := readLists(t, database, searches, oneList), readLists(t, database, searches, kindLists)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, keywordListQuery)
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
	after, controlsAfter := readLists(t, database, searches, oneList), readLists(t, database, searches, kindLists)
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
	handler, database, _, served := testserver.NewRegisteredTestServer(t, serverOnLists(oneList))
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	seedEqualRowsInPieces(t, database, 3)
	fields := func(viewer model.Viewer, project string, wideRows int) searchkit.SearchParametersFieldsForTest {
		return searchkit.SearchParametersFieldsForTest{Viewer: viewer, Project: project, WideRows: wideRows, Text: keywordListQuery}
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
			response := totalSearch{name: search.name, served: served, fields: search.fields, kinds: search.kinds}.answer(t, oneList, func(*searchkit.SearchParametersFieldsForTest) {})
			answers[at] = answer{resultNames(response), response.Total, response.TotalCapped}
		}
		return answers
	}
	lists, first := readLists(t, database, searches, oneList), answers()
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
			now, answered := readLists(t, database, searches, oneList), answers()
			for at, search := range searches {
				requireSameList(t, search.name+", hidden rows "+moment, now[at], lists[at])
				if !slices.Equal(answered[at].page, first[at].page) || answered[at].total != first[at].total || answered[at].capped != first[at].capped {
					t.Errorf("%s, hidden rows %s: the answer is %v, want the first one, %v", search.name, moment, answered[at], first[at])
				}
			}
			if held := readLists(t, database, everyProject, oneList)[0]; slices.Contains(lists[0], held[0]) {
				t.Errorf("hidden rows %s: the list of a reader of every project begins with %s, which the first reader reads too, so the hidden rows are not the newest", moment, held[0])
			}
		}
	}
}

// TestHiddenRowsInATieOfThousandsOfRowsChangeNothingInTheReadersList gives the reader more rows of
// one score than four scans of a kind read, each four times as deep as the one before, and adds as
// many rows of that score that they may not read, at times between theirs. Their list holds the rows
// written last before the hidden rows come, after them, and after the pieces of each index are joined.
func TestHiddenRowsInATieOfThousandsOfRowsChangeNothingInTheReadersList(t *testing.T) {
	t.Parallel()
	const equal = 6700
	started := time.Now()
	database := newKeywordListWorld(t, nil, "HOME", "PRIV")
	t.Logf("hidden tie setup: %s", time.Since(started))
	indexes := []string{searchkit.SearchBM25IndexForTest, searchkit.SearchBM25KindIndexForTest("comment")}
	for _, index := range indexes {
		apitest.SeedExec(t, database, index+" without joins of its own", `alter index `+index+` set (compaction = 'manual')`)
	}
	ctx := context.Background()
	tracked, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open a private connection for the comment seed profile: %v", err)
	}
	defer tracked.Close(ctx)
	if _, err := tracked.Exec(ctx, `set track_functions = 'pl'`); err != nil {
		t.Fatalf("enable timings through the comment seed commits: %v", err)
	}
	seed := func(project string) {
		t.Helper()
		for part := range 2 {
			started := time.Now()
			var executed time.Duration
			if err := storetest.WithoutStatementTimeout(ctx, tracked, func(tx pgx.Tx) error {
				statementStarted := time.Now()
				tag, err := tx.Exec(ctx, `
				insert into comments (issue_key, author, body, created_at)
				select $1 || '-1', '{"kind":"user","id":"alice"}', 'aurora sentinel', $2::timestamptz + abs(hashint4(n)) % 2000 * interval '1 hour' from generate_series($3::int + 1, $3::int + $4::int) n`,
					project, keywordRowsEpoch, part*equal/2, equal/2)
				executed = time.Since(statementStarted)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != equal/2 {
					return fmt.Errorf("inserted %d rows, want %d", tag.RowsAffected(), equal/2)
				}
				return nil
			}); err != nil {
				t.Fatalf("profile the %s comment seed: %v", project, err)
			}
			inserted := time.Now()
			t.Logf("hidden tie seed transaction %s part %d: rows %d, statement %s, transaction %s", project, part+1, equal/2, executed, inserted.Sub(started))
			apitest.DrainSearchItems(t, t.Context(), database)
			drained := time.Now()
			spillSearchIndexes(t, database)
			t.Logf("hidden tie %s part %d: insert %s, drain %s, spill %s", project, part+1, inserted.Sub(started), drained.Sub(inserted), time.Since(drained))
		}
	}
	home := func(wideRows int) searchkit.SearchParametersFieldsForTest {
		return searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", WideRows: wideRows, Text: "aurora"}
	}
	searches := []keywordListSearch{
		{name: "wide", fields: home(1)},
		{name: "narrow", fields: home(0)},
		{name: "comments, wide", fields: home(1), kinds: []string{"comment"}},
		{name: "comments, narrow", fields: home(0), kinds: []string{"comment"}},
	}
	seed("HOME")
	newest := func(rows int) (names []string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select array_agg(kind || ' ' || id order by written_at desc, id) from (
			select kind, id, written_at from search_items where project_key = 'HOME' and search @@ 'aurora' order by written_at desc, id limit $1) s`, rows).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	started = time.Now()
	want := [][]string{newest(core.SearchKeywordListRows), newest(contracts.SearchKindDepth), newest(contracts.SearchKindDepth), newest(contracts.SearchKindDepth)}
	t.Logf("hidden tie four expected lists: %s", time.Since(started))
	requireNewest := func(moment string) {
		t.Helper()
		started := time.Now()
		defer func() { t.Logf("hidden tie four reader lists %s: %s", moment, time.Since(started)) }()
		for at, list := range readLists(t, database, searches, oneList) {
			requireSameList(t, searches[at].name+", "+moment, list, want[at])
		}
	}
	requireNewest("before the hidden rows")
	seed("PRIV")
	requireNewest("beside the hidden rows")
	for _, index := range indexes {
		started := time.Now()
		apitest.SeedExec(t, database, "the join of "+index, `select bm25_force_merge($1::text)`, index)
		t.Logf("hidden tie index join %s: %s", index, time.Since(started))
	}
	requireNewest("after the join")
	started = time.Now()
	if all := readLists(t, database, []keywordListSearch{{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora", WideRows: 1}}}, oneList)[0]; slices.Equal(all, want[0]) {
		t.Error("control: the list of a reader of every project holds no hidden row, so the hidden rows are not in the tie")
	}
	t.Logf("hidden tie unrestricted reader: %s", time.Since(started))
	if _, err := tracked.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush comment seed function statistics: %v", err)
	}
	rows, err := tracked.Query(ctx, `select funcname, calls, total_time, self_time
		from pg_stat_user_functions where schemaname = 'public' and calls > 0 order by total_time desc, funcid`)
	if err != nil {
		t.Fatalf("read comment seed function statistics: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var calls int64
		var total, self float64
		if err := rows.Scan(&name, &calls, &total, &self); err != nil {
			t.Fatalf("scan one comment seed function: %v", err)
		}
		t.Logf("hidden tie seed function %s calls=%d total_ms=%.3f self_ms=%.3f", name, calls, total, self)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("finish comment seed function statistics: %v", err)
	}
}

// TestAKindsScanEndsWhereItsHundredBestAreSettled reads the plan of a search in one project with 1,500
// matching comments. The scan of their index ends behind the hundredth row and those that score as it
// does, and goes on by one row for each of the forty best rows that changed since the index was
// written out, because their own scores take the place of the index's. It looks each changed row up by
// its kind and id, also while nothing is noted and PostgreSQL guesses that much is, and while
// thousands are.
func TestAKindsScanEndsWhereItsHundredBestAreSettled(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(23, 23))
	const matches, changed, alike = 1500, 40, 40
	rows := make([]keywordRow, matches)
	for at := range rows {
		rows[at] = keywordRow{kind: "comment", project: "HOME", text: keywordText(1+draw.IntN(5), 0, 3+draw.IntN(200), draw), at: keywordRowsEpoch}
	}
	for at := range changed {
		rows[at].text = keywordText(9, 0, 1+at%3, draw)
	}
	database := newKeywordListWorld(t, rows, "HOME")
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	search := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: "aurora"}, path: pathOneNarrow}
	index := searchkit.SearchBM25KindIndexForTest("comment")
	scanned := func(moment string) (rows float64) {
		t.Helper()
		parameters := search.parameters(t, oneList)
		sent, _ := searchkit.SearchParametersBm25ReadForTest(parameters, searchkit.SearchBM25NarrowForTest)
		plan := testserver.ExplainBM25ReadOnCurrentItems(t, t.Context(), database, "explain (analyze, format json) ", sent, searchkit.SearchBM25NarrowForTest, parameters)
		scans, looks := 0, 0
		for _, node := range explaintest.Nodes(t, plan) {
			switch {
			case node.Index == index && node.OrderBy != "":
				scans, rows = scans+1, node.Rows
			case node.Index == "search_items_pkey":
				if strings.Contains(node.IndexCond, "(id = u.id)") {
					looks++
				}
				if !strings.Contains(node.IndexCond, "(kind = ") || !strings.Contains(node.IndexCond, "(id = ") {
					t.Errorf("%s: %s reads the items on %q, want the kind and the id of one row", moment, node, node.IndexCond)
				}
			}
		}
		if scans != 1 || looks == 0 {
			t.Fatalf("%s: the plan has %d ordered scans of %s and %d looks at the changed rows, want one and some:\n%s", moment, scans, index, looks, explaintest.Outline(t, plan))
		}
		return rows
	}
	if read := scanned("written out"); read < contracts.SearchKindDepth || read > contracts.SearchKindDepth+alike {
		t.Errorf("the scan reads %.0f of %d matching rows, want %d and at most %d that score alike", read, matches, contracts.SearchKindDepth, alike)
	}
	apitest.SeedExec(t, database, "the best comments again", `update comments set body = body || ' again' where body ~ '^(aurora ){9}'`)
	apitest.DrainSearchItems(t, t.Context(), database)
	if read := scanned("beside changed rows"); read < contracts.SearchKindDepth+changed || read > contracts.SearchKindDepth+changed+alike {
		t.Errorf("the scan reads %.0f rows beside %d changed ones, want %d and at most %d that score alike", read, changed, contracts.SearchKindDepth+changed, alike)
	}
	apitest.SeedExec(t, database, "notes of rows that are gone", `insert into search_items_unwritten (kind, id, written) select 'comment', 'gone-' || n, pg_current_xact_id() from generate_series(1, 3000) n`)
	apitest.SeedExec(t, database, "their number for the planner", `analyze search_items_unwritten`)
	if read := scanned("beside many notes"); read < contracts.SearchKindDepth+changed || read > contracts.SearchKindDepth+changed+alike {
		t.Errorf("the scan reads %.0f rows beside the notes of 3,000 rows that are gone, want them to change nothing", read)
	}
	apitest.SeedExec(t, database, "very many more", `insert into search_items_unwritten (kind, id, written) select 'comment', 'gone-' || n, pg_current_xact_id() from generate_series(3001, 60000) n`)
	apitest.SeedExec(t, database, "their number for the planner", `analyze search_items_unwritten`)
	apitest.SeedExec(t, database, "their clearing, which the planner is not told of", `delete from search_items_unwritten where id like 'gone-%'`)
	if read := scanned("after very many notes"); read < contracts.SearchKindDepth+changed || read > contracts.SearchKindDepth+changed+alike {
		t.Errorf("the scan reads %.0f rows after 60,000 notes are cleared, want them to change nothing", read)
	}
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, search.fields.Text)
		if err != nil {
			t.Fatal(err)
		}
		requireSameList(t, "beside changed rows", bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, oneList))), itemNames(bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, true)))
	})
}

// TestAKindWithFewMatchesOfAConditionIsListedWithoutItsScan searches for a phrase, and for the words
// of one author, that hold around a hundred and twenty comments. Up to that
// number the read takes every match by itself and lists the best hundred of them. Past it, the scan
// lists them. Either way the list is the exhaustive one, and the read of a phrase gives its total to a reader of
// every project.
func TestAKindWithFewMatchesOfAConditionIsListedWithoutItsScan(t *testing.T) {
	t.Parallel()
	const depth = core.SearchKeywordListMatches
	counts := []int{contracts.SearchKindDepth - 1, contracts.SearchKindDepth, contracts.SearchKindDepth + 1, depth - 1, depth, depth + 1}
	draw := rand.New(rand.NewPCG(19, 19))
	pair := func(at int) (string, string) {
		letter := string(rune('a' + at))
		return "vandorq" + letter, "mistelk" + letter
	}
	var rows []keywordRow
	for at, count := range counts {
		first, second := pair(at)
		for range count {
			rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: first + " " + second + " " + keywordFiller(draw.IntN(60), draw), at: keywordRowsEpoch.Add(time.Duration(draw.IntN(40)) * time.Hour)})
		}
		for range 2 * depth {
			rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: second + " " + keywordFiller(1+draw.IntN(60), draw) + " " + first, at: keywordRowsEpoch.Add(time.Duration(draw.IntN(40)) * time.Hour)})
		}
	}
	database := newKeywordListWorld(t, rows, "HOME")
	apitest.SeedExec(t, database, "bob writes the comments that hold the phrase", `update comments set author = '{"kind":"user","id":"bob"}' where body ~ '^vandorq'`)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	scansTheComments := func(parameters searchkit.SearchParametersForTest) (scanned bool) {
		t.Helper()
		parameters = onLists(t, database, parameters, oneList)
		sent, _ := searchkit.SearchParametersBm25ReadForTest(parameters, searchkit.SearchBM25NarrowForTest)
		plan := testserver.ExplainBM25ReadOnCurrentItems(t, t.Context(), database, "explain (analyze, format json) ", sent, searchkit.SearchBM25NarrowForTest, parameters)
		scans := 0
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Index == searchkit.SearchBM25KindIndexForTest("comment") && node.OrderBy != "" {
				scans, scanned = scans+1, scanned || node.Rows > 0
			}
		}
		if scans == 0 {
			t.Fatalf("the plan holds no scan of the comments' index:\n%s", explaintest.Outline(t, plan))
		}
		return scanned
	}
	for at, count := range counts {
		first, second := pair(at)
		home := searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Project: "HOME", Text: fmt.Sprintf(`"%s %s"`, first, second)}
		author := home
		author.Text, author.Author = first+" "+second, "bob"
		phrase := map[string]bool{}
		for _, search := range []keywordListSearch{
			{name: "the phrase", fields: home, path: pathOneNarrow},
			{name: "the phrase in comments", fields: home, kinds: []string{"comment"}, path: pathOneNarrow},
			{name: "the author's rows", fields: author, path: pathOneAuthor},
		} {
			name := fmt.Sprintf("%s, %d matches", search.name, count)
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, search.fields.Text)
				if err != nil {
					t.Fatal(err)
				}
				all := scoredItems(t, ctx, tx, engine, []string{"HOME"})
				if search.path == pathOneAuthor {
					all = slices.DeleteFunc(all, func(item scoredItem) bool { return !phrase[item.id] })
				}
				if len(all) != count {
					t.Fatalf("%s: %d rows match, want the fixture's %d", name, len(all), count)
				}
				for _, item := range all {
					phrase[item.id] = true
				}
				read := readKeywordList(t, ctx, tx, search.parameters(t, oneList))
				if path := searchkit.SearchBM25ReadPathForTest(&read); path != search.path {
					t.Errorf("%s: read on the path %q, want %q", name, path, search.path)
				}
				requireSameList(t, name, bm25BodyList(read), itemNames(bestItems(all, search.kinds, true)))
				if search.path == pathOneAuthor {
					return
				}
				if scanned := scansTheComments(search.parameters(t, oneList)); scanned != (count > depth) {
					t.Errorf("%s: the scan of the comments' index is run: %t, want it only past %d matches", name, scanned, depth)
				}
				if total := *searchkit.SearchBM25ReadMatchedForTest(&read); total == nil || *total != int64(count) {
					t.Errorf("%s: the read gives the total %v, want %d of its own", name, total, count)
				}
			})
		}
	}
}

func differentWords(count int) string {
	var text strings.Builder
	for at := range count {
		fmt.Fprintf(&text, "w%05d ", at)
	}
	return strings.TrimSpace(text.String())
}

func shortTextBesideALongOne(t *testing.T, kind string, wordsShort int) (database *store.Store, better, worse string) {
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
		rows = append(rows, row("comment", differentWords(30000)+" "+strconv.Itoa(filler)))
	}
	database = newKeywordListWorld(t, rows, "HOME")
	if kind == "document" {
		apitest.SeedExec(t, database, "one name for both documents", `update artifacts set name = 'aurora'
			where id::text in (select id from search_items where kind = 'document' and search @@ 'aurora'::tsquery)`)
		apitest.DrainSearchItems(t, t.Context(), database)
		spillSearchIndexes(t, database)
	}
	if tag, err := database.Pool.Exec(t.Context(), `update search_items_bm25_terms w set length = w.length - $1 from search_items s
		where s.kind = w.kind and s.id = w.id and octet_length(s.text) between 4097 and 5000`, wordsShort); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("shorten the stored length of the text over 4,096 bytes: %d rows, %v", tag.RowsAffected(), err)
	}
	var under, over string
	var underText, overText, underOwn, overOwn, margin float64
	score := func(bytes string, id *string, text, own *float64) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `with `+searchkit.SearchBM25ProbeForTest()+`, `+core.SearchKeywordListLengthStepsForTest()+`
			select c.id, `+searchkit.SearchBM25TextScoreForTest(searchkit.SearchBM25IndexForTest)+`, `+searchkit.SearchKeywordListScoreForTest()+`, `+searchkit.SearchKeywordListUnseenForTest+`
			  from (select s.kind, s.id, s.ctid as item from search_items s where s.search @@ 'aurora'::tsquery and octet_length(s.text) between `+bytes+`) c`,
			"aurora").Scan(id, text, own, &margin); err != nil {
			t.Fatalf("score the text of %s bytes: %v", bytes, err)
		}
	}
	score("4000 and 4096", &under, &underText, &underOwn)
	score("4097 and 5000", &over, &overText, &overOwn)
	longIsBetter := wordsShort > 0
	apart := max(overText-underText, math.Abs(overText-overOwn), math.Abs(underText-underOwn)) / -overText
	if underText >= overText || (overOwn < underOwn) != longIsBetter || apart > margin {
		t.Fatalf("the text under 4,096 bytes scores %v and %v of its own, the one over them %v and %v, a part of %v apart: want the first better by its text, the second better by its own score: %t, all within %v",
			underText, underOwn, overText, overOwn, apart, longIsBetter, margin)
	}
	if longIsBetter {
		return database, over, under
	}
	return database, under, over
}

// TestALongTextStandsByTheScoreOfItsStoredWords puts two texts beside each other: one just under
// 4,096 bytes, and one just over them, which has stored words. By the index the shorter text is the
// better one. The index's score of a text may differ from the exact one by SearchKeywordListUnseen, so
// either text can be the better one by its exact score: the longer one where its stored length is two
// words short, the shorter one where it is right. The keyword list goes by the exact score at its last
// place and before it, and so does the list of titles among names that score alike.
func TestALongTextStandsByTheScoreOfItsStoredWords(t *testing.T) {
	t.Parallel()
	parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora"}}.parameters(t, oneList)
	read := func(t *testing.T, database *store.Store, rows int) searchkit.SearchBM25ReadForTest {
		t.Helper()
		statement, _ := searchkit.SearchKeywordListReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, 0, 0, searchkit.SearchBM25WideForTest,
			core.SearchKeywordListDepthsForTest{Rows: rows, Scan: searchkit.SearchKeywordListScanForTest, KindRows: rows, KindScan: searchkit.SearchKeywordListScanForTest})
		return bm25ReadAnswerOf(t, t.Context(), database, statement, searchkit.SearchBM25WideForTest, parameters)
	}
	for _, wordsShort := range []int{2, 0} {
		t.Run(fmt.Sprintf("in the keyword list, %d words short", wordsShort), func(t *testing.T) {
			t.Parallel()
			database, better, worse := shortTextBesideALongOne(t, "comment", wordsShort)
			for _, rows := range []int{3, core.SearchKeywordListRows} {
				want := []string{"comment " + better, "comment " + worse}[:min(2, rows-2)]
				if list := bm25BodyList(read(t, database, rows)); len(list) != 2+len(want) || !slices.Equal(list[2:], want) {
					t.Errorf("the list of at most %d rows is %v, want two rows and then %v", rows, list, want)
				}
			}
		})
		t.Run(fmt.Sprintf("in the list of titles, %d words short", wordsShort), func(t *testing.T) {
			t.Parallel()
			database, better, worse := shortTextBesideALongOne(t, "document", wordsShort)
			if titles, want := bm25List(read(t, database, core.SearchKeywordListRows), searchkit.SearchListTitleForTest), []string{"document " + better, "document " + worse}; !slices.Equal(titles, want) {
				t.Errorf("the list of titles is %v, want %v", titles, want)
			}
		})
	}
}

// TestAnEndlessTextStandsByItsExactScoreInASearchForOneWord puts a text of 70,000 words among short
// ones. In a search for one word, pg_textsearch reads the length of a written text in 16 bits, so its
// score takes a text of more words for a very short one.
func TestAnEndlessTextStandsByItsExactScoreInASearchForOneWord(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(7302, 5))
	var rows []keywordRow
	for _, filler := range []int{4, 9, 30, 60, 120, 20_000} {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(2, 0, filler, draw), at: keywordRowsEpoch})
	}
	rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: "aurora aurora " + differentWords(70_000), at: keywordRowsEpoch})
	database := newKeywordListWorld(t, rows, "HOME")
	var longest int
	if err := database.Pool.QueryRow(t.Context(), `select max(length) from search_items_bm25_terms`).Scan(&longest); err != nil || longest <= math.MaxUint16 {
		t.Fatalf("the longest text counts %d words (%v), want more than 16 bits hold", longest, err)
	}
	parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora"}}.parameters(t, oneList)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, "aurora")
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
				engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, "aurora")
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
				read := readKeywordList(t, ctx, tx, keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora", WideRows: wideRows}}.parameters(t, oneList))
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
		engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, keywordListQuery)
		if err != nil {
			t.Fatal(err)
		}
		best := bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, true)
		if len(best) != 14 || best[0].ownExact != best[1].ownExact || best[0].exact == best[1].exact || !best[0].written.Before(best[1].written) {
			t.Fatalf("the two comments stand %v, want equal scores of their own index, and the older one first by the shared index", best[:2])
		}
		read := readKeywordList(t, ctx, tx, keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Project: "HOME", WideRows: 1 << 20}}.parameters(t, oneList))
		if path := searchkit.SearchBM25ReadPathForTest(&read); path != pathOneNarrow {
			t.Errorf("read on the path %q, want %q", path, pathOneNarrow)
		}
		requireSameList(t, "two comments of equal score in their own index", bm25BodyList(read), itemNames(best))
	})
}

// TestTextsWithAndWithoutStoredWordsStandAsEquals puts two texts beside each other that hold each word
// equally often: one just under 4,096 bytes, and one just over them, which has stored words. Their
// exact scores are equal, so the newer one stands first, whichever it is, in the list and at its last
// place.
func TestTextsWithAndWithoutStoredWordsStandAsEquals(t *testing.T) {
	t.Parallel()
	text := func(bytes int) string {
		words := []string{"aurora", "tidewater", "tidewater"}
		for _, letter := range []string{"b", "d", "f", "g"} {
			words = append(words, strings.Repeat(letter, bytes))
		}
		return strings.Join(words, " ")
	}
	comments := []string{"comment"}
	onlyComments, _ := search.ParseSearchKindsForTest(comments)
	for _, storedIsNewer := range []bool{true, false} {
		t.Run(fmt.Sprintf("the text with stored words is newer %t", storedIsNewer), func(t *testing.T) {
			t.Parallel()
			draw := rand.New(rand.NewPCG(7302, 8))
			row := func(text string, hours int) keywordRow {
				return keywordRow{kind: "comment", project: "HOME", text: text, at: keywordRowsEpoch.Add(time.Duration(hours) * time.Hour)}
			}
			stored := 1
			if storedIsNewer {
				stored = 3
			}
			rows := []keywordRow{row(strings.Repeat("aurora tidewater ", 4), 0), row(text(1000), 2), row(text(1050), stored)}
			for range 30 {
				rows = append(rows, row(keywordFiller(80, draw), 0), keywordRow{kind: "message", project: "HOME", text: keywordText(1, 0, 60, draw), at: keywordRowsEpoch})
			}
			database := newKeywordListWorld(t, rows, "HOME")
			var want []string
			var held int
			if err := database.Pool.QueryRow(t.Context(), `
				select array_agg(s.kind || ' ' || s.id order by s.written_at = $1 desc, s.written_at desc), count(w.id)
				  from search_items s left join search_items_bm25_terms w on w.kind = s.kind and w.id = s.id
				 where s.kind = 'comment' and s.search @@ 'aurora'::tsquery`, keywordRowsEpoch).Scan(&want, &held); err != nil || len(want) != 3 || held != 1 {
				t.Fatalf("the comments are %v, %d of them with stored words (%v), want three and one", want, held, err)
			}
			for _, words := range []string{"aurora", keywordListQuery} {
				for _, kinds := range [][]string{nil, comments} {
					fields := searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Project: "HOME", Text: words}
					for _, wideRows := range []int{1, 1 << 20} {
						fields.WideRows = wideRows
						inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
							read := readKeywordList(t, ctx, tx, keywordListSearch{fields: fields, kinds: kinds}.parameters(t, oneList))
							if list := bm25BodyList(read); len(list) < 3 || !slices.Equal(list[:3], want) {
								t.Errorf("%q in %v on the path %q begins with %v, want %v", words, kinds, searchkit.SearchBM25ReadPathForTest(&read), list[:min(3, len(list))], want)
							}
						})
					}
				}
				cut := core.SearchKeywordListDepthsForTest{Rows: 2, Scan: searchkit.SearchKeywordListScanForTest, KindRows: 2, KindScan: searchkit.SearchKeywordListScanForTest}
				for _, last := range []struct {
					kinds []string
					mask  searchkit.SearchKindsForTest
					path  searchkit.SearchBM25PathForTest
				}{{nil, 0, searchkit.SearchBM25WideForTest}, {comments, onlyComments, searchkit.SearchBM25WideForTest}, {comments, onlyComments, searchkit.SearchBM25NarrowForTest}} {
					statement, _ := searchkit.SearchKeywordListReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, last.mask, 0, last.path, cut)
					parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: words}, kinds: last.kinds}.parameters(t, oneList)
					if list := bm25BodyList(bm25ReadAnswerOf(t, t.Context(), database, statement, last.path, parameters)); !slices.Equal(list, want[:2]) {
						t.Errorf("the best two rows for %q in %v, path %v, are %v, want %v", words, last.kinds, last.path, list, want[:2])
					}
				}
			}
		})
	}
}

// TestTheLengthClassesOfTheKeywordListAreTheIndexs compares the class that the keyword list gives a
// length with search_items_bm25_fieldnorm, at each step of the classes and one word to each side.
func TestTheLengthClassesOfTheKeywordListAreTheIndexs(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	var lengths, wrong int
	if err := database.Pool.QueryRow(t.Context(), `with `+core.SearchKeywordListLengthStepsForTest()+`
		select count(*), count(*) filter (where `+core.SearchKeywordListLengthOfForTest("n.words")+` is distinct from search_items_bm25_fieldnorm(n.words))
		  from (select step + beside as words from `+core.SearchKeywordListLengthsForTest+` cross join lateral unnest(steps) step cross join generate_series(-1, 1) beside) n
		 where n.words >= 0`).Scan(&lengths, &wrong); err != nil || lengths != 3*256-1 || wrong != 0 {
		t.Errorf("%d of %d lengths stand in another class than the index's (%v), want none of %d", wrong, lengths, err, 3*256-1)
	}
}

// TestTheExactScoreLiesWithinItsMarginOfTheIndexs scores texts of many lengths and word counts, with
// stored words and without, beside other texts of 8, 300 and 30,000 words, whose mean length sets the
// margin, by the index over every kind and by each kind's own. The scan of an index chooses the rows
// that are scored exactly, so an exact score farther from the index's than the margin could lose a row.
func TestTheExactScoreLiesWithinItsMarginOfTheIndexs(t *testing.T) {
	t.Parallel()
	for _, others := range []int{8, 300, 30000} {
		t.Run(fmt.Sprintf("other texts of %d words", others), func(t *testing.T) {
			t.Parallel()
			draw := rand.New(rand.NewPCG(7302, uint64(others)))
			var rows []keywordRow
			for at := range 220 {
				text := strings.Repeat("harbor ", draw.IntN(4)) + keywordText(draw.IntN(7), draw.IntN(7), 1+draw.IntN(3<<(at%11)), draw)
				rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: text, at: keywordRowsEpoch})
			}
			own := []string{"comment", "message"}
			for at := range min(max(16, 100_000/others), 4000) {
				rows = append(rows, keywordRow{kind: own[at%2], project: "HOME", text: differentWords(others), at: keywordRowsEpoch})
			}
			database := newKeywordListWorld(t, rows, "HOME")
			exact, unseen := searchkit.SearchKeywordListExactForTest(nil)
			ownExact, ownUnseen := searchkit.SearchKeywordListExactForTest(own)
			type scoring struct{ index, exact, byIndex, unseen, words string }
			var scorings []scoring
			for _, words := range []string{"aurora", keywordListQuery, "aurora aurora harbor", "tidewater aurora harbor padaa padbc padde w00001"} {
				scorings = append(scorings, scoring{"the shared index", exact, searchkit.SearchBM25TextScoreForTest(searchkit.SearchBM25IndexForTest), unseen, words},
					scoring{"each kind's own index", ownExact, searchkit.SearchKeywordListOwnTextScoreForTest(), ownUnseen, words})
			}
			for _, by := range scorings {
				var matches, stored, differ int
				var apart, margin float64
				if err := database.Pool.QueryRow(t.Context(), `with `+searchkit.SearchBM25ProbeForTest()+`, `+core.SearchKeywordListLengthStepsForTest()+`, `+searchkit.SearchKeywordListOwnProbesForTest(own)+`
					select count(*), count(*) filter (where scored.stored), count(*) filter (where scored.exact <> scored.index), max(abs(scored.exact - scored.index) / abs(scored.index)), max(scored.margin)
					  from (select `+by.exact+` as exact, `+by.byIndex+` as index,
					               exists (select from search_items_bm25_terms w where w.kind = c.kind and w.id = c.id) as stored, `+by.unseen+` as margin
					          from (select s.kind, s.id, s.ctid as item from search_items s where s.search @@ `+searchkit.SearchBM25AnyWordForTest("$1")+`) c) scored`,
					by.words).Scan(&matches, &stored, &differ, &apart, &margin); err != nil {
					t.Fatal(err)
				}
				t.Logf("%s, %q: %d texts, %d with stored words, the farthest at %.3g of a margin of %.3g", by.index, by.words, matches, stored, apart, margin)
				if stored == 0 || stored == matches || differ == 0 || apart > margin {
					t.Errorf("%s, %q: of %d texts %d have stored words and %d another score than the index's, the farthest %v apart, want some of each and at most %v", by.index, by.words, matches, stored, differ, apart, margin)
				}
			}
		})
	}
}

// TestATitleBesideACutRowOfAnotherKindStandsByItsExactScore names two kinds and lists the best row of
// each. The issue past that place has a title that scores as the document's does, so the titles stand
// by the scores of their texts. The two scores lie within the margin, and the issue's is the better one.
func TestATitleBesideACutRowOfAnotherKindStandsByItsExactScore(t *testing.T) {
	t.Parallel()
	const title = "aurora bbbb dddd ffff gggg"
	rows := []keywordRow{
		{kind: "issue", project: "HOME", text: "aurora aurora aurora aurora", at: keywordRowsEpoch},
		{kind: "document", project: "HOME", text: "aurora hhhh", at: keywordRowsEpoch.Add(time.Hour)},
	}
	for filler := range 16 {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: differentWords(30000) + " " + strconv.Itoa(filler), at: keywordRowsEpoch})
	}
	handler, database, _ := testserver.NewTestServer(t, serverOnLists(oneList))
	apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
	apitest.CreateSearchIssue(t, handler, "HOME", title, "aurora")
	seedKeywordRows(t, database, rows)
	apitest.SeedExec(t, database, "the issue's title as the document's name", `update artifacts set name = $1 where slug = 'doc-1'`, title)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	var want []string
	var scores []float64
	var margin float64
	var titleScores int
	if err := database.Pool.QueryRow(t.Context(), `with `+searchkit.SearchBM25ProbeForTest()+`, `+core.SearchKeywordListLengthStepsForTest()+`
		select array_agg(scored.kind || ' ' || scored.id order by scored.kind desc), array_agg(scored.score order by scored.kind desc), max(scored.margin), count(distinct scored.title)
		  from (select c.kind, c.id, `+searchkit.SearchKeywordListScoreForTest()+` as score, `+searchkit.SearchKeywordListUnseenForTest+` as margin,
		               bm25_text_bm25query_score(c.name, to_bm25query($1, '`+searchkit.SearchBM25NameIndexForTest+`')) as title
		          from (select s.kind, s.id, s.ctid as item, s.name from search_items s where s.name like '%' || $2 || '%') c) scored`, "aurora", title).Scan(&want, &scores, &margin, &titleScores); err != nil {
		t.Fatal(err)
	}
	if len(want) != 2 || titleScores != 1 || scores[0] >= scores[1] || scores[1]-scores[0] > margin*-scores[0] {
		t.Fatalf("%v score %v and their titles %d scores, want the issue and the document, the issue the better one by a part of %v at most, and one score of the titles", want, scores, titleScores, margin)
	}
	kinds := []string{"issue", "document"}
	named, _ := search.ParseSearchKindsForTest(kinds)
	statement, _ := searchkit.SearchKeywordListReadSQLForTest(searchkit.SearchOneProjectForTest, searchkit.SearchSinceForTest, named, 0, searchkit.SearchBM25WideForTest,
		core.SearchKeywordListDepthsForTest{Rows: core.SearchKeywordListRows, Scan: searchkit.SearchKeywordListScanForTest, KindRows: 1, KindScan: searchkit.SearchKeywordListScanForTest})
	read := bm25ReadAnswerOf(t, t.Context(), database, statement, searchkit.SearchBM25WideForTest,
		keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora"}, kinds: kinds}.parameters(t, oneList))
	if body := bm25BodyList(read); len(body) != 2 || slices.Contains(body, want[0]) {
		t.Fatalf("the keyword list holds %v, want one row of each kind and not %s", body, want[0])
	}
	titles := slices.DeleteFunc(bm25List(read, searchkit.SearchListTitleForTest), func(row string) bool { return !slices.Contains(want, row) })
	if !slices.Equal(titles, want) {
		t.Errorf("the titles stand %v, want %v", titles, want)
	}
}

// TestTheListOfAKindTakesTheStoredWordsOfItsNotedRows changes long and short texts behind the index's
// last write-out, so that the read scores them itself, and compares the list of a small project with
// every matching row scored from its text. Some long texts keep their stored words, some have words
// stored under older settings, which must not count, and the short ones have none. The comments are
// much shorter than the documents, so the numbers of the shared index would cut a kind elsewhere. The
// same read without the extension's score of a whole text gives the same list.
func TestTheListOfAKindTakesTheStoredWordsOfItsNotedRows(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(76, 2193))
	var rows []keywordRow
	for _, texts := range []struct {
		kind          string
		count, filler int
	}{{"comment", 130, 30}, {"comment", 40, 900}, {"document", 130, 900}, {"document", 40, 6000}} {
		for range texts.count {
			rows = append(rows, keywordRow{kind: texts.kind, project: "HOME", text: keywordText(draw.IntN(6), draw.IntN(4), texts.filler+draw.IntN(texts.filler), draw),
				at: keywordRowsEpoch.Add(time.Duration(draw.IntN(9000)) * time.Minute)})
		}
	}
	database := newKeywordListWorld(t, rows, "HOME")
	apitest.SeedExec(t, database, "changed comments", `
		update comments set body = body || ' aurora tidewater aurora' where id in (
			select id from (select id, row_number() over (partition by length(body) > 4096 order by id) as at from comments where issue_key = 'HOME-1') c where at <= 20)`)
	apitest.SeedExec(t, database, "changed documents", `
		update artifact_versions set markdown = markdown || ' aurora tidewater aurora' where artifact_id in (select id from artifacts where project_key = 'HOME' and slug like 'doc-%5')`)
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.SeedExec(t, database, "words stored under older settings", `
		update search_items_bm25_terms set stamp = 'older', counts = array_fill(40, array[cardinality(counts)])
		 where (kind, id) in (select kind, id from (select u.kind, u.id, row_number() over (partition by u.kind order by u.id) as at from search_items_unwritten u join search_items_bm25_terms w using (kind, id)) noted where at <= 4)`)
	var stored, older, without int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where w.stamp <> 'older'), count(*) filter (where w.stamp = 'older'), count(*) filter (where w.id is null)
		from search_items_unwritten u left join search_items_bm25_terms w using (kind, id)`).Scan(&stored, &older, &without); err != nil || stored < 20 || older != 8 || without < 20 {
		t.Fatalf("of the noted rows %d have stored words, %d words of older settings and %d none (%v), want 20, 8 and 20 at least", stored, older, without, err)
	}
	byText := searchkit.SearchKeywordListOwnTextScoreForTest()
	for _, text := range []string{"aurora", keywordListQuery, `"aurora tidewater" aurora`, "tidewater -aurora"} {
		parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: text}}.parameters(t, oneList)
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, text)
			if err != nil {
				t.Fatal(err)
			}
			want := itemNames(bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, true))
			read := readKeywordList(t, ctx, tx, parameters)
			if path := searchkit.SearchBM25ReadPathForTest(&read); path != pathOneNarrow || len(want) == 0 {
				t.Fatalf("%q: read on the path %q with %d matching rows, want some on %q", text, path, len(want), pathOneNarrow)
			}
			requireSameList(t, text, bm25BodyList(read), want)
			if text != "aurora" && text != keywordListQuery {
				return
			}
			sent := testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest)
			without := strings.ReplaceAll(sent, byText, "null::float8")
			if without == sent {
				t.Fatal("the read holds no score of a whole text by a kind's index, so taking it out shows nothing")
			}
			requireSameList(t, text+", without the extension's score of a whole text", bm25BodyList(bm25ReadAnswerOf(t, ctx, database, without, searchkit.SearchBM25NarrowForTest, parameters)), want)
		})
	}
}

// TestAKindsScanDoesNotCountEndlessTexts puts six texts of 70,000 words before 130 short ones. In a
// search for one word the index takes such a text for a much shorter one and sets it too high, and its
// own score takes it out of the best hundred. No such text is better than the index says, so the scan
// reads on past them and one read settles the list.
func TestAKindsScanDoesNotCountEndlessTexts(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(7, 65536))
	var rows []keywordRow
	for range 130 {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(1+draw.IntN(3), 0, 3+draw.IntN(200), draw), at: keywordRowsEpoch})
	}
	endless := strings.Repeat("aurora ", 9) + differentWords(70_000)
	for at := range 6 {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: endless + " " + strconv.Itoa(at), at: keywordRowsEpoch})
	}
	database := newKeywordListWorld(t, rows, "HOME")
	parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: "aurora"}}.parameters(t, oneList)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, "aurora")
		if err != nil {
			t.Fatal(err)
		}
		want := itemNames(bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, true))
		if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanSettingsForTest); err != nil {
			t.Fatal(err)
		}
		var first []string
		if err := tx.QueryRow(ctx, `select array_agg(best.id) from (select s.kind || ' ' || s.id as id from search_items s where s.kind = 'comment' order by s.text <@> to_bm25query('aurora', 'search_items_bm25_comment') limit 100) best
			join search_items_bm25_terms w on w.kind || ' ' || w.id = best.id where w.length > 65535`).Scan(&first); err != nil || len(first) != 6 || slices.Contains(want, first[0]) {
			t.Fatalf("the index sets the endless texts %v among its first hundred (%v), want all six, and none in the list of exact scores", first, err)
		}
		requireOneRead(t, ctx, tx, "beside six endless texts", parameters, engine, want)
	})
}

// requireOneRead sends the narrow read of a list once, under the plan settings that the transaction
// already has, and wants it to hold the rows want and to need no second one.
func requireOneRead(t *testing.T, ctx context.Context, tx pgx.Tx, moment string, parameters searchkit.SearchParametersForTest, engine searchkit.SearchEngineForTest, want []string) {
	t.Helper()
	sent, names := searchkit.SearchParametersBm25ReadForTest(parameters, searchkit.SearchBM25NarrowForTest)
	found, err := tx.Query(ctx, sent, searchkit.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
	if err != nil {
		t.Fatal(err)
	}
	read, again, err := searchkit.ScanKeywordListForTest(found, engine)
	if err != nil {
		t.Fatal(err)
	}
	if again {
		t.Errorf("%s the first read has to be sent again, want it to be the only one", moment)
	}
	requireSameList(t, moment, bm25BodyList(read), want)
}

// TestAKindsScanThatPassesOverNotedRowsLosesNone changes the best comments of a small project behind
// the index's last write-out: the best one alone, more of them than the list of a kind holds, and as
// many that stand among rows that did not change. The scan does not count a changed row, and one read
// still gives the list of every matching row scored by itself.
func TestAKindsScanThatPassesOverNotedRowsLosesNone(t *testing.T) {
	t.Parallel()
	const depth = contracts.SearchKindDepth
	for _, changed := range []struct {
		name                      string
		rows, filler, least, most int
	}{
		{"the best row alone", 1, 1, 1, 1},
		{"more rows than the list holds", depth + 30, 20, depth, depth},
		{"rows between unchanged ones", depth + 30, 400, 1, depth - 1},
	} {
		t.Run(changed.name, func(t *testing.T) {
			t.Parallel()
			draw := rand.New(rand.NewPCG(uint64(changed.rows), uint64(changed.filler)))
			rows := make([]keywordRow, 400)
			for at := range rows {
				words, filler := 1+draw.IntN(3), 3+draw.IntN(200)
				if at < changed.rows {
					words, filler = 9, 1+draw.IntN(changed.filler)
				}
				rows[at] = keywordRow{kind: "comment", project: "HOME", text: keywordText(words, 0, filler, draw), at: keywordRowsEpoch.Add(time.Duration(draw.IntN(900)) * time.Minute)}
			}
			database := newKeywordListWorld(t, rows, "HOME")
			apitest.DrainSearchItems(t, t.Context(), database)
			spillSearchIndexes(t, database)
			apitest.SeedExec(t, database, "the best comments again", `update comments set body = body || ' again' where body ~ '^(aurora ){9}'`)
			apitest.DrainSearchItems(t, t.Context(), database)
			parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: "aurora"}}.parameters(t, oneList)
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, "aurora")
				if err != nil {
					t.Fatal(err)
				}
				want := itemNames(bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, true))
				var noted, listed int
				var first bool
				if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where kind || ' ' || id = any($1)), coalesce(bool_or(kind || ' ' || id = $1[1]), false) from search_items_unwritten`, want).Scan(&noted, &listed, &first); err != nil ||
					len(want) != depth || noted != changed.rows || listed < changed.least || listed > changed.most || changed.rows == 1 && !first {
					t.Fatalf("%d of %d noted rows stand among the best %d, the first of them noted: %v (%v), want %d noted and %d to %d in the list", listed, noted, len(want), first, err, changed.rows, changed.least, changed.most)
				}
				if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanSettingsForTest); err != nil {
					t.Fatal(err)
				}
				requireOneRead(t, ctx, tx, changed.name, parameters, engine, want)
			})
		})
	}
}
