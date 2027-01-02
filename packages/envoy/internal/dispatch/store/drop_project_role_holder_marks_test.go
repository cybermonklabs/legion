//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock"
)

type endsInTheFillsPause struct {
	clock.Clock
	end context.CancelFunc
}

func (c endsInTheFillsPause) Sleep(ctx context.Context, d time.Duration) error {
	if d == keyFillPause {
		c.end()
	}
	return c.Clock.Sleep(ctx, d)
}

// TestAnEarlierReleasesKeyFillPassesOverADroppedTable runs the step that a release before the drop still has for the table,
// in a server that ends in the pause after a try that missed the table. The control is the row with done_at alone: the
// first try misses the table, and the fill stays stopped.
func TestAnEarlierReleasesKeyFillPassesOverADroppedTable(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"issue_role_holders", "project_role_holder_marks"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			classes := cloneRowSecurityClasses(RowSecurityClasses)
			classes[table] = droppedTables[table]
			steps := slices.DeleteFunc(classes.keyFills(), func(fill keyFill) bool { return fill.table != table })
			if len(steps) != 1 {
				t.Fatalf("the earlier release's fill has %d steps over %s, want 1", len(steps), table)
			}
			fill := func() error {
				ctx, end := context.WithCancel(t.Context())
				defer end()
				database.locking.Clock = endsInTheFillsPause{clock.Real(), end}
				return database.fillKeys(ctx, discardLog, classes, steps)
			}
			const stop = `select coalesce(substring(stopped_because from 'SQLSTATE \w+'), 'none') from key_fill_control`
			if err := fill(); err != nil {
				t.Fatalf("the earlier release's step over the dropped %s: %v", table, err)
			}
			contentWant(t, database, stop, "none")
			changeRow(t, database, `update key_fills set started_at = null where table_name = $1`, table)
			if err := fill(); !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
				t.Fatalf("control: with done_at alone the step ended with %v, want it to miss the table", err)
			}
			contentWant(t, database, stop, "SQLSTATE 42P01")
		})
	}
}
