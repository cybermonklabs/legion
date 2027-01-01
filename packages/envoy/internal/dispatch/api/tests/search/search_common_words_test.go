//go:build testhooks

package search_test

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	pathOneWideRare = "one-wide-rare"
	rareWordsScan   = 501
	rareWordsShare  = 1.0 / 8
)

var (
	seesHomeAlone = model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"HOME"}}
	seesHomePriv  = model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"HOME", "PRIV"}}
)

func readWithCommonWords(t *testing.T, database *store.Store, skip bool, fields searchkit.SearchParametersFieldsForTest, kinds ...string) pathAnswer {
	t.Helper()
	fields.SkipsCommon = skip
	return readPathAnswer(t, database, keywordListSearch{fields: fields, kinds: kinds}.parameters(t, oneList))
}

func bestFoundBy(t *testing.T, database *store.Store, rare, text string, projects ...string) (best []string) {
	t.Helper()
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		scored := func(words string) []scoredItem {
			engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, words)
			if err != nil {
				t.Fatal(err)
			}
			return scoredItems(t, ctx, tx, engine, projects)
		}
		byRare := slices.SortedFunc(slices.Values(scored(rare)), byScore(exactOf))
		if len(byRare) >= rareWordsScan {
			last := byRare[rareWordsScan-1].exact
			better := slices.IndexFunc(byRare, func(item scoredItem) bool { return item.exact >= last-1e-6 })
			if better < core.SearchKeywordListRows {
				better = len(byRare)
				if after := slices.IndexFunc(byRare, func(item scoredItem) bool { return item.exact > last+1e-6 }); after >= 0 {
					better = after
				}
			}
			byRare = byRare[:better]
		}
		found := map[string]bool{}
		for _, item := range byRare {
			found[item.kind+" "+item.id] = true
		}
		all := slices.DeleteFunc(scored(text), func(item scoredItem) bool { return !found[item.kind+" "+item.id] })
		best = itemNames(bestItems(all, nil, false))
	})
	return best
}

func rareWorld(t *testing.T) (database *store.Store) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, serverOnLists(oneList))
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	return database
}

type rareWord struct {
	word           string
	from, to, most int
}

func rareRows(words []rareWord, project string, rows int, draw *rand.Rand) []keywordRow {
	made := make([]keywordRow, rows)
	for at := range made {
		var text []string
		for _, word := range words {
			if at >= word.from && at < word.to {
				text = append(text, slices.Repeat([]string{word.word}, 1+draw.IntN(word.most))...)
			}
		}
		made[at] = keywordRow{kind: keywordListKinds[at%len(keywordListKinds)], project: project, at: keywordRowsEpoch.Add(time.Duration(draw.IntN(4000)) * time.Hour),
			text: strings.Join(text, " ") + " " + keywordFiller(5+draw.IntN(60), draw)}
	}
	return made
}

func commentOf(word string) []keywordRow {
	return []keywordRow{{kind: "comment", project: "HOME", at: keywordRowsEpoch, text: word + " in one comment more"}}
}

