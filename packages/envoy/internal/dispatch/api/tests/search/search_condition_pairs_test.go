//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const pairsOfARow = "search_word_pairs(s.search)"

// TestThePairsOfAConditionAreOnesThatItsRowsMustHold reads conditions as PostgreSQL writes them. Each
// pair stands here in brackets and each side of an OR without pairs in braces, and a word that starts
// with "r" is not common. Pairs are asked for only where they hold every word of the condition, or of
// one side of an OR. None comes from under "!", from a gap or from a prefix.
func TestThePairsOfAConditionAreOnesThatItsRowsMustHold(t *testing.T) {
	t.Parallel()
	for condition, want := range map[string]string{
		`'a' <-> 'b'`:                           `[a b]`,
		`'a' <-> 'b' <-> 'c'`:                   `[a b] and [b c]`,
		`'a' <-> 'b' <-> 'rare'`:                ``,
		`'a' <-> 'rare'`:                        ``,
		`'a' <2> 'b'`:                           ``,
		`'a' <-> 'b' <2> 'c'`:                   ``,
		`'a' <-> 'b' <2> 'c' <-> 'd'`:           `[a b] and [c d]`,
		`'a' <-> 'b' & 'c'`:                     ``,
		`'a' <-> 'b' & 'c' <-> 'd'`:             `[a b] and [c d]`,
		`'a' <-> 'b' | 'c' <-> 'd'`:             `([a b] or [c d])`,
		`'a' <-> 'b' | 'c' <2> 'd'`:             `([a b] or {'c' & 'd'})`,
		`'a' <-> 'b' & 'e' | 'c' <-> 'd'`:       `({'a' & 'b' & 'e'} or [c d])`,
		`'a' | 'b' <-> 'rare'`:                  ``,
		`( 'a' <-> 'b' | 'c' ) & 'd' <-> 'e'`:   `([a b] or {'c'}) and [d e]`,
		`( 'a' <-> 'b' | 'c' ) <-> 'd' <-> 'e'`: `[d e] and ([a b] or {'c'})`,
		`( 'a' <-> 'b' | 'c' ) <-> 'd'`:         ``,
		`'a' <-> 'b' & !'c'`:                    ``,
		`'a' <-> 'b' & !( 'c' <-> 'd' )`:        ``,
		`'a' <-> 'b' | 'e' & !( 'c' <-> 'd' )`:  ``,
		`!( 'c' <-> 'd' | 'e' <-> 'f' )`:        ``,
		`!'a' <-> 'b' <-> 'c'`:                  ``,
		`'a':* <-> 'b' <-> 'c'`:                 ``,
		`'it''s' <-> 'b'`:                       `[it''s b]`,
		`'a' <-> ' | !'`:                        `[a  | !]`,
	} {
		test, whole := searchkit.SearchPairsTestForTest(condition, func(first, second string) string {
			first, second = first[1:len(first)-1], second[1:len(second)-1]
			if strings.HasPrefix(first, "r") || strings.HasPrefix(second, "r") {
				return ""
			}
			return "[" + first + " " + second + "]"
		}, func(condition string) string { return "{" + condition + "}" })
		if test != want || !whole {
			t.Errorf("%s: the test is %q, read to its end: %t; want %q", condition, test, whole, want)
		}
	}
}

// pairsWorld holds rows of generated texts, and rows whose phrase stands around the last place that
// PostgreSQL counts, 16383.
func pairsWorld(t *testing.T, draw *rand.Rand) *pairsRows {
	t.Helper()
	rows := &pairsRows{words: strings.Fields("pull request test file run error code exit state the of a zebra quux docs/testing.md ABC-7302 3.5 long-term foo_bar it's user@example.com https://example.com/guide 10 köln server")}
	for range 1200 {
		rows.add(rows.text(3+draw.IntN(40), draw))
	}
	for before := 16378; before <= 16385; before++ {
		for _, end := range []string{"pull request", "pull zebra request", "zebra quux pull request error"} {
			rows.add(strings.Repeat("zebra quux ", before/2) + strings.Repeat("zebra ", before%2) + end)
		}
	}
	return rows
}

type pairsRows struct{ words, projects, texts []string }

func (r *pairsRows) add(text string) {
	r.projects, r.texts = append(r.projects, []string{"HOME", "SIDE"}[len(r.texts)%2]), append(r.texts, text)
}

func (r *pairsRows) text(words int, draw *rand.Rand) string {
	text := make([]string, words)
	for at := range text {
		text[at] = r.words[draw.IntN(len(r.words))]
	}
	return strings.Join(text, " ")
}

