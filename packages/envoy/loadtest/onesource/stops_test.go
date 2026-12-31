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
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
