//go:build testhooks

package store

import (
	"slices"
	"testing"
)

func TestTheKeyFillPassesByATableThatLeavesIt(t *testing.T) {
	t.Parallel()
	const leaving = "comment_mentions"
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	table := classes[leaving]
	table.Leaving = "29990101000000_mentions_leave_the_key_fill"
	classes[leaving] = table
	for release, walks := range map[string]struct {
		classes RowSecurityList
		want    bool
	}{"the release before": {RowSecurityClasses, true}, "the release that the table leaves with": {classes, false}} {
		filled := slices.ContainsFunc(walks.classes.keyFills(), func(fill keyFill) bool { return fill.table == leaving })
		written := slices.ContainsFunc(walks.classes.propagationSteps("comments", activePropagationTables(walks.classes)),
			func(step propagationStep) bool { return step.table == leaving })
		if filled != walks.want || written != walks.want {
			t.Errorf("%s fills %s: %t, and passes the keys of a comment on to it: %t, want %t for both", release, leaving, filled, written, walks.want)
		}
	}

	db := openTestStore(t)
	fillRowSecurityKeys(t, db)
	changeRow(t, db, `update key_fills set next_block = 0, stale = 0, done_at = null`)
	if err := db.fillKeys(t.Context(), discardLog, classes, classes.keyFills()); err != nil {
		t.Fatalf("fill the keys behind a restore: %v", err)
	}
	if left, err := keyFillsLeft(t.Context(), db.Pool); err != nil || len(left) != 0 {
		t.Errorf("behind a restore the key fill leaves %q (%v), want nothing", left, err)
	}
}
