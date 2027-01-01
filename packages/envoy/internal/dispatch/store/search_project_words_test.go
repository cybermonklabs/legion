package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const projectWordsVersion = 20261231233000

type projectWords struct {
	items       []string
	projectless int
	ended       bool
}

func seedProjectWords(t *testing.T, s *Store, project any, name, text string, count int) {
	t.Helper()
	seedSearchItemsExec(t, s, name, `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select 'message', $2::text || lpad(n::text, 5, '0'), $1::text, now(), 'message', $2::text || lpad(n::text, 5, '0'), $3::text, to_tsvector('english', $3::text) from generate_series(1, $4::int) n`,
		project, name, text, count)
}

func readProjectWords(t *testing.T, tx pgx.Tx, function string, projects []string, projectless bool, most int, budget string) projectWords {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select s.id, w.kind is null, w.of_project from public.`+function+`('lantern'::tsquery, $1, $2, $3, $4::text::interval) w
		left join search_items s on s.ctid = w.item`, projects, projectless, most, budget)
	if err != nil {
		t.Fatal(err)
	}
	var words projectWords
	var id *string
	var end, ofProject bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &end, &ofProject}, func() error {
		switch {
		case end:
			words.ended = true
		case id == nil:
			return fmt.Errorf("%s names a row that search_items does not hold", function)
		default:
			words.items = append(words.items, *id)
			if !ofProject {
				words.projectless++
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(words.items)
	return words
}

func inProjectWordsTransaction(t *testing.T, s *Store, run func(tx pgx.Tx)) {
	t.Helper()
	tx, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	run(tx)
}

// TestSearchProjectWordsFetchesNoRowOfAnotherProject asks for the matches of one project and of the rows
// without a project beside 3,000 matches of another. PostgreSQL's own counter of fetched rows moves by
// the rows that the function answers and no more, a limit counts the rows of the given projects alone,
// and a project that is not given gives nothing.
func TestSearchProjectWordsFetchesNoRowOfAnotherProject(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedSearchItemsExec(t, s, "projects", `insert into projects (key, name, default_assignee) values ('HOME', 'Home', 'alice'), ('SIDE', 'Side', 'alice'), ('PRIV', 'Private', 'alice')`)
	seedProjectWords(t, s, "PRIV", "hidden", "A lantern of others", 3000)
	seedProjectWords(t, s, "HOME", "home", "A lantern of ours", 30)
	seedProjectWords(t, s, "HOME", "other", "An oar of ours", 500)
	seedProjectWords(t, s, "SIDE", "side", "A lantern beside", 20)
	seedProjectWords(t, s, nil, "own", "A lantern of a session", 7)
	seedSearchItemsExec(t, s, "statistics", `vacuum analyze search_items`)
	for _, ask := range []struct {
		name                         string
		projects                     []string
		projectless                  bool
		most, want, own, fetchedMost int
	}{
		{"one project", []string{"HOME"}, false, 1000, 30, 0, 30},
		{"two projects and the rows of none", []string{"HOME", "SIDE"}, true, 1000, 57, 7, 57},
		{"the rows of no project alone", []string{}, true, 1000, 7, 7, 7},
		{"as many rows as the limit", []string{"HOME", "SIDE"}, true, 50, 57, 7, 57},
		{"a limit inside the second project", []string{"HOME", "SIDE"}, true, 41, 48, 7, 57},
		{"a limit inside the first project", []string{"HOME", "SIDE"}, false, 11, 11, 0, 30},
	} {
		inProjectWordsTransaction(t, s, func(tx pgx.Tx) {
			fetched := func() (rows int) {
				t.Helper()
				if err := tx.QueryRow(t.Context(), `select pg_stat_get_xact_tuples_fetched('public.search_items'::regclass) + pg_stat_get_xact_tuples_returned('public.search_items'::regclass)`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			before := fetched()
			var answered int
			if err := tx.QueryRow(t.Context(), `select count(*) from public.search_project_words('lantern'::tsquery, $1, $2, $3, '1 hour')`, ask.projects, ask.projectless, ask.most).Scan(&answered); err != nil {
				t.Fatal(err)
			}
			if read := fetched() - before; answered != ask.want || read < answered || read > ask.fetchedMost {
				t.Errorf("%s: the function answers %d rows and fetches %d, want %d and at most %d", ask.name, answered, read, ask.want, ask.fetchedMost)
			}
			words := readProjectWords(t, tx, "search_project_words", ask.projects, ask.projectless, ask.most, "1 hour")
			strange := slices.ContainsFunc(words.items, func(id string) bool { return strings.HasPrefix(id, "hidden") || strings.HasPrefix(id, "other") })
			if len(words.items) != ask.want || words.projectless != ask.own || words.ended || strange {
				t.Errorf("%s: the function names %d rows, %d of them of no project, among them a stranger's: %t, and ends early: %t; want %d and %d", ask.name, len(words.items), words.projectless, strange, words.ended, ask.want, ask.own)
			}
		})
	}
}

// TestSearchProjectWordsSpendsItsBudgetOnFetchedRowsAlone runs copies of the function that wait: one
// before each project's first row, as a read of a long index list does, and one at each row, as a read
// of the table from the disk does. The first spends nothing of a budget far below its wait and answers
// every row. The second ends at the first look at the clock and says so.
func TestSearchProjectWordsSpendsItsBudgetOnFetchedRowsAlone(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedSearchItemsExec(t, s, "projects", `insert into projects (key, name, default_assignee) values ('HOME', 'Home', 'alice'), ('SIDE', 'Side', 'alice')`)
	seedProjectWords(t, s, "HOME", "home", "A lantern of ours", 700)
	seedProjectWords(t, s, "SIDE", "side", "A lantern beside", 300)
	var function string
	if err := s.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.search_project_words'::regproc)`).Scan(&function); err != nil {
		t.Fatal(err)
	}
	copyWith := func(name, old, new string) {
		t.Helper()
		if strings.Count(function, "public.search_project_words") != 1 || strings.Count(function, old) != 1 {
			t.Fatalf("the function's text does not hold its name and %q once each:\n%s", old, function)
		}
		seedSearchItemsExec(t, s, name, strings.Replace(strings.Replace(function, "public.search_project_words", "public."+name, 1), old, new, 1))
	}
	copyWith("slow_index", "limit most - seen", "limit (select most - seen from pg_sleep(1.5))")
	copyWith("slow_rows", "s.project_key = project and", "s.project_key = project and pg_sleep(0.01) is not null and")
	inProjectWordsTransaction(t, s, func(tx pgx.Tx) {
		if words := readProjectWords(t, tx, "slow_index", []string{"HOME", "SIDE"}, false, 5000, "1.4 s"); len(words.items) != 1000 || words.ended {
			t.Errorf("behind a slow index the function names %d rows and ends early: %t, want all 1000", len(words.items), words.ended)
		}
		if words := readProjectWords(t, tx, "slow_rows", []string{"HOME", "SIDE"}, true, 5000, "1.4 s"); len(words.items) != 256 || !words.ended {
			t.Errorf("at slow rows the function names %d rows and ends early: %t, want the 256 before its first look at the clock and an early end", len(words.items), words.ended)
		}
	})
}

func TestSearchProjectWordsDownAllowsReapply(t *testing.T) {
	t.Parallel()
	const name = "20261231233000_search_project_words"
	s := openMigratedTestStore(t, projectWordsVersion)
	requireFunction := func(want bool, when string) {
		t.Helper()
		var there bool
		if err := s.Pool.QueryRow(t.Context(), `select to_regprocedure('public.search_project_words(tsquery, text[], boolean, integer, interval)') is not null`).Scan(&there); err != nil || there != want {
			t.Fatalf("%s: search_project_words is there: %t, %v; want %t", when, there, err, want)
		}
	}
	requireFunction(true, "after the migration")
	if err := runDownScript(t, s, name, psqlStops); err != nil {
		t.Fatal(err)
	}
	requireFunction(false, "after the down file")
	if err := s.migrate(t.Context(), migrationsThrough(t, projectWordsVersion)); err != nil {
		t.Fatalf("migrate again after the down file: %v", err)
	}
	requireFunction(true, "after the second migrate")
}
