//go:build testhooks

package search_test

import (
	"context"
	"math/rand/v2"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var firstLookOfAScan = regexp.MustCompile(`^set local pg_textsearch\.default_limit = ([0-9]+)$`)

type batchedAnswer struct {
	pathAnswer
	scans, batches []string
	passes         int
}

func readBatched(t *testing.T, database *store.Store, recorder *storetest.StatementRecorder, fields core.SearchParametersFieldsForTest, text string, counted bool) (answer batchedAnswer) {
	t.Helper()
	fields.Text, fields.CountedBatch = text, counted
	parameters := keywordListSearch{fields: fields}.parameters(t, oneList)
	mark := len(recorder.Statements())
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		passes := func(sql string) (made int) {
			t.Helper()
			if err := tx.QueryRow(ctx, sql).Scan(&made); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
			return made
		}
		passes(`select bm25_debug_scoring_passes(true)`)
		read := readKeywordList(t, ctx, tx, parameters)
		answer.passes = passes(`select bm25_debug_scoring_passes()`)
		read, err := core.CountBM25ForTest(ctx, tx, parameters, read)
		if err != nil {
			t.Fatal(err)
		}
		answer.pathAnswer = pathAnswer{path: core.SearchBM25ReadPathForTest(&read), list: bm25BodyList(read), matched: **core.SearchBM25ReadMatchedForTest(&read)}
	})
	for _, statement := range recorder.Statements()[mark:] {
		if look := firstLookOfAScan.FindStringSubmatch(statement); look != nil {
			answer.batches = append(answer.batches, look[1])
		}
		if first := scanOfFirstRows.FindStringSubmatch(statement); readsKeywordList(statement) && first != nil {
			answer.scans = append(answer.scans, "first "+first[1])
		} else if readsKeywordList(statement) {
			answer.scans = append(answer.scans, "on")
		}
	}
	return answer
}