// TestTheRarerWordsOfASearchFindItsRowsAndAllWordsScoreThem compares the list of a search that leaves
// common words out of its scan with the best rows that its rarer words find, each of them scored by
// every word: where the rarer words stand in fewer rows than the scan reads, where they stand in more,
// so that the scan ends inside them, where it ends inside rows of one score that are all it read or
// that stand behind more rows than the list holds, where no row meets the search's quotes, so that it is
// read again by its words alone, and where a row was saved a moment ago. The search tells the total of
// all its words, and hidden rows change nothing.
func TestTheRarerWordsOfASearchFindItsRowsAndAllWordsScoreThem(t *testing.T) {
	t.Parallel()
	database := rareWorld(t)
	draw := rand.New(rand.NewPCG(7, 304))
	rows := rareRows([]rareWord{{"cobalt", 0, 3000, 6}, {"garnet", 0, 400, 3}, {"quartz", 300, 1200, 4}}, "HOME", 3400, draw)
	oneScore := func(word string, from, to, length, most int) {
		for at := from; at < to; at++ {
			common := 1 + at%most
			rows[at].kind, rows[at].text = "comment", strings.Join(append(slices.Repeat([]string{"cobalt"}, common), word, keywordFiller(length-common, draw)), " ")
		}
	}
	oneScore("borax", 1200, 2000, 31, 5)
	oneScore("agate", 2000, 2400, 30, 2)
	oneScore("agate", 2400, 2900, 32, 5)
	seedKeywordRows(t, database, rows)
	fields := searchkit.SearchParametersFieldsForTest{Viewer: seesHomeAlone}
	unquoted := strings.NewReplacer(`"`, "", " -garnet", "")
	check := func(step string, fields searchkit.SearchParametersFieldsForTest) {
		t.Helper()
		for _, search := range []struct{ rare, text string }{{"garnet", "garnet cobalt"}, {"quartz", "cobalt quartz"}, {"garnet quartz", "quartz cobalt garnet"}, {"borax", "borax cobalt"}, {"agate", "cobalt agate"},
			{"garnet", `"fluorite" garnet cobalt`}, {"garnet borax", `"garnet borax" cobalt`}, {"quartz", `"cobalt fluorite" quartz -garnet`}} {
			fields.Text = search.text
			answer := readWithCommonWords(t, database, true, fields)
			requireSameList(t, step+": "+search.text, answer.list, bestFoundBy(t, database, search.rare, unquoted.Replace(search.text), "HOME"))
			if answer.path != pathOneWideRare || answer.matched != contracts.SearchTotalCap+1 {
				t.Errorf("%s: %s: the search took the way %q and told %d rows, want %q and %d", step, search.text, answer.path, answer.matched, pathOneWideRare, contracts.SearchTotalCap+1)
			}
			if whole := readWithCommonWords(t, database, false, fields); whole.path != pathOneWide || whole.matched != answer.matched {
				t.Errorf("%s: %s: with the setting unset the search took the way %q and told %d rows, want %q and %d", step, search.text, whole.path, whole.matched, pathOneWide, answer.matched)
			}
		}
	}
	check("a reader of one project", fields)
	named := fields
	named.Project, named.WideRows = "HOME", 1
	check("a search that names the project", named)
	seedKeywordRows(t, database, rareRows([]rareWord{{"cobalt", 0, 900, 6}, {"garnet", 0, 900, 6}, {"quartz", 0, 900, 6}, {"borax", 0, 900, 1}}, "PRIV", 900, draw))
	check("beside hidden rows", fields)
	apitest.SeedExec(t, database, "two comments saved a moment ago", `insert into comments (issue_key, author, body)
		values ('HOME-1', '{"kind":"user","id":"alice"}', 'garnet garnet garnet cobalt cobalt cobalt'), ('HOME-1', '{"kind":"user","id":"alice"}', 'cobalt cobalt cobalt cobalt')`)
	apitest.DrainSearchItems(t, t.Context(), database)
	check("beside rows that no index holds yet", fields)
}

func weightOf(rows, every int64) float64 {
	return math.Log(1 + (float64(every-rows)+0.5)/(float64(rows)+0.5))
}

