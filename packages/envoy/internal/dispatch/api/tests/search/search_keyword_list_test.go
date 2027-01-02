//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	keywordListQuery = "aurora tidewater"
	pathOneWide      = "one-wide"
	pathOneNarrow    = "one-narrow"
	pathOneAuthor    = "one-author"

	kindLists = searchkit.SearchKindLists
	oneList   = searchkit.SearchOneKeywordList
)

var keywordListKinds = []string{"issue", "document", "ask", "comment"}

func pathOf(lists searchkit.SearchKeywordLists, path string) string {
	if lists == oneList && path != "" {
		return "one-" + path
	}
	return path
}

func serverOnLists(lists searchkit.SearchKeywordLists) testserver.TestServerOptions {
	return testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{SearchOneKeywordList: lists == oneList, SearchOneListRestricted: lists == oneList}}
}

func onLists(t testing.TB, database *store.Store, parameters searchkit.SearchParameters, lists searchkit.SearchKeywordLists) searchkit.SearchParameters {
	t.Helper()
	engine, err := searchkit.ReadSearchEngine(context.Background(), database.Pool, *searchkit.SearchParametersTextForTest(&parameters))
	if err != nil {
		t.Fatalf("read %q: %v", *searchkit.SearchParametersTextForTest(&parameters), err)
	}
	parameters.Engine, *searchkit.SearchParametersListsForTest(&parameters) = &engine, lists
	return parameters
}

type keywordRow struct {
	kind, project, text string
	at                  time.Time
}

func keywordFiller(words int, draw *rand.Rand) string {
	filler := make([]string, words)
	for at := range filler {
		filler[at] = fmt.Sprintf("pad%c%c", 'a'+rune(draw.IntN(26)), 'a'+rune(draw.IntN(26)))
	}
	return strings.Join(filler, " ")
}

func keywordText(aurora, tidewater, filler int, draw *rand.Rand) string {
	return strings.TrimSpace(strings.Repeat("aurora ", aurora) + strings.Repeat("tidewater ", tidewater) + keywordFiller(filler, draw))
}

var keywordRowsEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func randomKeywordRows(draw *rand.Rand, counts map[string]int) []keywordRow {
	shared := make([]string, 12)
	for at := range shared {
		shared[at] = keywordText(1+draw.IntN(2), draw.IntN(3), 5+draw.IntN(50), draw)
	}
	var rows []keywordRow
	for _, project := range []string{"HOME", "SIDE"} {
		for _, kind := range keywordListKinds {
			for range counts[project] {
				row := keywordRow{kind: kind, project: project, text: keywordText(draw.IntN(5), draw.IntN(5), 3+draw.IntN(120), draw),
					at: keywordRowsEpoch.Add(time.Duration(draw.IntN(40)) * time.Hour)}
				if draw.IntN(4) == 0 {
					row.text = shared[draw.IntN(len(shared))]
				}
				rows = append(rows, row)
			}
		}
	}
	return rows
}

func disableListAndThreadTriggers(t testing.TB, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "disable the comments' triggers for the lists and threads of a reader, which no search reads and which cost most of the time of a large seed", `alter table comments
		disable trigger comments_scope_marks, disable trigger comments_watermark, disable trigger user_threads_comment`)
	apitest.SeedExec(t, database, "the ties to people without their notes", `alter table graph_tuples disable trigger person_nodes_note_tie`)
}

func seedKeywordRows(t testing.TB, database *store.Store, rows []keywordRow) {
	t.Helper()
	disableListAndThreadTriggers(t, database)
	statements := map[string]string{
		"issue": `insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
			select s.project || '-' || (1000 + s.n), s.project, 1000 + s.n, s.text, '{"kind":"user","id":"alice"}', 'L' || lpad(s.n::text, 6, '0'), s.at, s.at`,
		"document": `with made as (
			insert into artifacts (project_key, slug, name, kind, created_by, created_at)
			select s.project, 'doc-' || s.n, 'r' || s.n || '.md', 'doc', '{"kind":"user","id":"alice"}', s.at
			  from unnest($1::text[], $2::text[], $3::timestamptz[]) with ordinality s(project, text, at, n)
			returning id, project_key, slug)
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select made.id, 1, s.text, '[]' from made join`,
		"comment": `insert into comments (issue_key, author, body, created_at) select s.project || '-1', '{"kind":"user","id":"alice"}', s.text, s.at`,
		"ask":     `insert into asks (issue_key, author, question, created_at) select s.project || '-1', '{"kind":"user","id":"alice"}', s.text, s.at`,
	}
	for _, kind := range keywordListKinds {
		var projects, texts []string
		var at []time.Time
		for _, row := range rows {
			if row.kind == kind {
				projects, texts, at = append(projects, row.project), append(texts, row.text), append(at, row.at)
			}
		}
		if len(texts) == 0 {
			continue
		}
		from := ` unnest($1::text[], $2::text[], $3::timestamptz[]) with ordinality s(project, text, at, n)`
		statement := statements[kind] + " from" + from
		if kind == "document" {
			statement = statements[kind] + from + ` on made.project_key = s.project and made.slug = 'doc-' || s.n`
		}
		apitest.SeedExec(t, database, "the "+kind+"s of the keyword list", statement, projects, texts, at)
	}
	apitest.DrainSearchItems(t, context.Background(), database)
	spillSearchIndexes(t, database)
}

func seedTextFiles(t testing.TB, database *store.Store, text string, projects ...string) (names []string) {
	t.Helper()
	apitest.SeedExec(t, database, "uploaded text files", `with files as (
		insert into artifacts (project_key, slug, name, kind, created_by)
		select project, 'upload-log', 'upload.log', 'file', '{"kind":"user","id":"alice"}' from unnest($1::text[]) project returning id)
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, convert_to($2::text, 'UTF8'), 'text/plain', octet_length($2::text), encode(sha256(convert_to($2::text, 'UTF8')), 'hex'), '[]' from files`, projects, text)
	apitest.SeedExec(t, database, "the text of the uploaded files", `update file_text f set state = 'text', text = $1 from artifacts a where a.id = f.artifact_id and a.slug = 'upload-log'`, text)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	if err := database.Pool.QueryRow(t.Context(), `select array_agg('document ' || a.id order by array_position($1::text[], a.project_key))
		from artifacts a join search_items s on s.kind = 'document' and s.id = a.id::text where a.slug = 'upload-log'`, projects).Scan(&names); err != nil || len(names) != len(projects) {
		t.Fatalf("the search table holds the uploaded files %v (%v), want one of each of the projects %v", names, err, projects)
	}
	return names
}

