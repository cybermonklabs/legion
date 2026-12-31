//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	edgeWords   = 71
	edgeWritten = 40
	edgeSaved   = 10
)

type edgeRows struct{ aurora, count int }

func edgeComments(project string, rows []edgeRows, from time.Time, draw *rand.Rand) []keywordRow {
	var comments []keywordRow
	for _, group := range rows {
		for range group.count {
			comments = append(comments, keywordRow{kind: "comment", project: project, text: keywordText(group.aurora, 1, edgeWords-group.aurora-1, draw),
				at: from.Add(time.Duration(draw.IntN(5)) * time.Hour)})
		}
	}
	return comments
}

func saveComments(t *testing.T, database *store.Store, rows []keywordRow) {
	t.Helper()
	var projects, texts []string
	var at []time.Time
	for _, row := range rows {
		projects, texts, at = append(projects, row.project), append(texts, row.text), append(at, row.at)
	}
	apitest.SeedExec(t, database, "comments saved last", `insert into comments (issue_key, author, body, created_at)
		select s.project || '-1', '{"kind":"user","id":"alice"}', s.text, s.at from unnest($1::text[], $2::text[], $3::timestamptz[]) s(project, text, at)`, projects, texts, at)
	apitest.DrainSearchItems(t, context.Background(), database)
}

// Ten comments are saved last whose exact score is that of the rows at the cut and which are newer,
// so they stand before those rows. In an index's memory pg_textsearch scores them by their exact
// length, too low for the scan to find them. Then the worker writes the indexes out, with rows that
// the reader may not read among the saved ones, and the answer stays.
//
// Negative control: a read that takes no candidate from search_items_unwritten loses the saved rows.
func TestARowSavedLastStandsInTheKeywordListBeforeTheIndexIsWrittenOut(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(71, 65))
	rows := edgeComments("HOME", []edgeRows{{7, contracts.SearchKindDepth - edgeSaved}, {6, edgeWritten}, {5, core.SearchKeywordListRows - contracts.SearchKindDepth - edgeWritten - edgeSaved}, {4, edgeWritten}, {2, 60}}, keywordRowsEpoch, draw)
	database := newKeywordListWorld(t, rows, "HOME", "PRIV")
	saved := edgeComments("HOME", []edgeRows{{6, edgeSaved}, {4, edgeSaved}}, keywordRowsEpoch.Add(24*time.Hour), draw)
	saveComments(t, database, saved)
	reader := core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	wide := reader
	wide.WideRows = 1
	searches := []keywordListSearch{
		{name: "every kind, wide", fields: wide, path: pathOneWide},
		{name: "every kind, narrow", fields: reader, path: pathOneNarrow},
		{name: "comments, wide", fields: wide, kinds: []string{"comment"}, path: pathOneWide},
		{name: "comments, narrow", fields: reader, kinds: []string{"comment"}, path: pathOneNarrow},
	}
	texts := []string{"aurora", "aurora tidewater", "aurora tidewater sentinel"}
	lists := func(state string) map[string][]string {
		found := map[string][]string{}
		for _, search := range searches {
			for _, text := range texts {
				search.fields.Text = text
				inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
					engine, err := core.ReadSearchEngineForTest(ctx, tx, text)
					if err != nil {
						t.Fatal(err)
					}
					best := bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), search.kinds, search.path == pathOneNarrow)
					list := bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t)))
					requireSameList(t, search.name+", "+text+", "+state, list, itemNames(best))
					found[search.name+", "+text] = list
				})
			}
		}
		return found
	}
	before := lists("while the index holds the last rows in its memory")
	apitest.SeedExec(t, database, "rows of PRIV", `insert into comments (issue_key, author, body)
		select 'PRIV-1', '{"kind":"user","id":"alice"}', 'Concealed aurora entry ' || n from generate_series(1, 20) n`)
	apitest.DrainSearchItems(t, context.Background(), database)
	spillSearchIndexes(t, database)
	for name, list := range lists("after hidden rows and a write-out") {
		if !slices.Equal(list, before[name]) {
			t.Errorf("%s: hidden rows and a write-out change the list", name)
		}
	}
}

