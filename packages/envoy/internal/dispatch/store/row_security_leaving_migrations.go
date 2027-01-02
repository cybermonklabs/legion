//go:build testhooks

package store

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const beforeEveryMigration = ""

var droppedAfterLeaving = map[string]struct{ like, left string }{
	"comment_thread_follows": {like: "comment_mentions", left: "20270102034217_thread_follows_leave_the_key_fill"},
}

func withDroppedAfterLeaving(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, dropped := range droppedAfterLeaving {
		table, found := classes[dropped.like]
		if !found {
			continue
		}
		table.Leaving = dropped.left
		classes[name] = table
	}
	return classes
}

func leavingMigrations() []string {
	var migrations []string
	for _, table := range withDroppedAfterLeaving(RowSecurityClasses) {
		if table.Leaving != "" {
			migrations = append(migrations, table.Leaving)
		}
	}
	slices.Sort(migrations)
	return slices.Compact(migrations)
}

func leftThrough(source RowSecurityList, migration string) RowSecurityList {
	classes := withDroppedAfterLeaving(source)
	for name, table := range classes {
		if table.Leaving > migration {
			table.Leaving = ""
			classes[name] = table
		}
	}
	return classes
}

func contentLeftThrough(migration string) RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(leftThrough(RowSecurityClasses, migration))))
}

func refuseLeave(earlier, later RowSecurityList, leaving []string) error {
	stay := stepsOf(later.keyFills())
	fills := slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool {
		return !slices.Contains(leaving, fill.table) && slices.Contains(stay, cmp.Or(fill.progress, fill.table))
	})
	if steps := stepsOf(fills); len(steps) != len(leaving) {
		return fmt.Errorf("row security: %q leave the key fill with more steps than one for each: %q", leaving, steps)
	}
	installed := activePropagationTables(earlier)
	for _, parent := range slices.Sorted(maps.Keys(later)) {
		for _, changed := range later[parent].Changes {
			if slices.Contains(leaving, changed.Table) {
				return fmt.Errorf("row security: %s leaves the key fill, and %s names it in Changes", changed.Table, parent)
			}
		}
		if len(earlier.propagationSteps(parent, installed)) != 0 && len(later.propagationSteps(parent, installed)) == 0 {
			return fmt.Errorf("row security: %s passes its keys on to no table but those that leave the key fill: %q", parent, leaving)
		}
	}
	return nil
}

// RowSecurityLeavingSQL renders the migration with which the tables that name it in Leaving leave the key fill. It answers an
// error where that text would not take a table out of each propagation, or would leave a step of it open: a parent names the
// table in Changes, a parent passes its keys on to no other table, or the table has a second step in the key fill.
func RowSecurityLeavingSQL(migration string) (string, error) {
	earlier, later := contentLeftThrough(migration), contentLeftThrough(migration)
	var leaving, ends []string
	for _, name := range slices.Sorted(maps.Keys(later)) {
		if table := earlier[name]; table.Leaving == migration {
			table.Leaving = ""
			earlier[name] = table
			leaving = append(leaving, name)
			ends = append(ends, endKeyFillStep(name)+";\n")
		}
	}
	if err := refuseLeave(earlier, later, leaving); err != nil {
		return "", err
	}
	changed, err := changedStatements(earlier, later)
	head := "-- " + migration + ".up.sql: the key fill walks no more, and no other table passes its keys on to: " + strings.Join(leaving, ", ") + `.
-- A later release drops each of them. This file locks no table.
--
-- Their own triggers stay: a row that a server of the release before writes gets its keys with the write.
--
-- The rows of key_fills stay, as ended. A server of an earlier release adds a missing one again at each start, and passes
-- over a step without work only where its row has both times.
`
	return head + strings.Join(ends, "") + changed, err
}