func spillSearchIndexes(t testing.TB, database *store.Store) {
	t.Helper()
	testwait.Eventually(t, "the notes of search_items_unwritten to be cleared", func() bool {
		unwritten, err := database.SearchItemsUnwritten(t.Context())
		if err == nil {
			_, err = database.WriteOutSearchIndexes(t.Context(), unwritten, false)
		}
		if err != nil {
			t.Fatalf("write the bm25 indexes out: %v", err)
		}
		var notes int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items_unwritten`).Scan(&notes); err != nil {
			t.Fatalf("count the notes: %v", err)
		}
		return notes == 0
	})
}

func newKeywordListWorld(t *testing.T, rows []keywordRow, projects ...string) *store.Store {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	for _, project := range projects {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	seedKeywordRows(t, database, rows)
	return database
}

type scoredItem struct {
	kind, id        string
	written         time.Time
	exact, ownExact float64
	idOrder         int64
}

func scoredItems(t testing.TB, ctx context.Context, tx pgx.Tx, engine searchkit.SearchEngineForTest, projects []string) []scoredItem {
	t.Helper()
	var own strings.Builder
	for _, kind := range keywordListKinds {
		fmt.Fprintf(&own, " when '%s' then %s", kind, searchkit.SearchBM25TextScoreForTest(searchkit.SearchBM25KindIndexForTest(kind)))
	}
	text, err := store.WithLiterals(`
		select c.kind, c.id, c.written_at,
		       `+searchkit.SearchBM25TextScoreForTest(searchkit.SearchBM25IndexForTest)+`,
		       case c.kind`+own.String()+` end,
		       row_number() over (order by c.id)
		  from (select s.kind, s.id, s.written_at, s.ctid as item from search_items s
		         where s.project_key = any($2::text[]) and s.search @@ `+searchkit.SearchBM25AnyWordForTest("$1")+`
		           and ($3 = '' or s.search @@ $3::tsquery)) c`,
		searchkit.SearchEngineRankedForTest(&engine), projects, searchkit.SearchEngineConditionsForTest(&engine))
	if err != nil {
		t.Fatalf("write the arguments into the score of every matching row: %v", err)
	}
	rows, err := tx.Query(ctx, text, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatalf("score every matching row: %v", err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoredItem, error) {
		var item scoredItem
		return item, row.Scan(&item.kind, &item.id, &item.written, &item.exact, &item.ownExact, &item.idOrder)
	})
	if err != nil {
		t.Fatalf("score every matching row: %v", err)
	}
	return items
}

func byScore(score func(scoredItem) float64) func(a, b scoredItem) int {
	return func(a, b scoredItem) int {
		return cmp.Or(cmp.Compare(score(a), score(b)), b.written.Compare(a.written), cmp.Compare(a.idOrder, b.idOrder))
	}
}

func exactOf(item scoredItem) float64    { return item.exact }
func ownExactOf(item scoredItem) float64 { return item.ownExact }

func kindCutScore(narrow bool) func(scoredItem) float64 {
	if narrow {
		return ownExactOf
	}
	return exactOf
}

func bestItems(all []scoredItem, kinds []string, narrow bool) []scoredItem {
	cut := kindCutScore(narrow)
	var kept []scoredItem
	for _, kind := range keywordListKinds {
		if len(kinds) > 0 && !slices.Contains(kinds, kind) {
			continue
		}
		own := slices.DeleteFunc(slices.Clone(all), func(item scoredItem) bool { return item.kind != kind })
		if narrow || len(kinds) > 0 {
			slices.SortFunc(own, byScore(cut))
			own = own[:min(len(own), contracts.SearchKindDepth)]
		}
		kept = append(kept, own...)
	}
	slices.SortFunc(kept, byScore(exactOf))
	if len(kinds) == 0 {
		kept = kept[:min(len(kept), searchkit.SearchKeywordListRows)]
	}
	return kept
}

func itemNames(items []scoredItem) []string {
	names := make([]string, len(items))
	for at, item := range items {
		names[at] = item.kind + " " + item.id
	}
	return names
}

func requireSameList(t *testing.T, name string, got, want []string) {
	t.Helper()
	if slices.Equal(got, want) {
		return
	}
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	t.Errorf("%s: the keyword list holds %d rows, want %d; from place %d on it reads %v, want %v", name, len(got), len(want), at+1,
		got[at:min(len(got), at+5)], want[at:min(len(want), at+5)])
}

func listFault(got []string, all []scoredItem, kinds []string, narrow bool) string {
	best, cut := bestItems(all, kinds, narrow), kindCutScore(narrow)
	if len(got) != len(best) {
		return fmt.Sprintf("it holds %d rows, want %d", len(got), len(best))
	}
	byName, seen, lastOfKind := map[string]scoredItem{}, map[string]bool{}, map[string]float64{}
	for at, name := range itemNames(all) {
		byName[name] = all[at]
	}
	for _, item := range best {
		if last, listed := lastOfKind[item.kind]; !listed || cut(item) > last {
			lastOfKind[item.kind] = cut(item)
		}
	}
	for at, want := range best {
		held, matches := byName[got[at]]
		atListsCut := len(kinds) == 0 && want.exact == best[len(best)-1].exact
		atKindsCut := (narrow || len(kinds) > 0) && held.kind == want.kind && cut(held) == cut(want) && cut(want) == lastOfKind[want.kind]
		switch {
		case seen[got[at]]:
			return fmt.Sprintf("it holds %s twice, at place %d again", got[at], at+1)
		case !matches:
			return fmt.Sprintf("place %d holds %s, which matches no word or may not be read", at+1, got[at])
		case held.kind == want.kind && held.id == want.id:
		case held.exact != want.exact || !atListsCut && !atKindsCut:
			return fmt.Sprintf("place %d holds %s with the score %v, want %s %s with %v, and only rows of the last score may stand for each other",
				at+1, got[at], held.exact, want.kind, want.id, want.exact)
		}
		seen[got[at]] = true
	}
	return ""
}

type keywordListSearch struct {
	name       string
	fields     searchkit.SearchParametersFieldsForTest
	kinds      []string
	projects   []string
	path       string
	matches    int
	conditions bool
	looked     int
}

func (wanted keywordListSearch) parameters(t testing.TB, lists searchkit.SearchKeywordLists) searchkit.SearchParameters {
	t.Helper()
	fields := wanted.fields
	if len(wanted.kinds) > 0 {
		kinds, ok := search.ParseSearchKindsForTest(wanted.kinds)
		if !ok {
			t.Fatalf("%s: the kinds %v are not accepted", wanted.name, wanted.kinds)
		}
		fields.Kinds = kinds
	}
	fields.Text, fields.Limit = cmp.Or(fields.Text, keywordListQuery), searchkit.SearchDefaultLimit
	fields.Who, fields.Lists = model.Actor{Kind: "user", ID: "alice"}, lists
	return *searchkit.NewSearchParametersForTest(fields)
}

func readKeywordList(t testing.TB, ctx context.Context, tx pgx.Tx, parameters searchkit.SearchParameters) searchkit.SearchBM25ReadForTest {
	t.Helper()
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBoundForAPI)
	if err != nil {
		t.Fatalf("read the keyword list of %q: %v", *searchkit.SearchParametersTextForTest(&parameters), err)
	}
	return read
}

func inTransaction(t testing.TB, database *store.Store, run func(ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	run(ctx, tx)
}

func readerOf(projects ...string) model.Viewer {
	return model.Viewer{Person: "bob@example.com", Restricted: true, Sees: projects}
}

// TestTheKeywordListIsTheBestOfEveryMatchingRowByItsExactScore compares the keyword list with a
// count of every matching row that the reader may read, scored one by one. The wide read answers the
// best rows over all kinds; the narrow read, and a search that names kinds, the best of each kind.
// Rows that have exactly the last score of a cut may stand for each other, and no other row may.
// The indexes are written out first: pg_textsearch below 1.6.0 scores a row in the index's memory by
// its exact length, and a written row by the rounded length that the exact text score takes too.
func TestTheKeywordListIsTheBestOfEveryMatchingRowByItsExactScore(t *testing.T) {
	t.Parallel()
	const seed = 7302
	rows := append(randomKeywordRows(rand.New(rand.NewPCG(seed, seed)), map[string]int{"HOME": 215, "SIDE": 75}),
		keywordRow{kind: "comment", project: "HOME", text: "aurora zzqxzz", at: keywordRowsEpoch})
	database := newKeywordListWorld(t, rows, "HOME", "SIDE")
	every, home := []string{"HOME", "SIDE"}, []string{"HOME"}
	files := seedTextFiles(t, database, strings.Repeat("aurora tidewater ", 8), every...)
	all := searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}
	restricted := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME")}
	homeWide := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", WideRows: 1}
	homeNarrow := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	bothNarrow := searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Projects: every}
	conditioned := func(text string) searchkit.SearchParametersFieldsForTest {
		return searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: text}
	}
	for _, search := range []keywordListSearch{
		{name: "every project, wide", fields: all, projects: every, path: pathOneWide, matches: searchkit.SearchKeywordListRows},
		{name: "one project, wide", fields: homeWide, projects: home, path: pathOneWide, matches: searchkit.SearchKeywordListRows},
		{name: "every project of a restricted reader, narrow", fields: restricted, projects: home, path: pathOneNarrow, matches: searchkit.SearchKeywordListRows},
		{name: "every project of a restricted reader, where the lookup leaves the kinds to the scans", fields: restricted, projects: home, path: pathOneNarrow, matches: searchkit.SearchKeywordListRows, looked: 130},
		{name: "every project of a restricted reader, where the lookup ends at its limit", fields: restricted, projects: home, path: pathOneNarrow, matches: searchkit.SearchKeywordListRows, looked: 4},
		{name: "one project, narrow", fields: homeNarrow, projects: home, path: pathOneNarrow, matches: searchkit.SearchKeywordListRows},
		{name: "one project, where the lookup leaves the kinds to the scans", fields: homeNarrow, projects: home, path: pathOneNarrow, matches: searchkit.SearchKeywordListRows, looked: 130},
		{name: "one project, where the lookup ends at its limit", fields: homeNarrow, projects: home, path: pathOneNarrow, matches: searchkit.SearchKeywordListRows, looked: 4},
		{name: "two projects, narrow", fields: bothNarrow, projects: every, path: pathOneNarrow, matches: searchkit.SearchKeywordListRows},
		{name: "comments, wide", fields: all, kinds: []string{"comment"}, projects: every, path: pathOneWide, matches: contracts.SearchKindDepth},
		{name: "issues and documents, wide", fields: all, kinds: []string{"issue", "document"}, projects: every, path: pathOneWide, matches: 2 * contracts.SearchKindDepth},
		{name: "every kind but issues, wide", fields: all, kinds: []string{"document", "ask", "comment"}, projects: every, path: pathOneWide, matches: 3 * contracts.SearchKindDepth},
		{name: "comments, narrow", fields: homeNarrow, kinds: []string{"comment"}, projects: home, path: pathOneNarrow, matches: contracts.SearchKindDepth},
		{name: "asks and comments, narrow", fields: homeNarrow, kinds: []string{"ask", "comment"}, projects: home, path: pathOneNarrow, matches: 2 * contracts.SearchKindDepth},
		{name: "a phrase many rows hold", fields: conditioned(`"aurora tidewater"`), projects: every, path: pathOneNarrow, matches: searchkit.SearchKeywordListRows, conditions: true},
		{name: "the word that the probe of the score pads its text with", fields: conditioned("aurora tidewater zzqxzz"), projects: every, path: pathOneWide, matches: searchkit.SearchKeywordListRows},
		{name: "a word few rows hold beside an exclusion", fields: conditioned(`aurora tidewater "padaa" -padbb`), projects: every, path: pathOneNarrow, conditions: true},
	} {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			parameters := search.parameters(t, oneList)
			*searchkit.SearchParametersLookedRowsForTest(&parameters) = search.looked
			engine, err := searchkit.ReadSearchEngine(ctx, tx, *searchkit.SearchParametersTextForTest(&parameters))
			if err != nil {
				t.Fatal(err)
			}
			if conditions := searchkit.SearchEngineConditionsForTest(&engine); (conditions != "") != search.conditions {
				t.Fatalf("%s: the search's conditions are %q, want some %t", search.name, conditions, search.conditions)
			}
			matching := slices.DeleteFunc(scoredItems(t, ctx, tx, engine, search.projects), func(item scoredItem) bool {
				return len(search.kinds) > 0 && !slices.Contains(search.kinds, item.kind)
			})
			if len(matching) <= search.matches || len(matching) == 0 {
				t.Fatalf("%s: the fixture holds %d matching rows, want more than %d, so that its cut holds rows back", search.name, len(matching), search.matches)
			}
			best := bestItems(matching, search.kinds, search.path == pathOneNarrow)
			ties := 0
			for at := range best[1:] {
				if best[at].exact == best[at+1].exact && !best[at].written.Equal(best[at+1].written) {
					ties++
				}
			}
			if ties == 0 && !search.conditions {
				t.Fatalf("%s: no two neighbours of the list have equal scores and different times, so it orders no equal scores", search.name)
			}
			read := readKeywordList(t, ctx, tx, parameters)
			if path := searchkit.SearchBM25ReadPathForTest(&read); path != search.path {
				t.Errorf("%s: read on the path %q, want %q", search.name, path, search.path)
			}
			narrow, list := search.path == pathOneNarrow, bm25BodyList(read)
			if fault := listFault(list, matching, search.kinds, narrow); fault != "" {
				t.Errorf("%s: the keyword list is not the best rows: %s", search.name, fault)
			}
			for at, project := range every {
				readable := slices.Contains(search.projects, project) && (len(search.kinds) == 0 || slices.Contains(search.kinds, "document"))
				if held := slices.Contains(list, files[at]); held != (readable && slices.Contains(itemNames(best), files[at])) || !search.conditions && held != readable {
					t.Errorf("%s: the list holds the uploaded text file of %s: %t, want it where the search may read it", search.name, project, held)
				}
			}
			unlisted := slices.DeleteFunc(itemNames(matching), func(name string) bool { return slices.Contains(list, name) })
			if listFault(slices.Concat(list[1:], unlisted[:min(1, len(unlisted))]), matching, search.kinds, narrow) == "" {
				t.Errorf("control: %s: the comparison passes a list without its best row", search.name)
			}
			if counted := *searchkit.SearchBM25ReadMatchedForTest(&read) != nil; !search.conditions && counted != (len(search.kinds) == 0 && (search.path == pathOneWide || search.fields.Viewer.Restricted && search.fields.Project == "")) {
				t.Errorf("%s: the read counted the rows: %t, want it of the wide read of every kind and of a restricted reader's few rows alone among the searches without a condition", search.name, counted)
			}
			for _, lists := range []searchkit.SearchKeywordLists{oneList, kindLists} {
				*searchkit.SearchParametersListsForTest(&parameters) = lists
				counted, err := searchkit.CountBM25ForTest(ctx, tx, parameters, read)
				*searchkit.SearchBM25ReadMatchedForTest(&read) = nil
				if err != nil {
					t.Fatal(err)
				}
				if total := **searchkit.SearchBM25ReadMatchedForTest(&counted); total != int64(min(len(matching), contracts.SearchTotalCap+1)) {
					t.Errorf("%s: with a list for each kind: %t, the total is %d, want the %d matching rows, at most one past the cap", search.name, lists == kindLists, total, len(matching))
				}
			}
		})
	}
}

// TestASearchOfConditionsAloneListsTheNewestRowsUpToTheListsCut leaves a word out and asks for no
// other, so no row has a score. The one list holds the newest rows, at most 100 of each kind, and of
// those the newest 300, as every search of all kinds; a search that names three kinds holds the
// newest 100 of each, and neither has a list for each kind.
func TestASearchOfConditionsAloneListsTheNewestRowsUpToTheListsCut(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(3, 3))
	var rows []keywordRow
	for _, kind := range keywordListKinds {
		for at := range contracts.SearchKindDepth + 10 {
			rows = append(rows, keywordRow{kind: kind, project: "HOME", text: fmt.Sprintf("harbour %s %d", kind, at), at: keywordRowsEpoch.Add(time.Duration(draw.IntN(5000)) * time.Minute)})
		}
	}
	rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: "the ferry", at: keywordRowsEpoch.Add(5000 * time.Hour)})
	database := newKeywordListWorld(t, rows, "HOME")
	for _, search := range []struct {
		keywordListSearch
		lists searchkit.SearchKeywordLists
		rows  int
	}{
		{keywordListSearch{name: "every kind"}, oneList, searchkit.SearchKeywordListRows},
		{keywordListSearch{name: "three kinds", kinds: keywordListKinds[:3]}, oneList, 3 * contracts.SearchKindDepth},
		{keywordListSearch{name: "every kind, a list for each"}, kindLists, len(keywordListKinds) * contracts.SearchKindDepth},
	} {
		search.fields = searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "-ferry"}
		var want []string
		if err := database.Pool.QueryRow(t.Context(), `
			select array_agg(kind || ' ' || id order by written_at desc, id, kind)
			  from (select newest.* from (select s.kind, s.id, s.written_at, row_number() over (partition by s.kind order by s.written_at desc, s.id) as place
			                                from search_items s where s.kind = any($1::text[]) and not s.search @@ to_tsquery('english', 'ferry')) newest
			         where place <= $2 order by written_at desc, id, kind limit $3) kept`,
			slices.Concat(search.kinds, keywordListKinds)[:cmp.Or(len(search.kinds), len(keywordListKinds))], contracts.SearchKindDepth, search.rows).Scan(&want); err != nil || len(want) != search.rows {
			t.Fatalf("%s: the fixture has %d rows without the word (%v), want %d", search.name, len(want), err, search.rows)
		}
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			got := bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, search.lists)))
			if search.lists == kindLists {
				slices.Sort(got)
				slices.Sort(want)
			}
			requireSameList(t, search.name, got, want)
		})
	}
}

// TestATieOfThousandsOfRowsIsCutByTimeThenId puts thousands of rows of one score at the edge of the
// list. The read goes on until it holds all of them, so the list takes the rows written last, then
// those of the lower id, behind every better row.
func TestATieOfThousandsOfRowsIsCutByTimeThenId(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(13, 13))
	const better, equal = 40, 7000
	var rows []keywordRow
	for at := range better {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(5, 3, at%7, draw), at: keywordRowsEpoch})
	}
	for range equal {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: "aurora sentinel", at: keywordRowsEpoch.Add(time.Duration(draw.IntN(400)) * time.Hour)})
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, serverOnLists(oneList))
	apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
	seedKeywordRows(t, database, rows)
	everyProject := searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}
	betterAlone := everyProject
	betterAlone.Text = "tidewater"
	for _, search := range []struct {
		keywordListSearch
		query   url.Values
		matches int
	}{
		{keywordListSearch{name: "wide", fields: everyProject, path: pathOneWide}, url.Values{}, better + equal},
		{keywordListSearch{name: "narrow", fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}, path: pathOneNarrow},
			url.Values{"project": {"HOME"}}, better + equal},
		{keywordListSearch{name: "comments", fields: everyProject, kinds: []string{"comment"}, path: pathOneWide},
			url.Values{"kind": {"comment"}}, better + equal},
		{keywordListSearch{name: "the better rows alone", fields: betterAlone, path: pathOneWide}, url.Values{}, better},
	} {
		text := cmp.Or(search.fields.Text, keywordListQuery)
		var best []string
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := searchkit.ReadSearchEngine(ctx, tx, text)
			if err != nil {
				t.Fatal(err)
			}
			all, narrow := scoredItems(t, ctx, tx, engine, []string{"HOME"}), search.path == pathOneNarrow
			if len(all) != search.matches {
				t.Fatalf("%s: %d rows match, want the fixture's %d", search.name, len(all), search.matches)
			}
			best = itemNames(bestItems(all, search.kinds, narrow))
			requireSameList(t, search.name, bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, oneList))), best)
		})
		search.query.Set("q", text)
		search.query.Set("keywords_only", "true")
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?"+search.query.Encode(), "alice", "dispatch/1.4.0 (tie)"))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: the search answered %d %s, want 200", search.name, response.Code, response.Body)
		}
		page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if page.Degraded != "" || page.Reachable != len(best) || page.Total != min(search.matches, contracts.SearchTotalCap) {
			t.Errorf("%s: the search answered degraded %q, reachable %d and total %d, want a whole answer of %d and %d",
				search.name, page.Degraded, page.Reachable, page.Total, len(best), min(search.matches, contracts.SearchTotalCap))
		}
		var hits []string
		for _, hit := range page.Results {
			hits = append(hits, hit.Kind+" "+hit.ID)
		}
		requireSameList(t, search.name+", the first page", hits, best[:searchkit.SearchDefaultLimit])
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", apitest.SearchIDOf(t, search.name, response))
		read := slices.IndexFunc(record.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepBM25ReadForTest })
		if read < 0 || record.Steps[read].Path != search.path || record.Steps[read].Outcome != core.SearchOutcomeOK {
			t.Errorf("%s: the record's steps are %+v, want %s on %s with the outcome %s", search.name, record.Steps, searchkit.SearchStepBM25ReadForTest, search.path, core.SearchOutcomeOK)
		}
	}
}

func pagedHits(t *testing.T, query url.Values, page func(url.Values) (hits []string, reachable int)) []string {
	t.Helper()
	query.Set("limit", strconv.Itoa(search.SearchMaxLimitForTest))
	var paged []string
	for reachable := 1; len(paged) < reachable; {
		query.Set("offset", strconv.Itoa(len(paged)))
		hits, of := page(query)
		if len(hits) == 0 {
			t.Fatalf("the page from %d of %d reachable hits is empty", len(paged), of)
		}
		paged, reachable = append(paged, hits...), of
	}
	return paged
}

// TestThePagesReachTheWholeKeywordList fills one kind far past its hundredth place, so that a page
// cut at a hundred of each kind would end the answer there.
func TestThePagesReachTheWholeKeywordList(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(5, 5))
	var rows []keywordRow
	const comments = 350
	for at := range comments {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(1+at%5, at%4, at%30, draw), at: keywordRowsEpoch.Add(time.Duration(at) * time.Minute)})
	}
	for _, meaning := range []bool{false, true} {
		t.Run(fmt.Sprintf("meaning %t", meaning), func(t *testing.T) {
			t.Parallel()
			options := testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}, SearchOneKeywordList: true}
			handler, database, _ := testserver.NewTestServer(t, options)
			apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
			seedKeywordRows(t, database, rows)
			query := url.Values{"q": {keywordListQuery}, "keywords_only": {strconv.FormatBool(!meaning)}}
			paged := pagedHits(t, query, func(query url.Values) (hits []string, reachable int) {
				body := apitest.SearchResponse(t, handler, query.Encode())
				if body.Degraded != "" || body.Total != comments {
					t.Fatalf("the search answered degraded %q and total %d, want a full answer of %d", body.Degraded, body.Total, comments)
				}
				for _, hit := range body.Results {
					hits = append(hits, hit.Kind+" "+hit.ID)
				}
				return hits, body.Reachable
			})
			if len(paged) != searchkit.SearchKeywordListRows {
				t.Errorf("the pages reach %d hits, want the keyword list's %d", len(paged), searchkit.SearchKeywordListRows)
			}
			parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}}.parameters(t, oneList)
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				requireSameList(t, "the pages", paged, bm25BodyList(readKeywordList(t, ctx, tx, parameters)))
			})
		})
	}
}

// TestATitleThatHoldsEveryWordStandsInTheFirstPageBesideAFullKeywordList puts one issue, whose title
// holds every word once among many others, beside more comments that score better than the keyword
// list holds.
func TestATitleThatHoldsEveryWordStandsInTheFirstPageBesideAFullKeywordList(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(9, 9))
	var rows []keywordRow
	for at := range searchkit.SearchKeywordListRows + 50 {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(4, 4, at%10, draw), at: keywordRowsEpoch.Add(time.Duration(at) * time.Minute)})
	}
	rows = append(rows, keywordRow{kind: "issue", project: "HOME", text: keywordText(1, 1, 60, draw), at: keywordRowsEpoch})
	handler, database, _ := testserver.NewTestServer(t, serverOnLists(oneList))
	apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
	seedKeywordRows(t, database, rows)
	const issue = "issue HOME-1001"
	for _, search := range []keywordListSearch{
		{name: "wide", fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}},
		{name: "narrow", fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME")}},
	} {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			read := readKeywordList(t, ctx, tx, search.parameters(t, oneList))
			list := bm25BodyList(read)
			if better := slices.Index(list, issue); search.name == "wide" && (len(list) != searchkit.SearchKeywordListRows || better >= 0) {
				t.Fatalf("%s: the keyword list holds %d rows and %s at %d, want %d better rows and not the issue", search.name, len(list), issue, better, searchkit.SearchKeywordListRows)
			}
			if _, title := bm25ReadLists(read, "HOME-1001"); !title {
				t.Errorf("%s: the title list lacks %s, whose title holds every word", search.name, issue)
			}
		})
	}
	page := apitest.SearchResponse(t, handler, url.Values{"q": {keywordListQuery}, "keywords_only": {"true"}}.Encode())
	if apitest.SearchResultOf(page, "issue", "HOME-1001") == nil {
		t.Errorf("the first %d hits lack %s, whose title holds every word", len(page.Results), issue)
	}
}

// TestARowPastTheHundredthPlaceOfItsKindTakesItsPlaceByItsOwnWindow searches comments that hold one
// word, the newest first in the keyword list. Only those past the hundredth place have a window, as
// many as the walk over own windows reads. A hundred comments without the word are nearer to the
// query. With the vector arms off, each comment past the hundredth place adds its place among the
// windows of the comments that words find. With every arm on, the arm reaches the project and its
// list of comments holds the hundred nearer ones alone, so each comment past the hundredth place,
// which that list does not hold, adds its place by its own window after them: the list by meaning
// is one list by similarity, and a row that words find and that list does not hold yet goes into it
// by its own similarity (searchOwnWindowLegs). A second project holds two documents that hold another
// word, each with one window farther from the query than a hundred documents without the word: with
// the arms off each adds its place among the documents that words find, with every arm on its place
// after the hundred that the arm lists.
func TestARowPastTheHundredthPlaceOfItsKindTakesItsPlaceByItsOwnWindow(t *testing.T) {
	t.Parallel()
	const project, pages, first, comments = "OWNL", "OWND", contracts.SearchKindDepth, contracts.SearchKindDepth + searchkit.SearchOwnWindowCommentWindows
	for _, arms := range []bool{true, false} {
		t.Run(fmt.Sprintf("vector arms %t", arms), func(t *testing.T) {
			t.Parallel()
			run := core.MeaningVectorArmsOff
			if arms {
				run = core.MeaningVectorArmsAll
			}
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: filteredEmbedder{}, MeaningVectorArms: run, SearchOneKeywordList: true, KeywordListWideRows: 1})
			host := apitest.CreateInteractionIssue(t, handler, project, "Keep the ledger", "").Key
			written := 0
			write := func(text string, similarity int) string {
				written++
				return apitest.SearchComment(t, handler, host, "alice", text+" "+filteredMarker(written, similarity)+".")
			}
			for n := range contracts.SearchKindDepth {
				write("A near note", 900-n)
			}
			keyword := make([]string, comments)
			for place := comments; place > 0; place-- {
				keyword[place-1] = write("A farplace note", 600-place)
			}
			if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": pages, "name": pages + " project"}, "alice"); response.Code != http.StatusCreated {
				t.Fatalf("create the project %s: status=%d body=%s", pages, response.Code, response.Body.String())
			}
			for n := range contracts.SearchKindDepth {
				testserver.CreateProjectDocument(t, handler, pages, fmt.Sprintf("near-%03d.md", n), "A near page "+filteredMarker(n+1, 900-n)+".\n")
			}
			farther := map[string]int{
				testserver.CreateProjectDocument(t, handler, pages, "far-one.md", "Farpage farpage farpage notes "+filteredMarker(1, 500)+".\n").ID: 1,
				testserver.CreateProjectDocument(t, handler, pages, "far-two.md", "Farpage notes "+filteredMarker(2, 450)+".\n").ID:                 2,
			}
			testserver.AwaitBackgroundWrites(t, served)
			testserver.WindowOwedOwners(t, deps)
			apitest.ProcessAllPending(t, database, filteredEmbedder{})
			apitest.DrainSearchItems(t, t.Context(), database)
			apitest.SeedExec(t, database, "the windows of the first hundred comments with the word gone",
				`delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) in (select 'comment/' || n from unnest($1::text[]) n)`, keyword[:first])
			listed := 0
			if arms {
				buildWalkTwinGraphs(t, database, project, pages)
				listed = contracts.SearchKindDepth
			}
			hits := map[string]displaymodel.SearchResult{}
			for offset, limit := 0, 50; offset == len(hits); offset += limit {
				page := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", url.Values{"q": {"farplace"}, "project": {project},
					"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}.Encode())
				if page.Degraded != "" {
					t.Fatalf("the search is degraded: %q", page.Degraded)
				}
				for _, hit := range page.Results {
					hits[hit.ID] = hit
				}
			}
			var wrong []string
			for at, id := range keyword {
				want, walked := 1/float64(searchkit.SearchFusionKForTest+at+1), at >= first
				if walked {
					want += 1 / float64(searchkit.SearchFusionKForTest+listed+at-first+1)
				}
				hit, answered := hits[id]
				if !answered || math.Abs(hit.Rank-want) > 1e-12 || walked != (hit.BlockID != nil) {
					wrong = append(wrong, fmt.Sprintf("place %d: answered %t, rank %v of %v, block %t of %t", at+1, answered, hit.Rank, want, hit.BlockID != nil, walked))
				}
			}
			if len(wrong) > 0 {
				t.Errorf("%d of %d comments hold another rank than their places give, or another block: %v", len(wrong), comments, wrong[max(0, len(wrong)-3):])
			}
			byWords := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", url.Values{"q": {"farpage"}, "project": {pages}, "keywords_only": {"true"}}.Encode()).Results
			found := apitest.SearchResponseOn(t, handler, "/api/v1/search/results", url.Values{"q": {"farpage"}, "project": {pages}, "limit": {"50"}}.Encode())
			if len(byWords) != len(farther) || found.Degraded != "" {
				t.Fatalf("the documents' words find %d documents, and their search is degraded %q, want the %d farther documents and no mark", len(byWords), found.Degraded, len(farther))
			}
			for at, byWord := range byWords {
				want := 1/float64(searchkit.SearchFusionKForTest+at+1) + 1/float64(searchkit.SearchFusionKForTest+listed+farther[byWord.ID])
				hit := apitest.SearchResultOf(found, "document", byWord.ID)
				if hit == nil || math.Abs(hit.Rank-want) > 1e-12 || hit.BlockID == nil {
					t.Errorf("the document at keyword place %d, %d of the farther ones by meaning, answers %+v, want rank %v and its window's block", at+1, farther[byWord.ID], hit, want)
				}
			}
		})
	}
}

// TestAStatusCommentStandsInTheKeywordListByTheScoreOfItsReadersText gives a reader who may not read
// every project a generated status comment that names an issue of a private one, first behind half a
// list of better comments and before worse ones, then behind more better comments than the list holds.
// The narrow list holds no more comments with the status comment than without it.
func TestAStatusCommentStandsInTheKeywordListByTheScoreOfItsReadersText(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, serverOnLists(oneList))
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	status := "comment " + testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	rig.MakePrivate(t)
	crowd := func(text string, count int) {
		apitest.SeedExec(t, rig.Database, "comments that hold the word", `insert into comments (issue_key, author, body)
			select $1, '{"kind":"user","id":"alice"}', $2::text || n from generate_series(1, $3::int) n`, parent, text, count)
		apitest.DrainSearchItems(t, t.Context(), rig.Database)
		spillSearchIndexes(t, rig.Database)
	}
	const better = searchkit.SearchKeywordListRows / 2
	crowd("moved "+keywordFiller(60, rand.New(rand.NewPCG(3, 3)))+" note ", searchkit.SearchKeywordListRows)
	fields := searchkit.SearchParametersFieldsForTest{Text: "moved", Project: apitest.BrokerTestProject, WideRows: 1 << 20,
		Viewer: model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}}}
	inTransaction(t, rig.Database, func(ctx context.Context, tx pgx.Tx) {
		if list := bm25BodyList(readKeywordList(t, ctx, tx, keywordListSearch{fields: fields}.parameters(t, oneList))); len(list) != contracts.SearchKindDepth || list[0] != status {
			t.Errorf("the narrow list holds %d rows and the status comment at %d, want it first of %d", len(list), slices.Index(list, status), contracts.SearchKindDepth)
		}
	})
	crowd("moved moved moved note ", better)
	fields.WideRows = 1
	parameters := keywordListSearch{fields: fields}.parameters(t, oneList)
	for _, step := range []struct {
		better, place int
	}{{better, better}, {searchkit.SearchKeywordListRows, -1}} {
		if step.better > better {
			crowd("moved moved moved further note ", step.better-better)
		}
		inTransaction(t, rig.Database, func(ctx context.Context, tx pgx.Tx) {
			list := bm25BodyList(readKeywordList(t, ctx, tx, parameters))
			if at := slices.Index(list, status); len(list) != searchkit.SearchKeywordListRows || at != step.place {
				t.Errorf("behind %d better comments the keyword list holds %d rows and the status comment at %d, want %d rows and %d",
					step.better, len(list), at, searchkit.SearchKeywordListRows, step.place)
			}
		})
	}
}

// TestStatusCommentsTakeNoPlaceOfAnotherKindInTheNarrowList gives a reader who may not read every
// project as many status comments as the one list holds rows, all better than the one ask that holds
// the word. The narrow list keeps the comments of one kind and the ask behind them.
func TestStatusCommentsTakeNoPlaceOfAnotherKindInTheNarrowList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, serverOnLists(oneList))
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	for range searchkit.SearchKeywordListRows {
		testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	}
	ask := "ask " + apitest.CreateSearchAsk(t, rig.Handler, parent, "moved "+keywordFiller(60, rand.New(rand.NewPCG(5, 5))))
	rig.MakePrivate(t)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	fields := searchkit.SearchParametersFieldsForTest{Text: "moved", Project: apitest.BrokerTestProject, WideRows: 1 << 20,
		Viewer: model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}}}
	inTransaction(t, rig.Database, func(ctx context.Context, tx pgx.Tx) {
		list := bm25BodyList(readKeywordList(t, ctx, tx, keywordListSearch{fields: fields}.parameters(t, oneList)))
		if at := slices.Index(list, ask); len(list) != contracts.SearchKindDepth+1 || at != contracts.SearchKindDepth {
			t.Errorf("the narrow list holds %d rows and the ask at %d, want %d comments and the ask behind them", len(list), at, contracts.SearchKindDepth)
		}
	})
}

// Each kind of a search is read through its own index on the narrow way and through the shared index
// on the wide one, whichever kinds the search names. Where a kind's own index is missing, that kind
// alone takes the shared index: its best rows are then those by the shared index's score, and the
// other kinds keep theirs. An index that is still being built counts as missing.
//
// Negative control: a read that goes on using a missing index fails, since the index is gone.
func TestEachKindIsReadThroughItsOwnIndexOrTheSharedOne(t *testing.T) {
	t.Parallel()
	const seed = 7303
	database := newKeywordListWorld(t, randomKeywordRows(rand.New(rand.NewPCG(seed, seed)), map[string]int{"HOME": contracts.SearchKindDepth + 30}), "HOME")
	var items []scoredItem
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := searchkit.ReadSearchEngine(ctx, tx, keywordListQuery)
		if err != nil {
			t.Fatal(err)
		}
		items = scoredItems(t, ctx, tx, engine, []string{"HOME"})
	})
	var missing store.SearchIndexSet
	for _, gone := range []string{"", "ask", "comment"} {
		if gone != "" {
			index := searchkit.SearchBM25KindIndexForTest(gone)
			apitest.SeedExec(t, database, "no index of its own for "+gone, "drop index "+index)
			missing |= missingSearchIndex(t, index)
			for at := range items {
				if items[at].kind == gone {
					items[at].ownExact = items[at].exact
				}
			}
		}
		for _, kinds := range [][]string{{"comment", "ask"}, {"ask", "document"}, {"issue", "document", "comment"}, nil} {
			for _, path := range []string{pathOneWide, pathOneNarrow} {
				name := fmt.Sprintf("%v, %s, without %q last", kinds, path, gone)
				fields := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", MissingIndexes: missing}
				if path == pathOneWide {
					fields.WideRows = 1
				}
				matching := slices.DeleteFunc(slices.Clone(items), func(item scoredItem) bool { return len(kinds) > 0 && !slices.Contains(kinds, item.kind) })
				inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
					read := readKeywordList(t, ctx, tx, keywordListSearch{name: name, fields: fields, kinds: kinds}.parameters(t, oneList))
					if got := searchkit.SearchBM25ReadPathForTest(&read); got != path {
						t.Errorf("%s: read on the path %q", name, got)
					}
					list := bm25BodyList(read)
					if fault := listFault(list, matching, kinds, path == pathOneNarrow); fault != "" {
						t.Errorf("%s: the keyword list is not the best rows: %s", name, fault)
					}
					if len(list) == len(matching) {
						t.Errorf("%s: the list holds all %d matching rows, so its cut is not tested", name, len(matching))
					}
				})
			}
		}
	}
}

// TestASearchForANumberLeadsWithTheIssuesOfThatNumber searches for 7 beside comments that hold the
// number. The issues of that number lead the answer in the order of the read with a list for each
// kind, and only those of the project where one is named. An issue of that number in a project that
// the reader may not see changes nothing in the answer.
func TestASearchForANumberLeadsWithTheIssuesOfThatNumber(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &nearEmbedder{}, SearchOneKeywordList: true})
	sevenIssues := func(project string) {
		t.Helper()
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
		last := ""
		for range 6 {
			last = apitest.CreateSearchIssue(t, handler, project, "Host thread", "Notes.")
		}
		if last != project+"-7" {
			t.Fatalf("the seventh issue of %s is %s", project, last)
		}
	}
	settle := func() {
		t.Helper()
		apitest.DrainSearchItems(t, t.Context(), database)
		apitest.ProcessAllPending(t, database, &nearEmbedder{})
		spillSearchIndexes(t, database)
	}
	sevenIssues("SIDE")
	sevenIssues("HOME")
	var comments []keywordRow
	for words := range 12 {
		comments = append(comments, keywordRow{kind: "comment", project: "HOME", text: "room 7" + strings.Repeat(" north", words), at: keywordRowsEpoch})
	}
	seedKeywordRows(t, database, comments)
	settle()
	var searches []totalSearch
	for _, project := range []string{"", "HOME"} {
		for way, wideRows := range map[string]int{"wide": 1, "narrow": 1 << 20} {
			for _, meaning := range []bool{false, true} {
				searches = append(searches, totalSearch{name: fmt.Sprintf("%s, in the project %q, by meaning too %t", way, project, meaning), served: served, meaning: meaning,
					fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME", "SIDE"), Project: project, WideRows: wideRows, Text: "7"}})
			}
		}
	}
	type answer struct {
		rows  []string
		total int
	}
	read := func(search totalSearch, lists searchkit.SearchKeywordLists, change func(*searchkit.SearchParametersFieldsForTest)) answer {
		t.Helper()
		response := search.answer(t, lists, change)
		rows := make([]string, len(response.Results))
		for at, result := range response.Results {
			rows[at] = result.Kind + " " + result.ID
		}
		return answer{rows, response.Total}
	}
	first := make([]answer, len(searches))
	for at, search := range searches {
		want := []string{"issue HOME-7", "issue SIDE-7"}
		if search.fields.Project != "" {
			want = want[:1]
		}
		first[at] = read(search, oneList, func(*searchkit.SearchParametersFieldsForTest) {})
		old := read(search, kindLists, func(*searchkit.SearchParametersFieldsForTest) {})
		if len(first[at].rows) <= len(want) || len(old.rows) <= len(want) {
			t.Fatalf("%s: the one list answers %v and the lists for each kind %v, want comments behind %v", search.name, first[at], old, want)
		}
		lead := first[at].rows[:len(want)]
		if !slices.Equal(lead, old.rows[:len(want)]) || !slices.Equal(slices.Sorted(slices.Values(lead)), want) || first[at].total != old.total {
			t.Errorf("%s: the answer of %d rows begins with %v, want %v in the order of the lists for each kind, %v of %d", search.name, first[at].total, lead, want, old.rows[:len(want)], old.total)
		}
	}
	sevenIssues("PRIV")
	settle()
	for at, search := range searches {
		if now := read(search, oneList, func(*searchkit.SearchParametersFieldsForTest) {}); !slices.Equal(now.rows, first[at].rows) || now.total != first[at].total {
			t.Errorf("%s: beside an issue of that number that the reader may not see the answer is %v, want the first one, %v", search.name, now, first[at])
		}
		all := read(search, oneList, func(f *searchkit.SearchParametersFieldsForTest) { f.Viewer, f.Project = apitest.EveryProjectViewer, "" })
		if !slices.Contains(all.rows[:min(3, len(all.rows))], "issue PRIV-7") {
			t.Errorf("control: the answer of a reader of every project begins with %v, want issue PRIV-7 among the first three", all.rows[:min(3, len(all.rows))])
		}
	}
}
