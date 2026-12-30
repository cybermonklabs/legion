package legionfacts

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (c *consumer) rowsReadBy(t *testing.T, table string, viewer store.Viewer) []string {
	t.Helper()
	var keys []string
	if err := pgx.BeginFunc(t.Context(), c.database.Pool, func(tx pgx.Tx) error {
		if err := store.SetViewer(t.Context(), tx, viewer); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select coalesce(array_agg(issue_key order by issue_key), '{}') from `+table+` where project_key = $1`, c.fixture.Project).Scan(&keys)
	}); err != nil {
		t.Fatalf("read %s as %q: %v", table, viewer.Person, err)
	}
	return keys
}

func (c *consumer) rowsNamingNoIssue(t *testing.T, table string) []string {
	t.Helper()
	var keys []string
	if err := c.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(issue_key order by issue_key), '{}') from `+table+`
		where $1 = any(target_project_keys)`, store.NobodyTarget).Scan(&keys); err != nil {
		t.Fatalf("read the marked rows of %s: %v", table, err)
	}
	return keys
}

// TestARowThatNamesNoIssueHoldsBackNoProject: the daemon can name the tree of an issue, and a session's title the issue that
// it works on, before or without such an issue. One transaction stores the rows of every project, so the pass has to store
// that row too. Beside a private project nobody reads it, and the next pass that writes it after the issue exists opens it.
// A row that was finished before the stamps knew the marker gets it from the migration that brings them.
//
// One control leaves the key of such a row unfinished under a check on it: the pass fails and stores no row of either
// project. The other brings the stamps without the migration's updates: the finished rows stay unmarked.
func TestARowThatNamesNoIssueHoldsBackNoProject(t *testing.T) {
	const unknownTree, unknownFiler = "LEGION-9001", "LEGION-9002"
	start := func(t *testing.T) (run, other *consumer, child, filed, byController string) {
		t.Helper()
		run = newConsumer(t, 2)
		other = &consumer{at: run.at, history: history{
			database: run.database,
			fixture:  legiontest.Seed(t, run.database.Pool, legiontest.Spec{Project: "OTHER", Trees: 1, Now: run.now}),
			now:      run.now,
		}}
		child = run.fixture.Open[0]
		seedTree(t, run.history, child, unknownTree)
		at := run.fixture.To.Add(-33 * time.Hour)
		filed = run.fileIssue(t, run.fixture.Project, 905, "", `{"kind":"session","id":"s-unknown","origin":{"session_title":"Legion reviewer · `+unknownFiler+`"}}`, at)
		byController = run.fileIssue(t, run.fixture.Project, 906, "", `{"kind":"session","id":"s-controller","origin":{"session_title":"Legion controller · `+run.fixture.Project+`"}}`, at)
		return run, other, child, filed, byController
	}

	t.Run("one pass", func(t *testing.T) {
		run, other, child, filed, byController := start(t)
		run.pass(t)

		if tree := run.rows(t)[child].Tree; tree != unknownTree {
			t.Fatalf("%s is stored under the tree %q, want %s, which the daemon named", child, tree, unknownTree)
		}
		filings := run.filings(t)
		if filer := filings[filed].FilerIssue; filer != unknownFiler {
			t.Fatalf("%s is stored as filed from %q, want %s, which the session's title names", filed, filer, unknownFiler)
		}
		if filing, stored := filings[byController]; !stored || filing.FilerIssue != "" {
			t.Fatalf("%s is stored as %s, want a filing of the controller, which works on no issue", byController, showFiling(filing))
		}
		if stored, computed := other.rows(t), computedWhole(t, other); len(stored) == 0 || len(stored) != len(computed) {
			t.Errorf("the pass stored %d rows of %s, want its %d", len(stored), other.fixture.Project, len(computed))
		}
		// A Legion session filed the child, so its filing stands under the named tree too.
		for table, want := range map[string][]string{"issue_facts": {child}, "issue_filings": {child, filed}} {
			if marked := run.rowsNamingNoIssue(t, table); !slices.Equal(marked, want) {
				t.Errorf("%s marks %q for naming no issue, want %q", table, marked, want)
			}
		}

		full := store.Viewer{Person: "full@example.test", Sees: []string{"LEGION", "OTHER"}, Open: true}
		limited := store.Viewer{Person: "limited@example.test", Sees: []string{"LEGION", "OTHER"}}
		require := func(when string, viewer store.Viewer, facts, filing bool) {
			t.Helper()
			if read := slices.Contains(run.rowsReadBy(t, "issue_facts", viewer), child); read != facts {
				t.Errorf("%s %s reads the figures of %s: %t, want %t", when, viewer.Person, child, read, facts)
			}
			held := run.rowsReadBy(t, "issue_filings", viewer)
			if read := slices.Contains(held, filed); read != filing {
				t.Errorf("%s %s reads the filing of %s: %t, want %t", when, viewer.Person, filed, read, filing)
			}
			if !slices.Contains(held, byController) {
				t.Errorf("%s %s does not read the filing of %s, which names no filer", when, viewer.Person, byController)
			}
		}
		require("while everything is public", full, true, true)
		require("while everything is public", limited, false, false)
		run.exec(t, "store a private project", `insert into projects (key, name, default_assignee, owner, visibility)
			values ('SECRET', 'A private project', 'alice', 'alice', 'private')`)
		require("beside a private project", full, false, false)
		require("beside a private project", limited, false, false)

		run.exec(t, "store the issue that the daemon named", `insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
			values ($1, $2, 9001, 'The named tree', 'todo', '00009001', '{"kind":"user","id":"alice"}', $3)`, unknownTree, run.fixture.Project, run.at)
		run.at = run.at.Add(time.Minute)
		run.observe(t, child, legion.FieldPhase, legion.PhaseTesting, run.at)
		if changed := run.pass(t); !slices.Contains(changed, child) {
			t.Fatalf("the next pass changed %q and not %s, so it says nothing about the mark", changed, child)
		}
		if marked := run.rowsNamingNoIssue(t, "issue_facts"); len(marked) != 0 {
			t.Errorf("once %s exists, the next pass leaves the mark on %q", unknownTree, marked)
		}
		require("once the tree exists", full, true, false)
		require("once the tree exists", limited, true, false)
	})

	for _, again := range []bool{true, false} {
		name := "rows finished before the migration"
		if !again {
			name = "control: the migration without its updates"
		}
		t.Run(name, func(t *testing.T) {
			run, _, child, filed, _ := start(t)
			before, err := store.RowSecurityIssueNamesDownSQL(store.RowSecurityClasses)
			if err != nil {
				t.Fatal(err)
			}
			migration, err := store.RowSecurityIssueNamesSQL(store.RowSecurityClasses)
			if err != nil {
				t.Fatal(err)
			}
			run.exec(t, "bring the stamps from before", before)
			run.pass(t)
			requireMarked := func(when string, facts, filings []string) {
				t.Helper()
				for table, want := range map[string][]string{"issue_facts": facts, "issue_filings": filings} {
					if marked := run.rowsNamingNoIssue(t, table); !slices.Equal(marked, want) {
						t.Errorf("%s %s marks %q for naming no issue, want %q", when, table, marked, want)
					}
				}
			}
			none := []string{}
			requireMarked("before the migration", none, none)
			if !again {
				migration, _, _ = strings.Cut(migration, "\nupdate public.")
				run.exec(t, "bring the stamps alone", migration)
				requireMarked("after the stamps alone", none, none)
				return
			}
			run.exec(t, "run the migration", migration)
			requireMarked("after the migration", []string{child}, []string{child, filed})

			run.exec(t, "store the issue that the daemon named", `insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
				values ($1, $2, 9001, 'The named tree', 'todo', '00009001', '{"kind":"user","id":"alice"}', $3)`, unknownTree, run.fixture.Project, run.at)
			run.at = run.at.Add(time.Minute)
			run.observe(t, child, legion.FieldPhase, legion.PhaseTesting, run.at)
			if changed := run.pass(t); !slices.Contains(changed, child) {
				t.Fatalf("the next pass changed %q and not %s, so it says nothing about the mark", changed, child)
			}
			if marked := run.rowsNamingNoIssue(t, "issue_facts"); len(marked) != 0 {
				t.Errorf("once %s exists, the next pass leaves the mark on %q", unknownTree, marked)
			}
		})
	}

	t.Run("control: an unfinished key under a check", func(t *testing.T) {
		run, other, _, _, _ := start(t)
		run.exec(t, "leave the key of a row that names no issue unfinished", `
			create function unfinished_key() returns trigger language plpgsql as $$ begin new.target_project_keys := null; return new; end $$;
			create trigger zzz_unfinished_key before insert or update on issue_facts for each row
				when ('!' = any(new.target_project_keys)) execute function unfinished_key();
			alter table issue_facts add constraint issue_facts_keyed check (target_project_keys is not null)`)
		if changed, err := run.attempt(t); !store.ReadSQLState(err).Is("23514") {
			t.Errorf("the pass changed %q and answered %v, want it refused by the check", changed, err)
		}
		if ours, others := len(run.rows(t)), len(other.rows(t)); ours+others != 0 {
			t.Errorf("the refused pass stored %d rows of its project and %d of the other, want none", ours, others)
		}
	})
}
