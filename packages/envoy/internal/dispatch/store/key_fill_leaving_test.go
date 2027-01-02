//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"
)

func classesThatLeave(leaving string) RowSecurityList {
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	table := classes[leaving]
	table.Leaving = "29990101000000_leaves_the_key_fill"
	classes[leaving] = table
	return classes
}

func TestTheKeyFillPassesByATableThatLeavesIt(t *testing.T) {
	t.Parallel()
	const leaving = "comment_mentions"
	classes := classesThatLeave(leaving)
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
	for _, when := range []struct{ name, statement string }{
		{"behind a restore", `update key_fills set next_block = 0, stale = 0, done_at = null`},
		{"once an older server began the gone tables", `insert into key_fills (table_name, started_at) values ('comment_thread_follows', now()), ('decision_keeps', now())`},
	} {
		changeRow(t, db, when.statement)
		if err := db.fillKeys(t.Context(), discardLog, classes, classes.keyFills()); err != nil {
			t.Fatalf("fill the keys %s: %v", when.name, err)
		}
		if left, err := keyFillsLeft(t.Context(), db.Pool); err != nil || len(left) != 0 {
			t.Errorf("%s the key fill leaves %q (%v), want nothing", when.name, left, err)
		}
	}
}

func TestTheKeyFillWaitsForNoRowOfATableThatLeftIt(t *testing.T) {
	t.Parallel()
	const leaving = "comment_mentions"
	classes := classesThatLeave(leaving)
	database := openTestStore(t)
	waiting := func() string {
		t.Helper()
		return readText(t, database, `select coalesce(waits_for, 'nothing') from key_fill_control`)
	}
	note := func(migration bool, tables ...string) string {
		t.Helper()
		changeRow(t, database, `update key_fill_control set waits_for = null`)
		for _, table := range tables {
			if err := database.waitForRow(t.Context(), &unfinishedRowError{table: table, row: "(4,5) of " + table, reason: "a reason"}, table); err != nil {
				t.Fatal(err)
			}
			if noted := waiting(); !strings.Contains(noted, waitsForRowOf+table+", (4,5)") {
				t.Fatalf("the key fill waits for %q, want a row of %s in it", noted, table)
			}
		}
		if migration {
			changeRow(t, database, `update key_fill_control set waits_for = concat_ws(E'\n', $1::text, waits_for)`, waitsForMigration)
		}
		return waiting()
	}
	for _, test := range []struct {
		name          string
		tables, stays []string
	}{
		{"beside a row of another table", []string{leaving, "comments"}, []string{"comments"}},
		{"alone", []string{leaving}, nil},
		{"and is gone", []string{"comment_thread_follows", "comments", "decision_keeps"}, []string{"comments"}},
		{"not at all", []string{"comments"}, []string{"comments"}},
	} {
		for _, migration := range []bool{false, true} {
			want := note(migration, test.stays...)
			note(migration, test.tables...)
			if err := database.fillKeys(t.Context(), discardLog, classes, nil); err != nil {
				t.Fatal(err)
			}
			if waits := waiting(); waits != want {
				t.Errorf("with a row of a table that left %s, and a migration %t, the key fill waits for %q, want %q", test.name, migration, waits, want)
			}
		}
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
