//go:build testhooks

package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
)

// TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks runs the step that a release before the drop still has for
// project_role_holder_marks. The control is the row with done_at alone: the fill then begins the step and misses the table.
func TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks(t *testing.T) {
	t.Parallel()
	const table = "project_role_holder_marks"
	database := openTestStore(t)
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	classes[table] = droppedTables[table]
	steps := slices.DeleteFunc(classes.keyFills(), func(fill keyFill) bool { return fill.table != table })
	if len(steps) != 1 {
		t.Fatalf("the earlier release's fill has %d steps over %s, want 1", len(steps), table)
	}
	if err := database.fillKeys(t.Context(), discardLog, classes, steps); err != nil {
		t.Fatalf("the earlier release's step over the dropped %s: %v", table, err)
	}
	changeRow(t, database, `update key_fills set started_at = null where table_name = $1`, table)
	if err := database.fillKeys(t.Context(), discardLog, classes, steps); !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		t.Fatalf("control: with done_at alone the step ended with %v, want it to miss the table", err)
	}
}
