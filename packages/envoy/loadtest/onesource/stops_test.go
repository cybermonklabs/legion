package onesource_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestAMigrationStopsAsWantedOnlyByAnErrorOfItsOwnThatNamesTheRow(t *testing.T) {
	t.Parallel()
	for said, want := range map[string]bool{
		"ERROR: 1 comment differs: " + keptComment + " (SQLSTATE P0001)":                         true,
		"ERROR: the document ONE/a.md is too long (SQLSTATE P0001)":                              true,
		"ERROR: 1 comment differs (SQLSTATE P0001)":                                              false,
		"ERROR: duplicate key value violates a constraint: " + keptComment + " (SQLSTATE 23505)": false,
		"running migration for " + keptComment:                                                   false,
	} {
		if got := onesource.ComparedAndNamed(said, keptComment, "ONE/a.md"); got != want {
			t.Errorf("%q: %v; want %v", said, got, want)
		}
	}
	if onesource.ComparedAndNamed("ERROR: no (SQLSTATE P0001)", "", "") {
		t.Error("a fault with no row counts as named")
	}
}

func TestEachFaultOnWhichAMigrationStopsSpoilsItsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := withRows(t)
	acts, seeded := &onesource.Acts{Long: itsDocument}, onesource.Seeded{Comment: keptComment, ByAgent: keptAsk}
	names := map[onesource.Word]bool{}
	for _, stop := range onesource.Stops() {
		if names[stop.Name] {
			t.Errorf("two faults are named %q", stop.Name)
		}
		names[stop.Name] = true
		tx, err := s.conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		changed, err := tx.Exec(ctx, stop.Change, stop.Row(acts, seeded))
		if err != nil || changed.RowsAffected() == 0 {
			t.Errorf("%s changes %d rows: %v", stop.Name, changed.RowsAffected(), err)
		}
		if stop.Name == "a document address of 513 bytes" {
			var left, moved int
			if err := tx.QueryRow(ctx, `select count(*) filter (where to_id = 'ONE/a.md'), count(*) filter (where octet_length(to_id) = 513) from graph_tuples`).Scan(&left, &moved); err != nil || left != 0 || moved != 2 {
				t.Errorf("%s leaves %d facts at the old address and brings %d to the new one: %v", stop.Name, left, moved, err)
			}
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