func wordRows(t *testing.T, database *store.Store, word string, projects ...string) (rows, every int64) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where search @@ plainto_tsquery('english', $1)), count(*) filter (where length(search) > 0) from search_items where project_key = any($2)`, word, projects).Scan(&rows, &every); err != nil {
		t.Fatal(err)
	}
	return rows, every
}

// TestARowThatAReaderMayNotReadNeverChoosesTheWordsOfAScan stands each of the rule's three edges one
// readable row away: a common word in as many rows as the total counts, a rarer word in one row fewer
// than the list holds, and a common word one row's weight too heavy. Hidden rows enough to pass each
// edge change nothing for their reader, and do for one who may read them. Then one readable row does.
func TestARowThatAReaderMayNotReadNeverChoosesTheWordsOfAScan(t *testing.T) {
	t.Parallel()
	database := rareWorld(t)
	draw := rand.New(rand.NewPCG(7, 305))
	const commonRows, homeRows = contracts.SearchTotalCap, 1078
	heavy := int(math.Ceil(float64(homeRows+4)/math.Exp(weightOf(commonRows+1, homeRows+3)/rareWordsShare) - 0.5))
	seedKeywordRows(t, database, rareRows([]rareWord{{"cobalt", 0, commonRows, 3}, {"garnet", 0, 400, 3}, {"basalt", 0, core.SearchKeywordListRows - 1, 3}, {"dolomite", 0, heavy, 3}}, "HOME", homeRows, draw))
	read := func(viewer model.Viewer, text string) string {
		t.Helper()
		return readWithCommonWords(t, database, true, searchkit.SearchParametersFieldsForTest{Viewer: viewer, Text: text}).path
	}
	want := func(step string, viewer model.Viewer, text string, rare bool) {
		t.Helper()
		path := pathOneWide
		if rare {
			path = pathOneWideRare
		}
		if got := read(viewer, text); got != path {
			t.Errorf("%s: %q took the way %q, want %q", step, text, got, path)
		}
	}
	want("a common word in as many rows as the total counts", seesHomeAlone, "garnet cobalt", false)
	seedKeywordRows(t, database, rareRows([]rareWord{{"cobalt", 0, 200, 3}, {"basalt", 0, 50, 3}}, "PRIV", 200, draw))
	want("beside hidden rows of the common word", seesHomeAlone, "garnet cobalt", false)
	want("for a reader of those rows", seesHomePriv, "garnet cobalt", true)
	seedKeywordRows(t, database, commentOf("cobalt"))
	want("with one readable row more", seesHomeAlone, "garnet cobalt", true)
	want("a rarer word in one row fewer than the list holds", seesHomeAlone, "basalt cobalt", false)
	want("for a reader of fifty rows more", seesHomePriv, "basalt cobalt", true)
	seedKeywordRows(t, database, commentOf("basalt"))
	want("with one readable row more", seesHomeAlone, "basalt cobalt", true)
	common, every := wordRows(t, database, "cobalt", "HOME")
	rare, _ := wordRows(t, database, "dolomite", "HOME")
	if weightOf(common, every) <= rareWordsShare*weightOf(rare, every) || weightOf(common, every) > rareWordsShare*weightOf(rare-1, every) {
		t.Fatalf("the fixture stands at no edge of the weight: %d rows of the common word and %d of the rarer in %d", common, rare, every)
	}
	want("a common word that weighs a little too much", seesHomeAlone, "dolomite cobalt", false)
	want("for a reader of the hidden rows", seesHomePriv, "dolomite cobalt", true)
	apitest.SeedExec(t, database, "one readable row loses the rarer word", `update comments set body = replace(body, 'dolomite', 'marble')
		where id = (select id::uuid from search_items where kind = 'comment' and project_key = 'HOME' and search @@ plainto_tsquery('english', 'dolomite') order by id limit 1)`)
	apitest.DrainSearchItems(t, t.Context(), database)
	want("after one readable row loses the rarer word", seesHomeAlone, "dolomite cobalt", true)
}

// TestRowsThatDoNotCountChooseNoWordsOfAScan keeps a common word in one row more than the total counts,
// and takes one of them away without the word counts' knowledge: by a deleted document and by a comment
// whose deletion waits for the worker. Each time the search is read by every word, and again by its
// rarer word once the row is back or another stands for it.
func TestRowsThatDoNotCountChooseNoWordsOfAScan(t *testing.T) {
	t.Parallel()
	database := rareWorld(t)
	draw := rand.New(rand.NewPCG(7, 306))
	seedKeywordRows(t, database, rareRows([]rareWord{{"cobalt", 0, contracts.SearchTotalCap + 1, 3}, {"garnet", 0, 400, 3}}, "HOME", 1060, draw))
	want := func(step, path string) {
		t.Helper()
		answer := readWithCommonWords(t, database, true, searchkit.SearchParametersFieldsForTest{Viewer: seesHomeAlone, Text: "garnet cobalt"})
		if answer.path != path {
			t.Errorf("%s: the search took the way %q, want %q", step, answer.path, path)
		}
	}
	want("each row counts", pathOneWideRare)
	document, comment := countedItem(t, database, "document", "HOME", "cobalt"), countedItem(t, database, "comment", "HOME", "cobalt")
	apitest.SeedExec(t, database, "a document's deletion", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, document)
	want("a deleted document", pathOneWide)
	apitest.SeedExec(t, database, "the document's return", `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1`, document)
	want("the document is back", pathOneWideRare)
	apitest.SeedExec(t, database, "a comment's deletion", `delete from comments where id = $1`, comment)
	want("a deleted comment waits for the worker", pathOneWide)
	apitest.DrainSearchItems(t, t.Context(), database)
	want("the worker took the deletion", pathOneWide)
	seedKeywordRows(t, database, commentOf("cobalt"))
	want("another row stands for it", pathOneWideRare)
}

// TestAStatusCommentsHiddenWordsChooseNoWordsOfAScan has a status comment name a hidden issue whose
// key's words stand in one readable row fewer than the list holds. Only the comment's stored text holds
// them once more, so the search is read by every word for a reader who may not see the issue's project,
// and by its rarer words for a reader of every project.
func TestAStatusCommentsHiddenWordsChooseNoWordsOfAScan(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, serverOnLists(oneList))
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	rig.Issue(t, apitest.PrivateTestProject, "First child, with the number of the parent", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "comments of a common word", `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', case when n < $3::int then $2::text || ' ' else '' end || case when n <= $4::int then 'cobalt ' else '' end || 'note' from generate_series(1, $4::int + 50) n`,
		parent, hidden, core.SearchKeywordListRows, contracts.SearchTotalCap+100)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	spillSearchIndexes(t, rig.Database)
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
		path   string
	}{
		{"a reader who may not read every project", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}}, pathOneWide},
		{"a reader of every project", apitest.EveryProjectViewer, pathOneWideRare},
	} {
		fields := searchkit.SearchParametersFieldsForTest{Text: hidden + " cobalt", Project: apitest.BrokerTestProject, WideRows: 1, Viewer: reader.viewer}
		if answer := readWithCommonWords(t, rig.Database, true, fields); answer.path != reader.path {
			t.Errorf("%s: the search took the way %q, want %q", reader.name, answer.path, reader.path)
		}
	}
}

