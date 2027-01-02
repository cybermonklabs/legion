//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math"
	"math/bits"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type measuredText struct {
	kind   string
	words  int
	counts map[string]int
}

const measuredTextSQL = `select made.kind, made.name, coalesce(sum(cardinality(u.positions)), 0)::int,
	       coalesce(jsonb_object_agg(u.lexeme, cardinality(u.positions)) filter (where u.lexeme = any($1)), '{}')
	  from (%s) made(kind, name, text) left join lateral unnest(to_tsvector('english', made.text)) u on true
	 group by made.kind, made.name`

func measuredTexts(t *testing.T, database *store.Store, of string, lexemes ...string) map[string]measuredText {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), fmt.Sprintf(measuredTextSQL, of), lexemes)
	if err != nil {
		t.Fatalf("measure the texts: %v", err)
	}
	texts, name := map[string]measuredText{}, ""
	var text measuredText
	if _, err := pgx.ForEachRow(rows, []any{&text.kind, &name, &text.words, &text.counts}, func() error {
		texts[name] = text
		text.counts = nil
		return nil
	}); err != nil {
		t.Fatalf("measure the texts: %v", err)
	}
	return texts
}

func (text measuredText) score(weights map[string]float64, mean float64) float64 {
	length := text.words
	if over := length - 24; over >= 16 {
		cut := bits.Len(uint(over)) - 4
		length = 24 + over>>cut<<cut
	}
	score := 0.0
	for lexeme, count := range text.counts {
		tf := float64(count)
		score += weights[lexeme] * tf * 2.2 / (tf + 1.2*(0.25+0.75*float64(length)/mean))
	}
	return score
}

// TestTheLiveMeanOrdersTheOneListByTheTextsThatExist deletes long documents and comments, which the
// indexes go on counting, so their mean length is several times that of the texts that exist. With the
// live mean the one list then stands in the order that this test calculates from the number of texts in
// the index over every kind, its number of texts with each word and the counted mean: short and long
// texts, one whose long text has no stored words, one that holds a word too often for its rank to count
// it, and a status comment by the text that its reader sees. Every way of reading takes these same
// weights, also where each kind's own index chose the rows. Without a count, or with one older than an
// hour, the list stands in the order of the index's own mean.
func TestTheLiveMeanOrdersTheOneListByTheTextsThatExist(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, serverOnLists(oneList))
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	status := "comment " + testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	rig.MakePrivate(t)
	database, draw := rig.Database, rand.New(rand.NewPCG(7302, 5))
	var rows []keywordRow
	add := func(kind, text string) {
		rows = append(rows, keywordRow{kind: kind, project: apitest.BrokerTestProject, text: text, at: keywordRowsEpoch})
	}
	for _, kind := range keywordListKinds {
		for range 14 {
			add(kind, keywordText(draw.IntN(4), 1+draw.IntN(3), 3+draw.IntN(150), draw))
		}
	}
	for _, kind := range []string{"comment", "document"} {
		add(kind, keywordText(9, 4, 900, draw))
		add(kind, keywordText(3, 1, 1400, draw)+" unstored")
		for range 25 {
			add(kind, keywordFiller(4000, draw)+" departed")
		}
	}
	add("comment", keywordText(120, 1, 20, draw))
	seedKeywordRows(t, database, rows)
	apitest.SeedExec(t, database, "long texts without stored words", `delete from search_items_bm25_terms w using search_items s where s.kind = w.kind and s.id = w.id and s.search @@ 'unstor'`)

	const every = `select s.kind, s.kind || ' ' || s.id, s.text from search_items s`
	indexed := measuredTexts(t, database, every)
	apitest.SeedExec(t, database, "the departed texts", `delete from search_items where search @@ 'depart'`)
	if counted, err := database.CountSearchItemLengths(t.Context(), 0); err != nil || !counted {
		t.Fatalf("counted the lengths: %v, %v", counted, err)
	}

	texts := measuredTexts(t, database, every, "aurora", "tidewat", "move")
	var items, inIndex, words, wordsInIndex, mean float64
	holding, weights := map[string]float64{}, map[string]float64{}
	for _, text := range indexed {
		inIndex, wordsInIndex = inIndex+1, wordsInIndex+float64(text.words)
	}
	for _, text := range texts {
		items, words = items+1, words+float64(text.words)
		for lexeme := range text.counts {
			holding[lexeme]++
		}
	}
	for lexeme, held := range holding {
		weights[lexeme] = math.Log(1 + (inIndex-held+0.5)/(held+0.5))
	}
	if err := database.Pool.QueryRow(t.Context(), `select `+store.SearchItemMeanLength("''")).Scan(&mean); err != nil {
		t.Fatal(err)
	}
	if exact := words / items; math.Abs(mean/exact-1) > 0.05 {
		t.Errorf("the counted mean length is %.1f, want within 5%% of %.1f", mean, exact)
	}
	if wordsInIndex/inIndex < 3*words/items {
		t.Fatalf("the index counts a mean length of %.1f, want at least 3 times the %.1f of the texts", wordsInIndex/inIndex, words/items)
	}
	seen := measuredTexts(t, database, `select 'comment', 'status', `+store.QuoteLiteral(contracts.DispatchStatusCommentHiddenMove), "aurora", "tidewat", "move")["status"]

	fields := searchkit.SearchParametersFieldsForTest{Text: strings.Join([]string{"aurora", "tidewater", "moved"}, " "), Project: apitest.BrokerTestProject,
		Viewer: model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}}}
	read := func(search keywordListSearch, live bool) (list []string) {
		t.Helper()
		parameters := search.parameters(t, oneList)
		*searchkit.SearchParametersLiveMeanForTest(&parameters) = live
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) { list = bm25BodyList(readKeywordList(t, ctx, tx, parameters)) })
		return list
	}
	wide := fields
	wide.WideRows = 1
	everyWide, everyNarrow := keywordListSearch{name: "every kind, wide", fields: wide}, keywordListSearch{name: "every kind, narrow", fields: fields}
	for _, search := range []keywordListSearch{
		everyWide,
		{name: "comments and documents, wide", fields: wide, kinds: []string{"comment", "document"}},
		everyNarrow,
		{name: "documents and issues, narrow", fields: fields, kinds: []string{"document", "issue"}},
		{name: "comments, narrow", fields: fields, kinds: []string{"comment"}},
	} {
		score := func(name string) float64 {
			if name == status {
				return seen.score(weights, mean)
			}
			return texts[name].score(weights, mean)
		}
		var want []string
		for name, text := range texts {
			if len(text.counts) > 0 && (len(search.kinds) == 0 || slices.Contains(search.kinds, text.kind)) {
				want = append(want, name)
			}
		}
		list, before := read(search, true), read(search, false)
		if slices.Equal(list, before) {
			t.Errorf("%s: the live mean leaves the order as it was", search.name)
		}
		for at := 1; at < len(list); at++ {
			if better, worse := score(list[at]), score(list[at-1]); better > worse*(1+1e-5) {
				t.Errorf("%s: place %d holds %s with the score %v behind %s with %v", search.name, at+1, list[at], better, list[at-1], worse)
			}
		}
		slices.Sort(list)
		slices.Sort(want)
		requireSameList(t, search.name+", by name", list, want)
	}

	for _, search := range []keywordListSearch{everyWide, everyNarrow} {
		byIndex, byTexts := read(search, false), read(search, true)
		padded := search
		padded.fields.Text += " zzqxzz"
		requireSameList(t, search.name+", with a word whose weight no probe tells", read(padded, true), read(padded, false))
		t.Run(search.name+", an old count", func(t *testing.T) {
			apitest.SeedExec(t, database, "a count of an hour and a minute ago", `update search_item_lengths set counted_at = now() - interval '61 minutes'`)
			requireSameList(t, search.name, read(search, true), byIndex)
			apitest.SeedExec(t, database, "a count of 59 minutes ago", `update search_item_lengths set counted_at = now() - interval '59 minutes'`)
			requireSameList(t, search.name, read(search, true), byTexts)
		})
	}
	apitest.SeedExec(t, database, "no count", `delete from search_item_lengths`)
	for _, search := range []keywordListSearch{everyWide, everyNarrow} {
		requireSameList(t, search.name+", no count", read(search, true), read(search, false))
	}
}