const insertPairsRows = `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
	select 'comment', 'row' || s.n, s.project, now(), 'comment', 'row' || s.n, 'pairs', to_tsvector('english', s.text)
	  from unnest($1::text[], $2::text[]) with ordinality s(project, text, n)`

// metRows is the rows that a statement of the lookup's first step finds.
func metRows(t testing.TB, ctx context.Context, tx pgx.Tx, statement string, arguments []any) []string {
	t.Helper()
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%v\n%s", err, statement)
	}
	slices.Sort(found)
	return found
}

// TestAConditionFindsTheSameRowsWithAndWithoutTheIndexOfWordPairs asks generated conditions of
// generated rows: phrases of two to five words, with further words, excluded words and phrases, and
// OR. The statement with the pairs finds the rows of today's statement and of the condition alone. A
// condition with a word outside the pairs, or with an exclusion, sends today's statement.
//
// Negative control: without the number of the last place it misses rows.
func TestAConditionFindsTheSameRowsWithAndWithoutTheIndexOfWordPairs(t *testing.T) {
	t.Parallel()
	database, draw := storetest.Open(t), rand.New(rand.NewPCG(7302, 9502))
	world := pairsWorld(t, draw)
	apitest.SeedExec(t, database, "rows of generated texts", insertPairsRows, world.projects, world.texts)
	apitest.SeedExec(t, database, "their statistics", "analyze search_items")
	word := func() string { return world.words[draw.IntN(9)] }
	phrase := func() string { return `"` + world.text(2+draw.IntN(4), draw) + `"` }
	two := func() string { return `"` + word() + " " + word() + `"` }
	common := func() string { return `"` + word() + " " + word() + " " + word() + `"` }
	forms := map[string]func() string{
		"two words":                 two,
		"a phrase":                  common,
		"two phrases":               func() string { return two() + " " + two() },
		"any phrase":                phrase,
		"a phrase and a word":       func() string { return common() + " " + word() },
		"a phrase without a word":   func() string { return common() + " -" + word() },
		"a phrase without a phrase": func() string { return common() + " -" + two() },
		"a phrase or a word":        func() string { return common() + " OR zebra" },
		"a phrase or any phrase":    func() string { return common() + " OR " + phrase() },
		"two words or a phrase":     func() string { return word() + " " + word() + " OR " + two() },
		"a phrase or an exclusion":  func() string { return common() + " OR " + word() + " -" + two() },
	}
	unasked := map[string]bool{"a phrase and a word": true, "a phrase without a word": true, "a phrase without a phrase": true, "a phrase or an exclusion": true}
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		for _, setting := range []string{"set local enable_seqscan = off", "set local max_parallel_workers_per_gather = 0"} {
			if _, err := tx.Exec(ctx, setting); err != nil {
				t.Fatal(err)
			}
		}
		read := func(tb testing.TB, text, project string, change func([]any)) (asked bool, rows int) {
			tb.Helper()
			engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, text)
			if err != nil {
				tb.Fatal(err)
			}
			parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME", "SIDE"), Text: text, Project: project}}.parameters(t, oneList)
			_, today, arguments := searchkit.SearchConditionMetForTest(parameters, engine, len(world.texts))
			_, statement, withPairs, err := searchkit.SearchConditionMetWithPairsForTest(ctx, tx, parameters, engine, len(world.texts))
			if err != nil {
				tb.Fatal(err)
			}
			if !strings.Contains(statement, pairsOfARow) {
				if statement != today {
					tb.Errorf("%s: no pair is asked for, and the statement is not today's:\n%s", text, statement)
				}
				return false, 0
			}
			if change != nil {
				change(withPairs)
			}
			want := metRows(tb, ctx, tx, today, arguments)
			if alone := metRows(tb, ctx, tx, `select ctid::text from search_items where search @@ $1::tsquery and ($2 = '' or project_key = $2)`, []any{arguments[2], project}); !slices.Equal(want, alone) {
				tb.Errorf("%s: today's statement finds %d rows and the condition alone %d", text, len(want), len(alone))
			}
			if found := metRows(tb, ctx, tx, statement, withPairs); !slices.Equal(found, want) {
				tb.Errorf("%s in %q: %d rows with the pairs, want %d", text, project, len(found), len(want))
			}
			return true, len(want)
		}
		for _, name := range slices.Sorted(maps.Keys(forms)) {
			asked, rows := 0, 0
			for at := range 60 {
				if pairs, found := read(t, forms[name](), []string{"", "HOME"}[at%2], nil); pairs {
					asked, rows = asked+1, rows+found
				}
			}
			if unasked[name] != (asked == 0) || !unasked[name] && (asked < 5 || rows == 0) {
				t.Errorf("%s: %d of 60 conditions asked for pairs and found %d rows, want none to ask: %t, or at least 5 and some rows", name, asked, rows, unasked[name])
			}
		}
		var shared int
		if err := tx.QueryRow(ctx, `select count(*) from (select from search_items s, unnest(s.search) w, unnest(w.positions) place
			where place < 16383 group by s.kind, s.id, place having count(*) > 1) places`).Scan(&shared); err != nil || shared != 0 {
			t.Errorf("%d places hold more than one word (%v), and search_word_pairs takes one word at each", shared, err)
		}
		if pairs, rows := read(t, `"pull request"`, "", nil); !pairs || rows < 20 {
			t.Fatalf("the phrase around the last place asks for pairs: %t, and finds %d rows", pairs, rows)
		}
		explaintest.RequireControlFails(t, "a phrase at the last place", "without the number of the last place", "its rows from all rows", nil, func(tb testing.TB) {
			read(tb, `"pull request"`, "", func(arguments []any) {
				last := len(arguments) - 1
				arguments[last] = arguments[last].([]int32)[:1]
			})
		})
	})
}

