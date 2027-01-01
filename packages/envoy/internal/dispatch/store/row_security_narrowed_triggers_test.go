//go:build testhooks

package store

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestANarrowedTriggerNamesEveryColumnButTheKeys: the joined stage limits a trigger to a list of columns, so that a write of the keys
// alone does not run it. A column that a later migration adds has to join the list, or its changes would go unseen: the merge window
// takes the checks as it read them while their version is the same.
func TestANarrowedTriggerNamesEveryColumnButTheKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	migrations, err := RowSecurityJoinedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	unlisted := func(table string, listed []string) []string {
		t.Helper()
		for _, key := range rowSecurityStoredColumns(RowSecurityClasses, table) {
			listed = append(listed, key.Name)
		}
		var columns []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(attname::text order by attnum), '{}') from pg_attribute
			where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attname <> all($2)`, table, listed).Scan(&columns); err != nil {
			t.Fatal(err)
		}
		return columns
	}
	narrowed := regexp.MustCompile(`create or replace trigger (\w+)\s+\w+ (?:insert or )?update of ([^\n]+?) on public\.(\w+)\s`)
	found := 0
	for _, migration := range migrations {
		for _, trigger := range narrowed.FindAllStringSubmatch(migration.Up, -1) {
			name, columns, table := trigger[1], strings.Split(trigger[2], ", "), trigger[3]
			if strings.HasPrefix(name, "zz_row_security_") {
				continue
			}
			found++
			if missed := unlisted(table, slices.Clone(columns)); len(missed) != 0 {
				t.Errorf("%s does not run when a write changes %v of %s: add them to its list", name, missed, table)
			}
			if missed := unlisted(table, slices.Clone(columns[1:])); !slices.Equal(missed, columns[:1]) {
				t.Errorf("control: without %s in the list of %s, the check finds %v", columns[0], name, missed)
			}
		}
	}
	if found == 0 {
		t.Error("the joined stage limits no trigger, so this test checks nothing")
	}
}