// TestTheLiveMeanChangesTheOrderAndNeverTheRows gives one short text that holds the word once and more
// long ones that hold it often than the list has places. By the mean length of the index the short text
// is the worst, and the list leaves it out. By the live mean, a seventh of that, it is better than
// every row of the list. The setting orders the list anew, and the short text stays out: the same rows
// in every page, and the same total. So the mean, which hidden texts move, tells no reader of a row.
func TestTheLiveMeanChangesTheOrderAndNeverTheRows(t *testing.T) {
	t.Parallel()
	const long, mean, limit = searchkit.SearchKeywordListRows + 30, 60, 50
	handler, database, _, served := testserver.NewRegisteredTestServer(t, serverOnLists(oneList))
	apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
	draw := rand.New(rand.NewPCG(7302, 6))
	rows := []keywordRow{{kind: "comment", project: "HOME", text: keywordText(1, 0, 12, draw) + " brief", at: keywordRowsEpoch}}
	for at := range long {
		rows = append(rows, keywordRow{kind: "comment", project: "HOME", text: keywordText(5+at%4, 0, 380+at%7*10, draw), at: keywordRowsEpoch})
	}
	seedKeywordRows(t, database, rows)
	apitest.SeedExec(t, database, "a mean length", `insert into search_item_lengths (kind, items, words, counted_at) values ('comment', 1, $1, now())`, float64(mean))
	texts := measuredTexts(t, database, `select s.kind, s.kind || ' ' || s.id, s.text from search_items s`, "aurora")
	var short string
	if err := database.Pool.QueryRow(t.Context(), `select kind || ' ' || id from search_items where search @@ 'brief'`).Scan(&short); err != nil {
		t.Fatal(err)
	}
	for _, way := range []struct {
		wideRows, places int
	}{{1, searchkit.SearchKeywordListRows}, {1 << 20, contracts.SearchKindDepth}} {
		served.KeywordListWideRows = way.wideRows
		lists := map[bool][]string{}
		for _, live := range []bool{false, true} {
			served.Deps.SearchLiveMean = live
			for offset := 0; offset == len(lists[live]); offset += limit {
				response := apitest.ServeSearch(handler, apitest.SearchAs(fmt.Sprintf("/api/v1/search/results?q=aurora&keywords_only=true&project=HOME&limit=%d&offset=%d", limit, offset), "alice", ""))
				if response.Code != http.StatusOK {
					t.Fatalf("the search answered %d %s, want 200", response.Code, response.Body)
				}
				page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				if page.Total != long+1 {
					t.Errorf("live mean %t: the total is %d, want %d", live, page.Total, long+1)
				}
				for _, hit := range page.Results {
					lists[live] = append(lists[live], hit.Kind+" "+hit.ID)
				}
			}
			if len(lists[live]) != way.places || slices.Contains(lists[live], short) {
				t.Errorf("live mean %t: the pages hold %d rows, the short text among them: %t; want %d without it", live, len(lists[live]), slices.Contains(lists[live], short), way.places)
			}
		}
		weight := map[string]float64{"aurora": 1}
		if best := texts[lists[true][0]].score(weight, mean); best >= texts[short].score(weight, mean) {
			t.Errorf("the first row scores %v by the live mean, want less than the %v of the short text", best, texts[short].score(weight, mean))
		}
		if slices.Equal(lists[true], lists[false]) {
			t.Error("the live mean leaves the order as it was")
		}
		slices.Sort(lists[true])
		slices.Sort(lists[false])
		requireSameList(t, fmt.Sprintf("the pages of %d rows, by name", way.places), lists[true], lists[false])
	}
}

