package architecture

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// delivery.RecordEventAt stamps delivery_settings.last_event_at on the database's clock, so that
// server processes whose clocks disagree still stamp one clock, and the import pass reads that
// stamp as its evidence that GitHub's deliveries reach the intake (ListEnabled). A push's import
// stamps push_synced_at on the database's clock too (touch, project). So the pass judges both on
// the database's clock: the intake's newest event eight minutes old on that clock is no evidence,
// since no event has arrived for more than one SyncInterval, whatever the clock of the process
// that runs the pass reads. Each row pushes the source, stamps the newest event eight minutes
// before the database's now, and runs one pass on an importer whose clock reads the database's now
// moved by the row's skew; the pass must look the pushed source up again. The row with no skew
// passes; the row whose process clock is ten minutes behind the database's fails where the pass
// judges the database's stamps against the process's own clock and keeps the cover.
func TestAnImportPassJudgesTheCoverOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		skew time.Duration
	}{
		{"a process whose clock agrees with the database's", 0},
		{"a process whose clock is ten minutes behind the database's", -10 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			pushMain(t, importer, commitOne)
			var databaseNow time.Time
			if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&databaseNow); err != nil {
				t.Fatalf("read the database's clock: %v", err)
			}
			delivered(t, database, databaseNow.Add(-8*time.Minute))
			importer.Clock = clocktest.New(databaseNow.Add(row.skew))
			_, heads := fake.lookups()

			syncAllLeased(ctx, importer, architectureLeases(t, database), time.Now())
			if _, moreHeads := fake.lookups(); moreHeads-heads != 1 {
				t.Fatalf("the pass made %d head lookups of the pushed source, whose newest delivery event is 8 minutes old on the database's clock; want 1: no event has arrived for more than one SyncInterval (%v), so the push's cover no longer stands",
					moreHeads-heads, SyncInterval)
			}
		})
	}
}