// TestLeavingWordsOutChangesNeitherWhichRowsMatchNorTheTotal draws searches of two to four words, each in
// a number of rows of its own on both sides of the total's cap, and holds both values of
// DISPATCH_SEARCH_COMMON_WORDS against the rows that the table itself says match: each total is theirs, each
// listed row is one of them, and the list is as long as they fill it. Where they are few enough to count,
// both values give one list. The same holds beside quotes that no row meets, and for quotes that some do;
// another project, which the reader may not see, holds the words in other numbers.
func TestLeavingWordsOutChangesNeitherWhichRowsMatchNorTheTotal(t *testing.T) {
	t.Parallel()
	database := rareWorld(t)
	draw := rand.New(rand.NewPCG(7, 309))
	words := []rareWord{{"cobalt", 0, 2600, 5}, {"agate", 700, 1900, 3}, {"borax", 900, 1901, 2}, {"garnet", 0, 330, 3}, {"quartz", 250, 950, 4}, {"beryl", 600, 901, 3}, {"topaz", 20, 420, 1}}
	seedKeywordRows(t, database, slices.Concat(rareRows(words, "HOME", 2700, draw),
		rareRows([]rareWord{{"cobalt", 0, 200, 5}, {"garnet", 0, 1100, 3}, {"beryl", 0, 1100, 3}}, "PRIV", 1100, draw)))
	matching := func(text string) map[string]bool {
		rows := map[string]bool{}
		// A row meets quotes by holding them and every other word. Where none does, and where the search has
		// no quotes, a row matches by any word.
		for _, query := range []string{`websearch_to_tsquery('english', $1)`, `replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery`} {
			if len(rows) > 0 || query[0] == 'w' && !strings.Contains(text, `"`) {
				continue
			}
			found, err := database.Pool.Query(t.Context(), `select kind || ' ' || id from search_items where project_key = 'HOME' and search @@ `+query, text)
			if err != nil {
				t.Fatal(err)
			}
			names, err := pgx.CollectRows(found, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				rows[name] = true
			}
		}
		return rows
	}
	left, counted := 0, 0
	for range 40 {
		var asked []string
		for _, at := range draw.Perm(len(words))[:2+draw.IntN(3)] {
			asked = append(asked, words[at].word)
		}
		plain := strings.Join(asked, " ")
		for _, text := range []string{plain, `"fluorite" ` + plain, `"garnet garnet" ` + plain} {
			rows, want := matching(text), contracts.SearchTotalCap+1
			if len(rows) < want {
				want = len(rows)
				if text == plain {
					counted++
				}
			}
			fields := searchkit.SearchParametersFieldsForTest{Viewer: seesHomeAlone, Text: text}
			whole, skipped := readWithCommonWords(t, database, false, fields), readWithCommonWords(t, database, true, fields)
			for name, answer := range map[string]pathAnswer{"read": whole, "skip": skipped} {
				if answer.matched != int64(want) || len(answer.list) != min(len(rows), core.SearchKeywordListRows) {
					t.Errorf("%s: with %s, by the way %q, the search tells %d rows and lists %d, and %d rows match", text, name, answer.path, answer.matched, len(answer.list), len(rows))
				}
				if at := slices.IndexFunc(answer.list, func(row string) bool { return !rows[row] }); at >= 0 {
					t.Errorf("%s: with %s, by the way %q, the row %s at place %d does not match", text, name, answer.path, answer.list[at], at+1)
				}
			}
			if skipped.path == pathOneWideRare {
				if text == plain {
					left++
				}
			} else {
				requireSameList(t, text, skipped.list, whole.list)
			}
		}
	}
	if left < 5 || counted < 3 {
		t.Errorf("of the searches without quotes %d leave a word out and %d have a total below the cap, want 5 and 3", left, counted)
	}
}