// TestManyLongFilesLeaveTheOrderOfOtherTexts searches a word that two comments hold: a short one once
// and a long one three times. By the mean length of the texts beside them the short one is the better.
// A hundred long files without the word then bring the mean of all rows to where the long one is the
// better. The live mean leaves files out, so the two keep their order.
func TestManyLongFilesLeaveTheOrderOfOtherTexts(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, serverOnLists(oneList))
	apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
	draw := rand.New(rand.NewPCG(9261, 1))
	comment := func(text string) keywordRow {
		return keywordRow{kind: "comment", project: "HOME", text: text, at: keywordRowsEpoch}
	}
	rows := []keywordRow{comment(keywordText(1, 0, 11, draw) + " brief"), comment(keywordText(3, 0, 300, draw))}
	for range 10 {
		rows = append(rows, comment(keywordFiller(60, draw)))
	}
	seedKeywordRows(t, database, rows)
	count := func() (every float64) {
		t.Helper()
		if counted, err := database.CountSearchItemLengths(t.Context(), 0); err != nil || !counted {
			t.Fatalf("counted the lengths: %v, %v", counted, err)
		}
		if err := database.Pool.QueryRow(t.Context(), `select sum(words) / sum(items) from search_item_lengths`).Scan(&every); err != nil {
			t.Fatal(err)
		}
		return every
	}
	texts := measuredTexts(t, database, `select s.kind, s.kind || ' ' || s.id, s.text from search_items s`, "aurora")
	var short, long string
	for name, text := range texts {
		switch text.counts["aurora"] {
		case 1:
			short = name
		case 3:
			long = name
		}
	}
	shortToLong := func(mean float64) float64 {
		weight := map[string]float64{"aurora": 1}
		return texts[short].score(weight, mean) / texts[long].score(weight, mean)
	}
	require := func(state string) {
		t.Helper()
		for name, wideRows := range map[string]int{"wide": 1, "narrow": 1 << 20} {
			search := keywordListSearch{name: name, fields: searchkit.SearchParametersFieldsForTest{Text: "aurora", Project: "HOME", WideRows: wideRows,
				Viewer: model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"HOME"}}}}
			parameters := search.parameters(t, oneList)
			*searchkit.SearchParametersLiveMeanForTest(&parameters) = true
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				requireSameList(t, state+", "+name, bm25BodyList(readKeywordList(t, ctx, tx, parameters)), []string{short, long})
			})
		}
	}
	if mean := count(); shortToLong(mean) < 1.1 {
		t.Fatalf("the long comment is as good as the short one by the mean %.1f of the texts without files", mean)
	}
	require("without files")

	apitest.SeedExec(t, database, "long files", `with made as (
		insert into artifacts (project_key, slug, name, kind, created_by)
		select 'HOME', 'upload-' || n, 'upload-' || n || '.log', 'file', '{"kind":"user","id":"alice"}' from generate_series(1, 100) n returning id)
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, '\x', 'text/plain', 0, '', '[]' from made`)
	apitest.SeedExec(t, database, "the files' text", `update file_text set state = 'text', text = $1`, keywordFiller(3000, draw))
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	if mean := count(); shortToLong(mean) > 0.9 {
		t.Fatalf("the short comment is as good as the long one by the mean %.1f of all rows, files among them", mean)
	}
	require("with a hundred long files")
}
