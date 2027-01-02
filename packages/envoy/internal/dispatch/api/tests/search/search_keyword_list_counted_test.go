//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	scanToTheTotal  = "first 1001"
	scanToTheList   = "first 350"
	scanOfTheTie    = "every row to the end of the 350th score"
	countedEqual    = 1500
	countedShortTie = searchkit.SearchKeywordListRows + 30
	countedFew      = 40
	countedHidden   = contracts.SearchTotalCap + 100
	countedRowWords = 24
)

var (
	scanOfFirstRows = regexp.MustCompile(`limit ([0-9]+)\) read\)`)
	timeLeft        = regexp.MustCompile(`statement_timeout[^;]*`)
	scanToAnEnd     = regexp.MustCompile(`where read\.better < ([0-9]+)\)`)
)

type countedAnswer struct {
	pathAnswer
	scans []string
}

func readCounted(t *testing.T, database *store.Store, recorder *storetest.StatementRecorder, parameters searchkit.SearchParameters) countedAnswer {
	t.Helper()
	mark := len(recorder.Statements())
	answer := countedAnswer{pathAnswer: readPathAnswer(t, database, parameters)}
	for _, statement := range recorder.Statements()[mark:] {
		if !readsKeywordList(statement) {
			continue
		}
		if first := scanOfFirstRows.FindStringSubmatch(statement); first != nil {
			answer.scans = append(answer.scans, "first "+first[1])
		} else if end := scanToAnEnd.FindStringSubmatch(statement); end != nil {
			answer.scans = append(answer.scans, "every row to the end of the "+end[1]+"th score")
		}
	}
	return answer
}

type countedWord struct {
	word         string
	rows, better int
}

func countedText(words []countedWord, at int) string {
	var text []string
	for _, word := range words {
		switch {
		case at < word.better:
			text = append(text, word.word, word.word, word.word)
		case at < word.rows:
			text = append(text, word.word)
		}
	}
	return strings.Join(text, " ")
}

func countedRows(words []countedWord, project string, rows int, draw *rand.Rand) []keywordRow {
	made := make([]keywordRow, rows)
	for at := range made {
		text := countedText(words, at)
		made[at] = keywordRow{kind: keywordListKinds[at%len(keywordListKinds)], project: project, at: keywordRowsEpoch.Add(time.Duration(draw.IntN(4000)) * time.Hour),
			text: text + " " + keywordFiller(countedRowWords-len(strings.Fields(text)), draw)}
	}
	return made
}

func bestOf(t *testing.T, database *store.Store, text string, gone []string, projects ...string) (best []string, matches int) {
	t.Helper()
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := searchkit.ReadSearchEngine(ctx, tx, text)
		if err != nil {
			t.Fatal(err)
		}
		all := slices.DeleteFunc(scoredItems(t, ctx, tx, engine, projects), func(item scoredItem) bool {
			return slices.Contains(gone, item.kind+" "+item.id)
		})
		best, matches = itemNames(bestItems(all, nil, false)), len(all)
	})
	return best, matches
}

