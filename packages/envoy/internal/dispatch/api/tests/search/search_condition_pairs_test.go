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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const pairsOfARow = "search_word_pairs(s.search)"

// TestThePairsOfAConditionAreOnesThatItsRowsMustHold reads conditions as PostgreSQL writes them. Each
// pair stands here in brackets and each side of an OR without pairs in braces, and a word that starts
// with "r" is not common. Pairs are asked for only where they hold every word of the condition, or of
// one side of an OR. None comes from under "!", from a gap or from a prefix. Where each part is a
// phrase of two words, the pairs answer the condition alone, and no row's words are read.
func TestThePairsOfAConditionAreOnesThatItsRowsMustHold(t *testing.T) {
	t.Parallel()
	for condition, want := range map[string]string{
		`'a' <-> 'b'`:                                 `[a b] alone`,
		`'a' <-> 'b' <-> 'c'`:                         `[a b] and [b c]`,
		`'a' <-> 'b' <-> 'rare'`:                      ``,
		`'a' <-> 'rare'`:                              ``,
		`'a' <2> 'b'`:                                 ``,
		`'a' <-> 'b' <2> 'c'`:                         ``,
		`'a' <-> 'b' <2> 'c' <-> 'd'`:                 `[a b] and [c d]`,
		`'a' <-> 'b' & 'c'`:                           ``,
		`'a' <-> 'b' & 'c' <-> 'd'`:                   `[a b] and [c d] alone`,
		`'a' <-> 'b' | 'c' <-> 'd'`:                   `([a b] or [c d]) alone`,
		`( 'a' <-> 'b' | 'c' <-> 'd' ) & 'e' <-> 'f'`: `([a b] or [c d]) and [e f] alone`,
		`( 'a' <-> 'b' ) <-> ( 'c' <-> 'd' )`:         `[a b] and [c d]`,
		`'a' <-> 'b' & 'c' <-> 'd' <-> 'e'`:           `[a b] and [c d] and [d e]`,
		`'a' <-> 'b' | 'c' <2> 'd'`:                   `([a b] or {'c' & 'd'})`,
		`'a' <-> 'b' & 'e' | 'c' <-> 'd'`:             `({'a' & 'b' & 'e'} or [c d])`,
		`'a' | 'b' <-> 'rare'`:                        ``,
		`( 'a' <-> 'b' | 'c' ) & 'd' <-> 'e'`:         `([a b] or {'c'}) and [d e]`,
		`( 'a' <-> 'b' | 'c' ) <-> 'd' <-> 'e'`:       `[d e] and ([a b] or {'c'})`,
		`( 'a' <-> 'b' | 'c' ) <-> 'd'`:               ``,
		`'a' <-> 'b' & !'c'`:                          ``,
		`'a' <-> 'b' & !( 'c' <-> 'd' )`:              ``,
		`'a' <-> 'b' | 'e' & !( 'c' <-> 'd' )`:        ``,
		`!( 'c' <-> 'd' | 'e' <-> 'f' )`:              ``,
		`!'a' <-> 'b' <-> 'c'`:                        ``,
		`'a':* <-> 'b' <-> 'c'`:                       ``,
		`'it''s' <-> 'b'`:                             `[it''s b] alone`,
		`'a' <-> ' | !'`:                              `[a  | !] alone`,
	} {
		test, exact, whole := searchkit.SearchPairsTestForTest(condition, func(first, second string) string {
			first, second = first[1:len(first)-1], second[1:len(second)-1]
			if strings.HasPrefix(first, "r") || strings.HasPrefix(second, "r") {
				return ""
			}
			return "[" + first + " " + second + "]"
		}, func(condition string) string { return "{" + condition + "}" })
		if exact {
			test += " alone"
		}
		if test != want || !whole {
			t.Errorf("%s: the test is %q, read to its end: %t; want %q", condition, test, whole, want)
		}
	}
}

