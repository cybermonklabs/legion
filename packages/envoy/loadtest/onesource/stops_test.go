package onesource_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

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