func countedItem(t *testing.T, database *store.Store, kind, project, word string) (id string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select id from search_items where kind = $1 and project_key = $2 and search @@ $3::tsquery order by written_at, id limit 1`, kind, project, word).Scan(&id); err != nil {
		t.Fatalf("find a %s of %s with the word %s: %v", kind, project, word, err)
	}
	return id
}

// TestTheKeywordListReadsNoFurtherThanItsEndWhereAWordFillsTheTotal reads words that stand in as many
// readable rows as the total counts, in one row more, and in many rows of one score. A word in more
// rows than the total counts gives the total by itself, so the scan stops a little behind the list.
// Where the score of the list's last row goes on there, a further scan reads every row of that score.
//
// The total and the list are those of every readable row, scored one by one, in each step: beside
// hidden rows of every word, after a document is deleted, which the word counts never learn, while an
// edited or a deleted comment waits for the worker, while the worker's deletion waits for the totals,
// and while a project's words are counted anew. A
// readable row that may not count can make a scan read on to the total, and changes no answer.
func TestTheKeywordListReadsNoFurtherThanItsEndWhereAWordFillsTheTotal(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementRecorder{}
	options := serverOnLists(oneList)
	options.Tracer = recorder
	handler, database, _ := testserver.NewTestServer(t, options)
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	draw := rand.New(rand.NewPCG(7, 302))
	words := []countedWord{{"borax", contracts.SearchTotalCap, searchkit.SearchKeywordListRows}, {"garnet", contracts.SearchTotalCap + 1, searchkit.SearchKeywordListRows}, {"cobalt", countedEqual, 100}, {"quartz", contracts.SearchTotalCap + 1, countedShortTie}, {"agate", countedFew, 0}, {"basalt", countedEqual, 0}}
	seedKeywordRows(t, database, countedRows(words, "HOME", countedEqual, draw))
	home := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", WideRows: 1}
	several := home
	several.Project, several.Projects = "", []string{"HOME", "PRIV"}
	everyProject := searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}
	namesNone := searchkit.SearchParametersFieldsForTest{Viewer: model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"HOME"}}}
	type want struct{ borax, garnet, cobalt, quartz []string }
	toTotal, toList, toTie := []string{scanToTheTotal}, []string{scanToTheList}, []string{scanToTheList, scanOfTheTie}
	var gone []string
	check := func(step string, fields searchkit.SearchParametersFieldsForTest, projects []string, wants want) {
		t.Helper()
		for _, search := range []struct {
			text  string
			scans []string
		}{{"borax", wants.borax}, {"garnet", wants.garnet}, {"cobalt", wants.cobalt}, {"basalt", wants.cobalt}, {"quartz", wants.quartz}, {"borax agate", wants.borax}} {
			fields.Text = search.text
			name := fmt.Sprintf("%s: %s", step, fields.Text)
			answer := readCounted(t, database, recorder, keywordListSearch{fields: fields}.parameters(t, oneList))
			best, matches := bestOf(t, database, fields.Text, gone, projects...)
			requireSameList(t, name, answer.list, best)
			if answer.path != pathOneWide || answer.matched != int64(min(matches, contracts.SearchTotalCap+1)) || !slices.Equal(answer.scans, search.scans) {
				t.Errorf("%s: the search took the way %q, counted %d of %d rows and made the scans %q, want %q and %q",
					name, answer.path, answer.matched, matches, answer.scans, pathOneWide, search.scans)
			}
		}
	}
	own := want{toTotal, toList, toTie, toList}
	check("a reader of every project", everyProject, []string{"HOME"}, own)
	check("a reader of one project", home, []string{"HOME"}, own)
	seedKeywordRows(t, database, countedRows([]countedWord{{"borax", countedHidden, 0}, {"garnet", countedHidden, 0}, {"cobalt", countedHidden, countedHidden}, {"quartz", countedHidden, 0}}, "PRIV", countedHidden, draw))
	check("beside hidden rows", home, []string{"HOME"}, own)
	check("beside hidden rows, of two projects", several, []string{"HOME"}, own)
	check("beside hidden rows, of no named project", namesNone, []string{"HOME"}, own)
	everyWant := want{toList, toList, toTie, toList}
	check("a reader of the hidden rows too", everyProject, []string{"HOME", "PRIV"}, everyWant)
	const deleteDocument = `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)`
	const takeBack = `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1`
	hiddenDocument, document := countedItem(t, database, "document", "PRIV", "garnet"), countedItem(t, database, "document", "HOME", "garnet")
	hiddenComment, comment := countedItem(t, database, "comment", "PRIV", "garnet"), countedItem(t, database, "comment", "HOME", "garnet")
	apitest.SeedExec(t, database, "a hidden document's deletion", deleteDocument, hiddenDocument)
	apitest.SeedExec(t, database, "a hidden comment's deletion", `delete from comments where id = $1`, hiddenComment)
	oneFewer := want{toTotal, toTotal, toTie, toTotal}
	check("after hidden rows are deleted", home, []string{"HOME"}, own)
	check("after hidden rows are deleted, of no named project", namesNone, []string{"HOME"}, own)
	apitest.SeedExec(t, database, "a document's deletion", deleteDocument, document)
	gone = []string{"document " + document}
	check("after a document is deleted", home, []string{"HOME"}, oneFewer)
	apitest.DrainSearchItems(t, t.Context(), database)
	check("after a document is deleted and the queue is empty", home, []string{"HOME"}, oneFewer)
	apitest.SeedExec(t, database, "the document's return", takeBack, document)
	gone = nil
	check("after the document is back", home, []string{"HOME"}, own)
	apitest.SeedExec(t, database, "a comment's edit", `update comments set edited_at = now() where id = $1`, comment)
	check("while an edited comment waits for the worker", home, []string{"HOME"}, oneFewer)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	check("after the worker took the edit", home, []string{"HOME"}, own)
	apitest.SeedExec(t, database, "a comment's deletion", `delete from comments where id = $1`, comment)
	gone = []string{"comment " + comment}
	check("while a deleted comment waits for the worker", home, []string{"HOME"}, oneFewer)
	if taken, _, _, err := database.TryDrainSearchItemsQueue(t.Context(), versions.HeadForm); err != nil || taken != 1 {
		t.Fatalf("the worker took %d rows (%v), want the deleted comment", taken, err)
	}
	gone = nil
	check("after the worker took the deletion, before the totals have it", home, []string{"HOME"}, oneFewer)
	if err := database.ApplySearchWordChanges(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("after the totals have the deletion", home, []string{"HOME"}, oneFewer)
	apitest.SeedExec(t, database, "a count from the start", `
		with counted as (delete from search_word_counts where project_key = 'HOME')
		update search_word_projects set listed = true, items = 0, cursor_kind = '', cursor_id = '' where project_key = 'HOME'`)
	check("while the words of the project are counted anew", home, []string{"HOME"}, want{toTotal, toTotal, toTotal, toTotal})
}

// TestTheLiveMeanOrdersTheRowsOfTheShortScanAsThoseOfTheLongOne reads words that fill the total with
// the scan that stops behind the list and with the one that reads on to the total, by the index's mean
// length and by a live one that is a small part of it. Both scans give the same rows in the same order:
// among texts of many lengths, where the list's last row and the next differ by one word of filler, and
// where every row has one score. The live mean orders the rows anew and brings none in from behind them.
func TestTheLiveMeanOrdersTheRowsOfTheShortScanAsThoseOfTheLongOne(t *testing.T) {
	t.Parallel()
	const held, mean = contracts.SearchTotalCap + 50, 12
	recorder := &storetest.StatementRecorder{}
	options := serverOnLists(oneList)
	options.Tracer = recorder
	handler, database, _ := testserver.NewTestServer(t, options)
	apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
	draw := rand.New(rand.NewPCG(7302, 8))
	var rows []keywordRow
	add := func(at int, text string) {
		rows = append(rows, keywordRow{kind: keywordListKinds[at%len(keywordListKinds)], project: "HOME", text: text, at: keywordRowsEpoch.Add(time.Duration(draw.IntN(4000)) * time.Hour)})
	}
	for at := range held {
		filler := countedRowWords
		if at >= searchkit.SearchKeywordListRows {
			filler++
		}
		add(at, keywordText(1+draw.IntN(6), draw.IntN(3), 3+draw.IntN(300), draw))
		add(at, "cobalt cobalt "+keywordFiller(filler, draw))
		add(at, "quartz "+keywordFiller(countedRowWords, draw))
	}
	seedKeywordRows(t, database, rows)
	apitest.SeedExec(t, database, "a mean length", `insert into search_item_lengths (kind, items, words, counted_at) values ('comment', 1, $1, now())`, float64(mean))
	toTotal := &searchkit.SearchKeywordListDepthsForTest{Rows: searchkit.SearchKeywordListRows, Scan: contracts.SearchTotalCap + 1, KindRows: contracts.SearchKindDepth, KindScan: contracts.SearchKindDepth}
	for _, reader := range []struct {
		name   string
		fields searchkit.SearchParametersFieldsForTest
	}{
		{"a reader of one project", searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", WideRows: 1}},
		{"a reader of every project", searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}},
	} {
		for _, text := range []string{"aurora", "aurora tidewater", "cobalt", "quartz", "aurora cobalt quartz"} {
			byMean := map[bool][]string{}
			for _, live := range []bool{false, true} {
				name := fmt.Sprintf("%s, %q, live mean %t", reader.name, text, live)
				read := func(depths *searchkit.SearchKeywordListDepthsForTest, first string) countedAnswer {
					t.Helper()
					fields := reader.fields
					fields.Text, fields.ListDepths = text, depths
					parameters := keywordListSearch{fields: fields}.parameters(t, oneList)
					*searchkit.SearchParametersLiveMeanForTest(&parameters) = live
					answer := readCounted(t, database, recorder, parameters)
					if answer.path != pathOneWide || len(answer.scans) == 0 || answer.scans[0] != first {
						t.Errorf("%s: the search took the way %q and made the scans %q, want %q and first %q", name, answer.path, answer.scans, pathOneWide, first)
					}
					return answer
				}
				long, short := read(toTotal, scanToTheTotal), read(nil, scanToTheList)
				requireSameList(t, name, short.list, long.list)
				if len(short.list) != searchkit.SearchKeywordListRows || short.matched != long.matched {
					t.Errorf("%s: the short scan gives %d rows of %d and the long one tells %d, want %d rows and one total", name, len(short.list), short.matched, long.matched, searchkit.SearchKeywordListRows)
				}
				byMean[live] = short.list
			}
			if text == "aurora" && slices.Equal(byMean[true], byMean[false]) {
				t.Errorf("%s, %q: the live mean leaves the order as it was", reader.name, text)
			}
			slices.Sort(byMean[true])
			slices.Sort(byMean[false])
			requireSameList(t, fmt.Sprintf("%s, %q, the rows by name", reader.name, text), byMean[true], byMean[false])
		}
	}
}

// TestHiddenRowsDoNotChooseHowFarTheKeywordListIsScanned gives a word five rows more than the total
// counts, so that five rows that may not count make its scan read on and four do not. Four and then
// five rows of a project wait for the worker, are deleted documents, or are status comments. A reader
// who may not read the project sends the very same statements each time, and gets the same answer. Two
// controls read the project too, and the fifth row changes how far their scans go. No number of status
// comments without the word does, because such a comment takes nothing from the word's count.
func TestHiddenRowsDoNotChooseHowFarTheKeywordListIsScanned(t *testing.T) {
	t.Parallel()
	const more = 5
	recorder := &storetest.StatementRecorder{}
	options := serverOnLists(oneList)
	options.Tracer = recorder
	handler, database, _ := testserver.NewTestServer(t, options)
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	draw := rand.New(rand.NewPCG(7, 303))
	rows := countedRows([]countedWord{{"garnet", contracts.SearchTotalCap + more, searchkit.SearchKeywordListRows}}, "HOME", contracts.SearchTotalCap+more, draw)
	seedKeywordRows(t, database, append(rows, countedRows(nil, "PRIV", 10*more, draw)...))
	search := func(viewer model.Viewer) (countedAnswer, []string) {
		t.Helper()
		mark := len(recorder.Statements())
		answer := readCounted(t, database, recorder, keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: viewer, Text: "garnet"}}.parameters(t, oneList))
		sent := slices.Clone(recorder.Statements()[mark:])
		for at := range sent {
			sent[at] = timeLeft.ReplaceAllString(sent[at], "")
		}
		return answer, sent
	}
	ofHome := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"HOME"}}
	ofBoth := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"HOME", "PRIV"}}
	first, statements := search(ofHome)
	if want := []string{scanToTheList}; !slices.Equal(first.scans, want) || len(statements) == 0 {
		t.Fatalf("before any hidden row the search made the scans %q in %d statements, want %q", first.scans, len(statements), want)
	}
	for _, sort := range []struct{ name, add, take string }{
		{"rows that wait for the worker", `insert into search_items_queue (kind, item_id) select kind, id from search_items where kind = 'comment' and project_key = 'PRIV' order by id offset $1 limit $2`,
			`delete from search_items_queue`},
		{"deleted documents", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			select id::uuid, now(), '{"kind":"user","id":"alice"}', 1 from search_items where kind = 'document' and project_key = 'PRIV' order by id offset $1 limit $2`,
			`delete from artifact_deletions`},
		{"status comments", `insert into comments (issue_key, author, body)
			select 'PRIV-1', '{"kind":"system","id":"` + contracts.DispatchStatusCommentActor + `"}', 'moved, change ' || $1::int || ' of ' || n from generate_series(1, $2::int) n`,
			`delete from comments where author ->> 'kind' = 'system'`},
	} {
		for _, count := range []int{more - 1, more} {
			start, wanted := 0, scanToTheList
			if count == more {
				start, wanted = more-1, scanToTheTotal
			}
			apitest.SeedExec(t, database, sort.name, sort.add, start, count-start)
			if sort.name == "status comments" {
				apitest.DrainSearchItems(t, t.Context(), database)
			}
			answer, sent := search(ofHome)
			if !slices.Equal(sent, statements) {
				t.Errorf("%d hidden %s: the search made the scans %q in other statements than before, which made %q", count, sort.name, answer.scans, first.scans)
			}
			requireSameList(t, fmt.Sprintf("%d hidden %s", count, sort.name), answer.list, first.list)
			if answer.matched != first.matched {
				t.Errorf("%d hidden %s: the search told %d rows, want %d", count, sort.name, answer.matched, first.matched)
			}
			if sort.name == "status comments" {
				wanted = scanToTheList
			}
			if control, _ := search(ofBoth); !slices.Equal(control.scans, []string{wanted}) {
				t.Errorf("%d %s, for a reader of their project too: the search made the scans %q, want %q", count, sort.name, control.scans, wanted)
			}
			if control, _ := search(apitest.EveryProjectViewer); !slices.Equal(control.scans, []string{wanted}) {
				t.Errorf("%d %s, for a reader from whom nothing is hidden: the search made the scans %q, want %q", count, sort.name, control.scans, wanted)
			}
		}
		apitest.SeedExec(t, database, "without the "+sort.name, sort.take)
		apitest.DrainSearchItems(t, t.Context(), database)
	}
}

