//go:build testhooks

package store

import (
	"slices"
	"strings"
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

func TestTheGeneratorRefusesALeaveThatItCannotRender(t *testing.T) {
	t.Parallel()
	for _, leave := range []struct {
		table, refused string
		change         func(RowSecurityList)
	}{
		{"comment_mentions", "", func(RowSecurityList) {}},
		{"comment_mentions", "asks names it in Changes", func(classes RowSecurityList) {
			parent := classes["asks"]
			parent.Changes = append(parent.Changes, RowSecurityParent{Table: "comment_mentions", On: "p.comment_id = t.id"})
			classes["asks"] = parent
		}},
		{"comment_mentions", "comments passes its keys on to no table", func(classes RowSecurityList) {
			parent := classes["comments"]
			parent.Changes = nil
			classes["comments"] = parent
			for _, step := range classes.propagationSteps("comments", activePropagationTables(classes)) {
				if step.table != "comment_mentions" {
					table := classes[step.table]
					table.Leaving = "29981231000000_left_before"
					classes[step.table] = table
				}
			}
		}},
		{"messages", "more steps in the key fill than one", func(RowSecurityList) {}},
		{"message_deliveries", "more steps in the key fill than one", func(RowSecurityList) {}},
		{"session_titles", "more steps in the key fill than one", func(RowSecurityList) {}},
	} {
		earlier := cloneRowSecurityClasses(RowSecurityClasses)
		leave.change(earlier)
		later := cloneRowSecurityClasses(earlier)
		table := later[leave.table]
		table.Leaving = "29990101000000_leaves_the_key_fill"
		later[leave.table] = table
		err := refuseLeave(earlier, later, []string{leave.table})
		if leave.refused == "" && err != nil || leave.refused != "" && (err == nil || !strings.Contains(err.Error(), leave.refused)) {
			t.Errorf("the leave of %s answers %v, want %q", leave.table, err, leave.refused)
		}
	}
}