func pairsWorld(t *testing.T, draw *rand.Rand) *pairsRows {
	t.Helper()
	rows := &pairsRows{words: strings.Fields("pull request test file run error code exit state the of a zebra quux docs/testing.md ABC-7302 3.5 long-term foo_bar it's user@example.com https://example.com/guide 10 köln server")}
	for range 1200 {
		rows.add(rows.text(3+draw.IntN(40), draw))
	}
	for before := 16378; before <= 16385; before++ {
		for _, end := range []string{"pull request", "pull zebra request", "zebra quux pull request error", "pull pull", "pull test file run error code exit state request pull"} {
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
// condition with a word outside the pairs, or with an exclusion, sends today's statement. Some texts
// are longer than PostgreSQL counts: every word from place 16383 on has that place, and a phrase
// holds of the word before them and each of them.
//
// Negative control: with the number of the same words in the other order it finds other rows.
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
		for _, second := range []string{"request", "pull", "test", "error", "state"} {
			text := `"pull ` + second + `"`
			var last int
			if err := tx.QueryRow(ctx, `select count(*) from search_items
				where exists (select from unnest(search) w where w.lexeme = 'pull' and 16382 = any(w.positions))
				  and exists (select from unnest(search) w where w.lexeme = any(tsvector_to_array(to_tsvector('english', $1))) and 16383 = any(w.positions))`, second).Scan(&last); err != nil {
				t.Fatal(err)
			}
			if pairs, rows := read(t, text, "", nil); !pairs || rows == 0 || last == 0 {
				t.Errorf("%s asks for pairs: %t, and finds %d rows, %d of them at the last place; want some of both", text, pairs, rows, last)
			}
		}
		explaintest.RequireControlFails(t, "a phrase", "with the number of its words in the other order", "the rows of a phrase from those of another", nil, func(tb testing.TB) {
			read(tb, `"pull request"`, "", func(arguments []any) {
				var other []int64
				if err := tx.QueryRow(ctx, `select search_word_pairs(to_tsvector('english', 'request pull'))`).Scan(&other); err != nil {
					tb.Fatal(err)
				}
				arguments[len(arguments)-1] = other
			})
		})
	})
}

// TestAPhraseOpensOnlyTheRowsWithItsPairs asks for a phrase whose words stand apart in many rows. The
// lookup reads the rows with the pair in the search's project alone. Where the index is not valid or
// is gone, the search sends today's statement at once and finds the same rows.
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

// TestAPhraseOfTwoCommonWordsReadsNoLongText asks for a phrase of two common words in long texts,
// whose lists of words PostgreSQL keeps outside the row. The numbers in the index answer the phrase,
// so the lookup reads no page of those lists.
//
// Negative control: today's statement reads the list of each row with both words.
func TestAPhraseOfTwoCommonWordsReadsNoLongText(t *testing.T) {
	t.Parallel()
	database, draw := storetest.Open(t), rand.New(rand.NewPCG(7302, 3))
	var world pairsRows
	for at := range 80 {
		world.add([]string{"this pull request waits ", "request a pull "}[at/2%2] + keywordFiller(3000, draw))
	}
	apitest.SeedExec(t, database, "long texts", insertPairsRows, world.projects, world.texts)
	apitest.SeedExec(t, database, "their statistics", "analyze search_items")
	const text = `"pull request"`
	parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Text: text, Project: "HOME"}}.parameters(t, oneList)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, text)
		if err != nil {
			t.Fatal(err)
		}
		settings, statement, withPairs, err := searchkit.SearchConditionMetWithPairsForTest(ctx, tx, parameters, engine, 100)
		if err != nil {
			t.Fatal(err)
		}
		_, today, arguments := searchkit.SearchConditionMetForTest(parameters, engine, 100)
		for _, setting := range append(slices.Clip(settings), "set local enable_seqscan = off", "set local max_parallel_workers_per_gather = 0") {
			if _, err := tx.Exec(ctx, setting); err != nil {
				t.Fatal(err)
			}
		}
		read := func(tb testing.TB, statement string, arguments []any) {
			tb.Helper()
			pages := func() (pages int64) {
				if err := tx.QueryRow(ctx, `select (coalesce(pg_stat_get_xact_blocks_fetched(c.reltoastrelid), 0)
						+ coalesce((select sum(pg_stat_get_xact_blocks_fetched(i.indexrelid)) from pg_index i where i.indrelid = c.reltoastrelid), 0))::bigint
					from pg_class c where c.oid = 'search_items'::regclass`).Scan(&pages); err != nil {
					tb.Fatal(err)
				}
				return pages
			}
			before := pages()
			if found := metRows(tb, ctx, tx, statement, arguments); len(found) != 20 {
				tb.Errorf("the phrase is found in %d rows, want 20", len(found))
			}
			if opened := pages() - before; opened != 0 {
				tb.Errorf("the lookup reads %d pages of long lists of words, want none", opened)
			}
		}
		read(t, statement, withPairs)
		explaintest.RequireControlFails(t, text, "with today's statement", "a lookup that reads long lists of words from one that reads none", nil, func(tb testing.TB) {
			read(tb, today, arguments)
		})
	})
}

