package store_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const pinsStandAloneVersion = 20270102061502

func seedPinnedIssues(t *testing.T, database *store.Store) {
	t.Helper()
	snoozeExec(t, database, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	snoozeExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'T' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, 2) n`)
}

func issueStateRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select to_jsonb(s)::text from user_issue_state s order by s.login, s.issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestPinsMoveIntoTheirOwnColumn(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MigrationBefore(t, pinsStandAloneVersion))
	seedPinnedIssues(t, database)
	snoozeExec(t, database, `insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq) values
		('bob', 'CORE-1', true, 7, '["pinned_items:message:x", "pinned_items:comment:y"]', 3), ('bob', 'CORE-2', false, 2, '[]', 1)`)
	if err := storetest.MigrateThrough(t.Context(), database, pinsStandAloneVersion); err != nil {
		t.Fatal(err)
	}
	row := func(issue string, pinned bool, read, seq int, pins string) string {
		return fmt.Sprintf(`{"seq": %d, "login": "bob", "pinned": %t, "dismissed": %s, "issue_key": %q, "project_key": "CORE", "pinned_items": %s, "last_read_seq": %d}`,
			seq, pinned, pins, issue, pins, read)
	}
	want := []string{
		row("CORE-1", true, 7, 3, `["pinned_items:message:x", "pinned_items:comment:y"]`), row("CORE-2", false, 2, 1, `[]`),
	}
	if got := issueStateRows(t, database); !slices.Equal(got, want) {
		t.Errorf("after the migration bob's rows are\n%s\nwant\n%s", got, want)
	}
}

const (
	olderPinsWrite = `
		insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq)
		values ('bob', 'CORE-1', $1, 0, $2, 0)
		on conflict (login, issue_key) do update set
			pinned = excluded.pinned, last_read_seq = excluded.last_read_seq,
			dismissed = excluded.dismissed, seq = excluded.seq`
	newerPinsWrite = `
		insert into user_issue_state (login, issue_key, pinned, last_read_seq, pinned_items, seq)
		values ('bob', 'CORE-1', $1, 0, $2, 0)
		on conflict (login, issue_key) do update set
			pinned = excluded.pinned, last_read_seq = excluded.last_read_seq,
			pinned_items = excluded.pinned_items, seq = excluded.seq`
)

func pinsOf(t *testing.T, database *store.Store) (older, newer string, pinned bool) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select dismissed::text, pinned_items::text, pinned from user_issue_state`).Scan(&older, &newer, &pinned); err != nil {
		t.Fatal(err)
	}
	return older, newer, pinned
}

func TestEachWriteOfPinsReachesTheOtherColumn(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]string{"the older build": olderPinsWrite, "the newer build": newerPinsWrite} {
		other := newerPinsWrite
		if write == newerPinsWrite {
			other = olderPinsWrite
		}
		for _, first := range []struct{ name, pins string }{{"with a pin", `["a"]`}, {"empty", `[]`}} {
			t.Run(name+" writes the first row "+first.name, func(t *testing.T) {
				t.Parallel()
				database := store.OpenLatestMigratedTestStore(t)
				seedPinnedIssues(t, database)
				for step, change := range []struct {
					statement, pins string
					pinned          bool
				}{
					{write, first.pins, false}, {write, `["a", "b"]`, false}, {write, `["a", "b"]`, true}, {other, `["b"]`, true},
					{write, `[]`, true}, {other, `["c"]`, true}, {other, `[]`, true}, {write, `["d"]`, false},
				} {
					snoozeExec(t, database, change.statement, change.pinned, change.pins)
					if older, newer, pinned := pinsOf(t, database); older != change.pins || newer != change.pins || pinned != change.pinned {
						t.Fatalf("after write %d dismissed is %s, pinned_items %s and pinned %t, want %s in both and %t", step, older, newer, pinned, change.pins, change.pinned)
					}
				}

				snoozeExec(t, database, `alter table user_issue_state disable trigger user_issue_state_pins_agree`)
				snoozeExec(t, database, write, false, `["e"]`)
				if older, newer, _ := pinsOf(t, database); older == newer {
					t.Errorf("with the trigger disabled a write of %s still reached both columns: %s", name, older)
				}
			})
		}
	}
}