// TestACountedBatchChangesNoRowOfTheKeywordList reads each search with the number of rows that
// pg_textsearch guesses and with the one that the word counts give, and holds both lists and totals to
// every readable row scored one by one. The list ends among rows of one score, before and behind the
// 350th. The best rows of one search stand in another readable project, so its batch must come from the
// counts of its words: one from the projects' sizes needs a second look at the index. A small project
// reads the index of each kind, each with the batch that holds the rows of one kind. Where more than
// 100 titles hold every word of a search, it also looks at the two indexes of titles. In one search of
// the small project the rows of AWAY hold a commoner word three times and stand before those of the
// rarest word, so the batch is too small: it looks at each index once more, and its list is the same.
//
// Then a project that the reader may not read gains more and better rows than the batch holds. The
// reader's search sends the same statements, looks at the index again, and answers the same.
func TestACountedBatchChangesNoRowOfTheKeywordList(t *testing.T) {
	t.Parallel()
	const homeRows, awayRows, hiddenRows = contracts.SearchTotalCap + 10, 2000, 3000
	recorder := &storetest.StatementRecorder{}
	options := serverOnLists(oneList)
	options.Tracer = recorder
	handler, database, _ := testserver.NewTestServer(t, options)
	for _, project := range []string{"HOME", "AWAY", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	draw := rand.New(rand.NewPCG(13, 77))
	seedKeywordRows(t, database, append(
		countedRows([]countedWord{{"garnet", homeRows, 0}, {"ruby", 100, 0}, {"quartz", homeRows, countedShortTie}, {"cobalt", homeRows, 100}}, "HOME", homeRows, draw),
		countedRows([]countedWord{{"ruby", 1200, 1200}, {"garnet", 600, 0}}, "AWAY", awayRows, draw)...))
	searches := []string{"garnet", "quartz", "cobalt", "ruby garnet", "ruby cobalt quartz", "borealis garnet"}
	titleIndexes := map[string]int{"garnet": 2, "quartz": 2, "cobalt": 2, "ruby garnet": 2}
	looksAgain := map[string]int{"one small project: ruby cobalt quartz": 1}
	home := core.SearchParametersFieldsForTest{Viewer: readerOf("HOME", "AWAY"), Project: "HOME", WideRows: 1}
	both, small := home, home
	both.Project, both.Projects, small.WideRows = "", []string{"HOME", "AWAY"}, 0
	readers := []struct {
		name     string
		fields   core.SearchParametersFieldsForTest
		projects []string
		path     string
		indexes  int
	}{
		{"one project", home, []string{"HOME"}, pathOneWide, 1},
		{"one small project", small, []string{"HOME"}, pathOneNarrow, len(keywordListKinds)},
		{"two projects", both, []string{"HOME", "AWAY"}, pathOneWide, 1},
		{"every project", core.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer}, []string{"HOME", "AWAY", "PRIV"}, pathOneWide, 1},
	}
	compare := func(step string) map[string]batchedAnswer {
		t.Helper()
		answers := map[string]batchedAnswer{}
		for _, reader := range readers {
			for _, text := range searches {
				name := step + ", " + reader.name + ": " + text
				guessed, counted := readBatched(t, database, recorder, reader.fields, text, false), readBatched(t, database, recorder, reader.fields, text, true)
				best, matches := bestOf(t, database, text, reader.path == pathOneNarrow, nil, reader.projects...)
				requireSameList(t, name+", as pg_textsearch guesses", guessed.list, best)
				requireSameList(t, name+", by the counts", counted.list, best)
				if want := int64(min(matches, contracts.SearchTotalCap+1)); guessed.matched != want || counted.matched != want || guessed.path != reader.path || counted.path != reader.path {
					t.Errorf("%s: the two searches took the ways %q and %q and counted %d and %d rows, want %q and %d", name, guessed.path, counted.path, guessed.matched, counted.matched, reader.path, want)
				}
				if len(guessed.batches) != 0 || len(counted.batches) != len(counted.scans) || !slices.Equal(guessed.scans, counted.scans) || reader.path == pathOneWide && counted.scans[0] != scanToTheList {
					t.Errorf("%s: pg_textsearch's guess made the scans %q with the batches %q, the counts %q with %q, want the same scans, a wide one first %q, and a batch for each of the counts' alone",
						name, guessed.scans, guessed.batches, counted.scans, counted.batches, scanToTheList)
				}
				answers[reader.name+": "+text] = counted
			}
		}
		return answers
	}
	before := compare("without hidden rows")
	for _, reader := range readers {
		for _, text := range searches {
			name := reader.name + ": " + text
			answer, once := before[name], reader.indexes+titleIndexes[text]
			if want := once * (len(answer.scans) + looksAgain[name]); answer.passes != want {
				t.Errorf("%s: %d looks at the indexes in the scans %q with the batches %q, want %d: %d for each scan and %d more", name, answer.passes, answer.scans, answer.batches, want, once, once*looksAgain[name])
			}
		}
	}
	seedKeywordRows(t, database, countedRows([]countedWord{{"ruby", hiddenRows, hiddenRows}, {"garnet", hiddenRows, hiddenRows}}, "PRIV", hiddenRows, draw))
	after, again := compare("beside hidden rows"), 0
	for _, reader := range readers[:3] {
		for _, text := range searches {
			name := reader.name + ": " + text
			requireSameList(t, name+", before and after the hidden rows", after[name].list, before[name].list)
			if !slices.Equal(after[name].batches, before[name].batches) || !slices.Equal(after[name].scans, before[name].scans) {
				t.Errorf("%s: beside hidden rows the search made the scans %q with the batches %q, want %q with %q as before", name, after[name].scans, after[name].batches, before[name].scans, before[name].batches)
			}
			if after[name].passes > before[name].passes {
				again++
			}
		}
	}
	if again == 0 {
		t.Error("no search looked at the index again beside the hidden rows, so this shows nothing of a batch that is too small")
	}
	apitest.SeedExec(t, database, "comments that only the memory of the index holds", `
		insert into comments (issue_key, author, body, created_at) select 'HOME-1', '{"kind":"user","id":"alice"}', 'ruby garnet quartz cobalt fresh ' || n, now() from generate_series(1, 30) n`)
	apitest.DrainSearchItems(t, t.Context(), database)
	compare("with rows in the memory of the index")
}