// TestOnlyAStatementThatAsksForPairsReadsTheirIndex leaves search_items the index of the word pairs
// and its key alone, and asks for the rows of one project. PostgreSQL could find them by the first
// column of that index, and does so only where the statement names the condition of the index.
func TestOnlyAStatementThatAsksForPairsReadsTheirIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var world pairsRows
	for range 400 {
		world.add("pull the next request")
	}
	apitest.SeedExec(t, database, "rows of two projects", insertPairsRows, world.projects, world.texts)
	apitest.SeedExec(t, database, "their statistics", "analyze search_items")
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		rows, err := tx.Query(ctx, `select i.indexrelid::regclass::text from pg_index i where i.indrelid = 'search_items'::regclass
			and i.indexrelid <> 'search_items_word_pairs'::regclass and not exists (select from pg_constraint c where c.conindid = i.indexrelid)`)
		if err != nil {
			t.Fatal(err)
		}
		others, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "drop index "+strings.Join(others, ", ")); err != nil {
			t.Fatal(err)
		}
		for statement, want := range map[string]bool{
			"select s.ctid from search_items s where s.project_key = 'HOME'":                                      false,
			"select s.ctid from search_items s where s.project_key = 'HOME' and " + store.SearchWordPairsAskedSQL: true,
		} {
			plan := explaintest.AnalyzedPlanUnder(t, ctx, tx, statement, []string{"set local enable_seqscan = off"})
			read := slices.ContainsFunc(explaintest.Nodes(t, plan), func(node explaintest.Node) bool { return node.Index == "search_items_word_pairs" })
			if read != want {
				t.Errorf("%s reads the index of the word pairs: %t, want %t", statement, read, want)
			}
		}
	})
}

// TestEachPairOfCommonWordsHasANumberOfItsOwn reads the list of common words in the function that
// makes the numbers. Half of a pair's number is the hash of one word, so the index answers a phrase
// without the row's words only while no two words of the list have the same hash.
func TestEachPairOfCommonWordsHasANumberOfItsOwn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		var words, numbers int
		if err := tx.QueryRow(ctx, `select count(distinct word[1]), count(distinct hashtext(word[1]))
			from pg_proc p, regexp_matches(split_part(p.prosrc, 'w.lexeme in (', 2), '''([^'']+)''', 'g') word
			where p.oid = 'search_word_pairs(tsvector)'::regprocedure`).Scan(&words, &numbers); err != nil {
			t.Fatal(err)
		}
		if words < 1000 || numbers != words {
			t.Errorf("the %d common words have %d different hashes, want one for each of at least 1000", words, numbers)
		}
	})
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