// TestARowSavedLastMeetsTheQuoteOfItsSearch saves comments behind the last write-out: some hold the
// quote of the search, and shorter ones hold its words in another order, so that their scores are
// better. The list holds the first and none of the others, both where the matches of the quote are
// few and listed by themselves and where they are more than that and a scan of the kind finds them.
func TestARowSavedLastMeetsTheQuoteOfItsSearch(t *testing.T) {
	t.Parallel()
	const saved = 3
	for name, written := range map[string]int{"few matches": 10, "more matches than are listed by themselves": core.SearchKeywordListMatchesForTest + 10} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			draw := rand.New(rand.NewPCG(uint64(written), 3))
			comments := func(count int, words string, filler int) []keywordRow {
				rows := make([]keywordRow, count)
				for at := range rows {
					rows[at] = keywordRow{kind: "comment", project: "HOME", text: words + " " + keywordFiller(filler, draw), at: keywordRowsEpoch.Add(time.Duration(at) * time.Minute)}
				}
				return rows
			}
			database := newKeywordListWorld(t, slices.Concat(comments(written, "aurora tidewater", 40), comments(written, "tidewater aurora", 10)), "HOME")
			apitest.DrainSearchItems(t, t.Context(), database)
			spillSearchIndexes(t, database)
			saveComments(t, database, slices.Concat(comments(saved, "aurora tidewater", 20), comments(saved, "tidewater aurora", 5)))
			const quoted = `"aurora tidewater"`
			parameters := keywordListSearch{fields: core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: quoted}}.parameters(t)
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				engine, err := core.ReadSearchEngineForTest(ctx, tx, quoted)
				if err != nil {
					t.Fatal(err)
				}
				matching := scoredItems(t, ctx, tx, engine, []string{"HOME"})
				want := itemNames(bestItems(matching, nil, true))
				var noted, listed int
				if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where kind || ' ' || id = any($1)) from search_items_unwritten`, want).Scan(&noted, &listed); err != nil ||
					noted != 2*saved || listed != saved || len(matching) != written+saved {
					t.Fatalf("%d rows hold the quote, and %d of %d noted rows stand in the list (%v), want %d, and %d of %d", len(matching), listed, noted, err, written+saved, saved, 2*saved)
				}
				requireSameList(t, name, bm25BodyList(readKeywordList(t, ctx, tx, parameters)), want)
			})
		})
	}
}

// TestABareRunIDLeadsWithEveryHolderOnTheOneList writes the number into more messages than the one
// keyword list takes. Each message of the list stands above a row that only its meaning finds, and the
// total counts the messages past the list too.
func TestABareRunIDLeadsWithEveryHolderOnTheOneList(t *testing.T) {
	t.Parallel()
	const past = 7
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchedRunID: apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	host := apitest.CreateInteractionIssue(t, handler, "DEPTH", "Harbour logbook", "Daily entries.").Key
	holders := seedSearchMessages(t, database, host, core.SearchKeywordListRows+past)
	apitest.SeedExec(t, database, "the number in every message", `update messages set body = $2 where id::text = any($1::text[])`, holders, "Run "+searchedRunID+" passed.")
	near := searchIssueMessage(t, handler, host, "alice", "The quay is quiet.")
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+near, apitest.AngledVector(0.99, 2))
	apitest.ProcessAllPending(t, database, embedder)
	w := runIDWorld{handler: handler}
	for keywordsOnly, byMeaning := range map[string][]string{"false": {near}, "true": nil} {
		t.Run("keywords_only="+keywordsOnly, func(t *testing.T) {
			total, reachable := len(holders)+len(byMeaning), core.SearchKeywordListRows+len(byMeaning)
			var ids []string
			for len(ids) < reachable {
				answer := w.search(t, url.Values{"q": {searchedRunID}, "keywords_only": {keywordsOnly}, "limit": {"50"}, "offset": {strconv.Itoa(len(ids))}})
				if answer.Total != total || answer.Reachable != reachable || answer.TotalCapped || len(answer.Results) == 0 {
					t.Fatalf("offset %d: total=%d reachable=%d total_capped=%t with %d results, want %d, %d, false and results",
						len(ids), answer.Total, answer.Reachable, answer.TotalCapped, len(answer.Results), total, reachable)
				}
				for _, result := range answer.Results {
					ids = append(ids, result.ID)
				}
			}
			if after := ids[core.SearchKeywordListRows:]; !slices.Equal(after, byMeaning) {
				t.Errorf("results after the list = %q, want %q", after, byMeaning)
			}
			held := slices.Clone(ids[:core.SearchKeywordListRows])
			slices.Sort(held)
			if len(slices.Compact(held)) != core.SearchKeywordListRows || slices.ContainsFunc(held, func(id string) bool { return !slices.Contains(holders, id) }) {
				t.Errorf("the first %d results are not as many messages that hold the number", core.SearchKeywordListRows)
			}
		})
	}
}

// TestAnUpdateIsNotedOnlyWhereItGivesAnIndexAnEntry changes comments that stand in written segments.
// A change of a key column on a page with room leaves every index as it is, and no row is noted. On a
// full page the rows move and get new entries, and so do rows with a new text: each of them is noted,
// also while the server counts no updates. In every case the list is right before and after the
// write-out.
//
// Negative control: a trigger that notes the updates which stay on their page, and passes over the others.
func TestAnUpdateIsNotedOnlyWhereItGivesAnIndexAnEntry(t *testing.T) {
	t.Parallel()
	const (
		changed   = 5
		chosen    = ` where kind = 'comment' and id = any($1::text[])`
		key       = `update search_items set subject_project = subject_project` + chosen
		text      = `update search_items set text = 'aurora ' || text, search = search_vector('', search_text('aurora ' || text))` + chosen
		countsOff = `set local track_counts = off`
	)
	for _, row := range []struct {
		name       string
		fill       int
		statements []string
		notes      int
	}{
		{"a key column on pages with room", 40, []string{key}, 0},
		{"a key column on full pages", 100, []string{key}, changed},
		{"the text on pages with room", 40, []string{text}, changed},
		{"a key column on full pages, uncounted", 100, []string{countsOff, key}, changed},
		{"a counted key column, then the text uncounted", 40, []string{key, countsOff, text}, changed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			draw := rand.New(rand.NewPCG(uint64(row.fill), 71))
			database := newKeywordListWorld(t, edgeComments("HOME", []edgeRows{{7, 120}, {6, 80}, {5, 80}, {4, 80}, {2, 60}}, keywordRowsEpoch, draw), "HOME")
			apitest.DrainSearchItems(t, t.Context(), database)
			for _, statement := range []string{fmt.Sprintf(`alter table search_items set (fillfactor = %d)`, row.fill), `vacuum (full, analyze) search_items`} {
				if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			spillSearchIndexes(t, database)
			var superuser bool
			var ids []string
			if err := database.Pool.QueryRow(t.Context(), `select (select rolsuper from pg_roles where rolname = current_user),
				(select array_agg(id) from (select id from search_items where kind = 'comment' order by ctid limit $1) first)`, changed).Scan(&superuser, &ids); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(row.statements, countsOff) && !superuser {
				testdb.SkipOutsideCI(t, "the test's login is no superuser, and only a superuser may turn track_counts off")
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				for _, statement := range row.statements {
					var arguments []any
					if statement != countsOff {
						arguments = []any{ids}
					}
					if _, err := tx.Exec(t.Context(), statement, arguments...); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var notes int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items_unwritten where id = any($1::text[])`, ids).Scan(&notes); err != nil || notes != row.notes {
				t.Errorf("%d of the %d changed rows are noted (%v), want %d", notes, changed, err, row.notes)
			}
			requireBestRows := func(state string) {
				t.Helper()
				for _, wide := range []int{1, 0} {
					list, best := listBesideTheBest(t, database, wide)
					requireSameList(t, fmt.Sprintf("%s, wide from %d rows on", state, wide), list, best)
				}
			}
			requireBestRows("before the write-out")
			spillSearchIndexes(t, database)
			requireBestRows("after the write-out")
		})
	}
}