// TestASearchThatKeepsEachOfItsWordsIsReadAsWithoutTheSetting compares both values of
// DISPATCH_SEARCH_COMMON_WORDS for searches that leave no word out: of common words alone, of one word,
// with quotes, a minus or an OR that some row meets, of a kind, with a status, an author or a time, and of few
// rows. The controls are two searches that do leave one out; an or in small letters is a word.
func TestASearchThatKeepsEachOfItsWordsIsReadAsWithoutTheSetting(t *testing.T) {
	t.Parallel()
	database := rareWorld(t)
	draw := rand.New(rand.NewPCG(7, 307))
	seedKeywordRows(t, database, rareRows([]rareWord{{"cobalt", 0, 1300, 3}, {"agate", 0, 1290, 3}, {"garnet", 0, 400, 3}}, "HOME", 1400, draw))
	since := keywordRowsEpoch.Add(time.Hour)
	home := searchkit.SearchParametersFieldsForTest{Viewer: seesHomeAlone}
	with := func(text string, change func(*searchkit.SearchParametersFieldsForTest)) searchkit.SearchParametersFieldsForTest {
		fields := home
		fields.Text = text
		if change != nil {
			change(&fields)
		}
		return fields
	}
	for _, search := range []struct {
		name   string
		fields searchkit.SearchParametersFieldsForTest
		kinds  []string
	}{
		{"common words alone", with("cobalt agate", nil), nil},
		{"one common word", with("cobalt", nil), nil},
		{"one rarer word", with("garnet", nil), nil},
		{"quotes", with(`"agate garnet" cobalt`, nil), nil},
		{"a word and quotes", with(`garnet "cobalt"`, nil), nil},
		{"one quoted word that rows hold", with(`"garnet" cobalt`, nil), nil},
		{"a minus", with("garnet cobalt -fluorite", nil), nil},
		{"OR", with("garnet OR cobalt", nil), nil},
		{"a kind", with("garnet cobalt", nil), []string{"comment"}},
		{"a status", with("garnet cobalt", func(f *searchkit.SearchParametersFieldsForTest) { f.Status = "triage" }), nil},
		{"an author", with("garnet cobalt", func(f *searchkit.SearchParametersFieldsForTest) { f.Author = "alice" }), nil},
		{"a time", with("garnet cobalt", func(f *searchkit.SearchParametersFieldsForTest) { f.Since = &since }), nil},
		{"few rows", with("garnet cobalt", func(f *searchkit.SearchParametersFieldsForTest) { f.Project = "HOME" }), nil},
	} {
		whole, skipped := readWithCommonWords(t, database, false, search.fields, search.kinds...), readWithCommonWords(t, database, true, search.fields, search.kinds...)
		requireSameList(t, search.name, skipped.list, whole.list)
		if skipped.path != whole.path || skipped.matched != whole.matched || skipped.path == pathOneWideRare {
			t.Errorf("%s: with skip the search took the way %q and told %d rows, and with read %q and %d", search.name, skipped.path, skipped.matched, whole.path, whole.matched)
		}
	}
	for _, text := range []string{"garnet cobalt", "garnet or cobalt"} {
		if control := readWithCommonWords(t, database, true, with(text, nil)); control.path != pathOneWideRare {
			t.Errorf("the control %q took the way %q, want %q", text, control.path, pathOneWideRare)
		}
	}
}