// TestAPhraseOpensOnlyTheRowsWithItsPairs asks for a phrase whose words stand apart in many rows. The
// lookup reads the rows with the pair in the search's project alone. Where the index is not valid or is gone, the search sends today's statement at once and
// finds the same rows.
//
// Negative control: today's statement reads each row with both words.
func TestAPhraseOpensOnlyTheRowsWithItsPairs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var world pairsRows
	for at := range 400 {
		world.add([]string{"pull the next request", "request a pull"}[at/2%2])
	}
	for range 3 {
		world.add("this pull request waits")
		world.add("one pull request and another pull request")
	}
	apitest.SeedExec(t, database, "rows with the words apart", insertPairsRows, world.projects, world.texts)
	apitest.SeedExec(t, database, "their statistics", "analyze search_items")
	const text = `"pull request"`
	parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Text: text, Project: "HOME"}}.parameters(t, oneList)
	for name, gone := range map[string]string{
		"not valid": `update pg_index set indisvalid = false where indexrelid = 'search_items_word_pairs'::regclass`,
		"dropped":   `drop index search_items_word_pairs`,
	} {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, text)
			if err != nil {
				t.Fatal(err)
			}
			settings, today, arguments := searchkit.SearchConditionMetForTest(parameters, engine, 100)
			settings = append(slices.Clip(settings), "set local enable_seqscan = off", "set local max_parallel_workers_per_gather = 0")
			read := func(statement string, arguments []any) (rows float64, indexes []string) {
				t.Helper()
				plan := explaintest.AnalyzedPlanUnder(t, ctx, tx, statement, settings, arguments...)
				for _, scan := range explaintest.ScanReads(t, plan) {
					if scan.Node.Type != "Bitmap Index Scan" {
						rows += scan.RowsRead
					}
				}
				for _, node := range explaintest.Nodes(t, plan) {
					if node.Index != "" {
						indexes = append(indexes, node.Index)
					}
				}
				return rows, indexes
			}
			_, statement, withPairs, err := searchkit.SearchConditionMetWithPairsForTest(ctx, tx, parameters, engine, 100)
			if err != nil {
				t.Fatal(err)
			}
			if rows, indexes := read(statement, withPairs); rows != 3 || !slices.Equal(indexes, []string{"search_items_word_pairs"}) {
				t.Errorf("the lookup reads %v rows by %v, want the 3 of HOME with the pair by search_items_word_pairs alone:\n%s", rows, indexes, statement)
			}
			if rows, _ := read(today, arguments); rows != 203 {
				t.Errorf("today's statement reads %v rows, want all 203 of HOME with both words", rows)
			}
			want := metRows(t, ctx, tx, statement, withPairs)
			if _, err := tx.Exec(ctx, gone); err != nil {
				t.Fatal(err)
			}
			_, statement, withPairs, err = searchkit.SearchConditionMetWithPairsForTest(ctx, tx, parameters, engine, 100)
			if err != nil {
				t.Fatal(err)
			}
			if statement != today || fmt.Sprint(withPairs) != fmt.Sprint(arguments) {
				t.Errorf("with the index %s the search sends, want today's statement:\n%s", name, statement)
			}
			if found := metRows(t, ctx, tx, statement, withPairs); len(want) != 3 || !slices.Equal(found, want) {
				t.Errorf("with the index %s the search finds %v, want %v", name, found, want)
			}
		})
	}
}