func listBesideTheBest(t *testing.T, database *store.Store, wide int) (list, best []string) {
	t.Helper()
	search := keywordListSearch{fields: core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: "aurora", WideRows: wide}}
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := core.ReadSearchEngineForTest(ctx, tx, "aurora")
		if err != nil {
			t.Fatal(err)
		}
		list = bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t)))
		best = itemNames(bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, wide == 0))
	})
	return list, best
}

// TestTheRowsThatAKeyFillMovesAreWrittenOutAtTheNextPass changes five comments of written segments in
// batches of a key fill, and each change gives every index new entries. A batch leaves no note, and
// the list is wrong until the next pass of the worker. The second batch belongs to a fill of another
// table whose keys reach the items. It is still open while a pass runs, and once it commits the list
// is right with no further pass: a write-out writes the rows of an open transaction too. The third
// stops inside its statement, with its rows in the indexes and the sequence not yet moved, while a pass
// runs; the pass after it finds the sequence moved. The last is rolled back, which costs a write-out
// and nothing else.
//
// Negative control: a worker that does not look at search_items_moved leaves the list wrong.
func TestTheRowsThatAKeyFillMovesAreWrittenOutAtTheNextPass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := newKeywordListWorld(t, edgeComments("HOME", []edgeRows{{7, 120}, {6, 80}, {5, 80}, {4, 80}, {2, 60}}, keywordRowsEpoch, rand.New(rand.NewPCG(100, 71))), "HOME")
	apitest.DrainSearchItems(t, ctx, database)
	const (
		waits  = 73020
		change = `update search_items set planted = coalesce(planted, 0) + 1 where kind = 'comment' and id = any($1::text[])`
	)
	for _, statement := range []string{
		`alter table search_items add column planted bigint`, `create index planted on search_items (planted)`,
		fmt.Sprintf(`create function planted() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock_shared(%d); return null; end $$`, waits),
		`create trigger planted after update of planted on search_items for each row execute function planted()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	spillSearchIndexes(t, database)
	var ids []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(id) from (select id from search_items where kind = 'comment' order by ctid limit 5) first`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	moved := int64(0)
	batch := func(filled string, meanwhile func(), end func(pgx.Tx) error) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `select set_config('dispatch.key_fill', $1, true)`, filled); err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(ctx, change, ids); err != nil || tag.RowsAffected() != int64(len(ids)) {
			t.Fatalf("a batch changes %d comments (%v), want %d", tag.RowsAffected(), err, len(ids))
		}
		before, notes := moved, 0
		if err := tx.QueryRow(ctx, `select last_value, (select count(*) from search_items_unwritten) from search_items_moved`).Scan(&moved, &notes); err != nil {
			t.Fatal(err)
		}
		if moved == before || notes != 0 {
			t.Errorf("a batch of the fill of %s leaves search_items_moved at %d after %d, and %d notes, want it moved on and none", filled, moved, before, notes)
		}
		meanwhile()
		if err := end(tx); err != nil {
			t.Fatal(err)
		}
	}
	worker := api.NewSearchIndexCompactionForTest(clock.Real(), database)
	pass := func() {
		t.Helper()
		if !api.SearchIndexCompactionRunForTest(worker, ctx) {
			t.Error("a pass of the worker failed")
		}
	}
	requireRight := func(when string, right bool) {
		t.Helper()
		for _, wide := range []int{1, 0} {
			if list, best := listBesideTheBest(t, database, wide); slices.Equal(list, best) != right {
				t.Errorf("%s, wide from %d rows on: the keyword list is right: %t, want %t", when, wide, !right, right)
			}
		}
	}
	commit := func(tx pgx.Tx) error { return tx.Commit(ctx) }
	batch("search_items", func() {}, commit)
	requireRight("after a batch and no pass", false)
	pass()
	requireRight("after the next pass", true)
	batch("issues", pass, commit)
	requireRight("after a pass that ran before the batch's commit", true)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, waits); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		ended <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `set local dispatch.key_fill = 'search_items'`)
			if err == nil {
				_, err = tx.Exec(ctx, change, ids)
			}
			return err
		})
	}()
	apitest.AwaitLockWaiters(t, database, 1)
	var stands int64
	if err := database.Pool.QueryRow(ctx, `select last_value from search_items_moved`).Scan(&stands); err != nil || stands != moved {
		t.Errorf("inside the batch's statement search_items_moved stands at %d (%v), want %d as before it", stands, err, moved)
	}
	pass()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the batch to end", ended); err != nil {
		t.Fatal(err)
	}
	pass()
	requireRight("after a pass inside the batch's statement and one after it", true)

	batch("search_items", func() {}, func(tx pgx.Tx) error { return tx.Rollback(ctx) })
	pass()
	requireRight("after a batch that was rolled back", true)
}