func requireStatusCommentIsTheOneRowMore(t *testing.T, database *store.Store, key string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select asked.word, count(*) filter (where c.author ->> 'kind' = 'user'), count(*) filter (where c.author ->> 'kind' = 'system'), count(*)
		  from unnest(tsvector_to_array(to_tsvector('english', $1))) asked(word)
		  join search_items s on s.project_key = $2 and s.search @@ array_to_tsvector(array[asked.word])::text::tsquery
		  left join comments c on s.kind = 'comment' and c.id::text = s.id
		 group by asked.word`, key, apitest.BrokerTestProject)
	if err != nil {
		t.Fatal(err)
	}
	type held struct {
		Word                  string
		People, Status, Every int
	}
	words, err := pgx.CollectRows(rows, pgx.RowToStructByPos[held])
	if err != nil {
		t.Fatal(err)
	}
	if len(words) == 0 {
		t.Fatalf("no row of %s holds a word of %s", apitest.BrokerTestProject, key)
	}
	for _, word := range words {
		if word.People != contracts.SearchTotalCap || word.Status != 1 || word.Every != contracts.SearchTotalCap+1 {
			t.Fatalf("the word %q of %s stands in %d comments of people, %d status comments and %d rows, want %d, 1 and no other row", word.Word, key, word.People, word.Status, word.Every, contracts.SearchTotalCap)
		}
	}
}

// TestAStatusCommentCountsForAWordOnlyByItsReadersText gives a reader who may not read every project
// as many comments with the key of a hidden issue as the total counts, and a generated status comment
// whose stored text names that issue and whose reader's text does not. The reader's search reads as far
// as the total needs, and that of a reader of every project stops behind the list.
func TestAStatusCommentCountsForAWordOnlyByItsReadersText(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementRecorder{}
	options := serverOnLists(oneList)
	options.Tracer = recorder
	rig := testserver.NewPrivateProjectRig(t, options)
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	rig.Issue(t, apitest.PrivateTestProject, "First child, with the number of the parent", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "comments that name the hidden issue", `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', repeat($2::text || ' ', case when n <= $3::int then 3 else 1 end) || 'note' from generate_series(1, $4::int) n`,
		parent, hidden, searchkit.SearchKeywordListRows, contracts.SearchTotalCap)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	spillSearchIndexes(t, rig.Database)
	requireStatusCommentIsTheOneRowMore(t, rig.Database, hidden)
	for _, reader := range []struct {
		name    string
		viewer  model.Viewer
		matched int64
		scan    string
	}{
		{"a reader who may not read every project", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}}, contracts.SearchTotalCap, scanToTheTotal},
		{"a reader of every project", apitest.EveryProjectViewer, contracts.SearchTotalCap + 1, scanToTheList},
	} {
		fields := searchkit.SearchParametersFieldsForTest{Text: hidden, Project: apitest.BrokerTestProject, WideRows: 1, Viewer: reader.viewer}
		answer := readCounted(t, rig.Database, recorder, keywordListSearch{fields: fields}.parameters(t, oneList))
		if answer.path != pathOneWide || answer.matched != reader.matched || len(answer.scans) == 0 || answer.scans[0] != reader.scan {
			t.Errorf("%s: the search took the way %q, counted %d rows and made the scans %q, want %q, %d and first %q",
				reader.name, answer.path, answer.matched, answer.scans, pathOneWide, reader.matched, reader.scan)
		}
	}
}