// TestTheLookupComputesNoPairsOfARow asks for a phrase of common words, alone and beside a phrase
// whose words are not common. PostgreSQL finds the rows by the numbers in the index, and computes
// those of no row again: for a long document that takes longer than reading its words.
//
// Negative control: with the order of the words in the second side it computes them for each row.
func TestTheLookupComputesNoPairsOfARow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var world pairsRows
	for at := range 400 {
		world.add([]string{"pull the next request", "zebra quux", "quux of a zebra", "this pull request waits"}[at/2%4])
	}
	apitest.SeedExec(t, database, "rows with two phrases", insertPairsRows, world.projects, world.texts)
	apitest.SeedExec(t, database, "their statistics", "analyze search_items")
	for text, rows := range map[string]int{`"pull request"`: 50, `"pull request" OR "zebra quux"`: 100} {
		parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Text: text, Project: "HOME"}}.parameters(t, oneList)
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, text)
			if err != nil {
				t.Fatal(err)
			}
			settings, statement, arguments, err := searchkit.SearchConditionMetWithPairsForTest(ctx, tx, parameters, engine, len(world.texts))
			if err != nil {
				t.Fatal(err)
			}
			for _, setting := range append(slices.Clip(settings), "set local enable_seqscan = off", "set local max_parallel_workers_per_gather = 0", "set local track_functions = 'all'") {
				if _, err := tx.Exec(ctx, setting); err != nil {
					t.Fatal(err)
				}
			}
			read := func(tb testing.TB) {
				tb.Helper()
				calls := func() (calls int64) {
					if err := tx.QueryRow(ctx, `select coalesce(pg_stat_get_xact_function_calls('search_word_pairs(tsvector)'::regprocedure), 0)`).Scan(&calls); err != nil {
						tb.Fatal(err)
					}
					return calls
				}
				before := calls()
				if found := metRows(tb, ctx, tx, statement, arguments); len(found) != rows {
					tb.Errorf("%s finds %d rows, want %d", text, len(found), rows)
				}
				if computed := calls() - before; computed != 0 {
					tb.Errorf("%s: the lookup computes the pairs of %d rows, want none", text, computed)
				}
			}
			read(t)
			if last := len(arguments) - 1; rows == 100 {
				explaintest.RequireControlFails(t, text, "with the order of the words that are not common", "pairs that the index holds from pairs that are computed", nil, func(tb testing.TB) {
					arguments[last] = strings.ReplaceAll(arguments[last].(string), "&", "<->")
					read(tb)
				})
			}
		})
	}
}

// TestASearchAnswersTheSameWithAndWithoutTheIndexOfWordPairs asks the whole keyword read, before and
// after the index of the word pairs is dropped. The first one asks for the pairs, the second does
// not, and the rows, their order and the total are the same.
func TestASearchAnswersTheSameWithAndWithoutTheIndexOfWordPairs(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(7302, 2))
	var rows []keywordRow
	for _, kind := range keywordListKinds {
		for at := range 60 {
			text := []string{"pull request " + keywordFiller(3+draw.IntN(40), draw), "request " + keywordFiller(2, draw) + " pull", "sentinel pull request " + keywordFiller(9, draw)}[at%3]
			rows = append(rows, keywordRow{kind: kind, project: []string{"HOME", "SIDE"}[at%2], text: text, at: keywordRowsEpoch})
		}
	}
	database := newKeywordListWorld(t, rows, "HOME", "SIDE")
	spillSearchIndexes(t, database)
	for _, text := range []string{`"pull request"`, `"pull request" OR sentinel`, `"pull request" OR "pull sentinel"`} {
		for _, project := range []string{"", "HOME"} {
			name := text + " in " + project
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				search := keywordListSearch{name: name, fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME", "SIDE"), Text: text, Project: project}}
				answer := func(pairs bool) ([]string, int64) {
					recorded := &explaintest.RecordedTx{Tx: tx}
					read := readKeywordList(t, ctx, recorded, search.parameters(t, oneList))
					asked := slices.ContainsFunc(recorded.Sent, func(sent explaintest.Statement) bool { return strings.Contains(sent.SQL, pairsOfARow) })
					matched := *searchkit.SearchBM25ReadMatchedForTest(&read)
					if asked != pairs || matched == nil {
						t.Fatalf("%s: the read asks for pairs: %t, want %t; it tells a total: %t", name, asked, pairs, matched != nil)
					}
					return bm25BodyList(read), *matched
				}
				with, withTotal := answer(true)
				if _, err := tx.Exec(ctx, "drop index search_items_word_pairs"); err != nil {
					t.Fatal(err)
				}
				without, total := answer(false)
				if requireSameList(t, name, with, without); withTotal != total || total < 20 {
					t.Errorf("%s: the total is %d with the index and %d without it, want the same and at least 20", name, withTotal, total)
				}
			})
		}
	}
}