// A word that stands in the title of an issue or a document alone, and in no text, finds that title,
// on every way of the one keyword list and also where each kind is read from the shared index. The
// keyword list stays empty, and a reader who may not read the title's project does not find it.
//
// Negative control: title scans that ask for a word of the search in the text find nothing.
func TestAWordOfATitleAloneFindsItBesideTheOneKeywordList(t *testing.T) {
	t.Parallel()
	database := newKeywordListWorld(t, []keywordRow{
		{kind: "comment", project: "HOME", text: "aurora harbor", at: keywordRowsEpoch},
		{kind: "document", project: "HOME", text: "aurora harbor", at: keywordRowsEpoch},
	}, "HOME", "SIDE")
	apitest.SeedExec(t, database, "names whose word no text holds", `update search_items set name = 'quillon ledger' where kind in ('issue', 'document')`)
	spillSearchIndexes(t, database)
	var own store.SearchIndexSet
	for _, kind := range keywordListKinds {
		own |= missingSearchIndex(t, core.SearchBM25KindIndexForTest(kind))
	}
	titles := func(project string) (names []string) {
		rows, err := database.Pool.Query(t.Context(), `select kind || ' ' || id from search_items where project_key = $1 and name = 'quillon ledger' order by 1`, project)
		if err == nil {
			names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	want := titles("HOME")
	if len(want) < 2 || len(titles("SIDE")) == 0 {
		t.Fatalf("the titles are %v and %v, want an issue and a document in HOME and an issue in SIDE", want, titles("SIDE"))
	}
	for name, fields := range map[string]core.SearchParametersFieldsForTest{
		"wide":                            {WideRows: 1},
		"narrow":                          {},
		"each kind from the shared index": {MissingIndexes: own},
		"an author":                       {Author: "alice"},
	} {
		fields.Text, fields.Viewer = "quillon", readerOf("HOME")
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			read := readKeywordList(t, ctx, tx, keywordListSearch{fields: fields}.parameters(t))
			var titled []string
			for at, id := range core.SearchBM25ReadIdsForTest(&read) {
				if core.SearchBM25ReadListsForTest(&read)[at] == core.SearchListTitleForTest {
					titled = append(titled, core.SearchBM25ReadKindsForTest(&read)[at]+" "+id)
				}
			}
			slices.Sort(titled)
			if !slices.Equal(titled, want) || len(bm25BodyList(read)) != 0 {
				t.Errorf("%s: the title list holds %v and the keyword list %v, want %v and no row", name, titled, bm25BodyList(read), want)
			}
		})
	}
}
