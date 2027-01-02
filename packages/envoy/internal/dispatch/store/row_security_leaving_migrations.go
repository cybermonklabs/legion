//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func withLeftTables(source, dropped RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, table := range dropped {
		if table.Leaving != "" {
			classes[name] = table
		}
	}
	return classes
}

// leftThrough gives each table that leaves the key fill with a later migration than this one its place in it back.
func leftThrough(source RowSecurityList, migration string) RowSecurityList {
	classes := withLeftTables(source, droppedTables)
	for name, table := range classes {
		if table.Leaving > migration {
			table.Leaving = ""
			classes[name] = table
		}
	}
	return classes
}

func contentLeftThrough(source RowSecurityList, migration string) RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(leftThrough(source, migration))))
}

func leavingMigrations() ([]RowSecurityMigration, error) {
	var names []string
	for _, table := range withLeftTables(RowSecurityClasses, droppedTables) {
		if table.Leaving != "" {
			names = append(names, table.Leaving)
		}
	}
	slices.Sort(names)
	var migrations []RowSecurityMigration
	for _, name := range slices.Compact(names) {
		up, err := RowSecurityLeavingSQL(name)
		if err != nil {
			return nil, err
		}
		migrations = append(migrations, RowSecurityMigration{Name: name, Up: up})
	}
	return migrations, nil
}

func refuseLeave(earlier, later RowSecurityList, leaving []string) error {
	fills := slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool {
		return !slices.Contains(leaving, fill.table) && !slices.Contains(leaving, fill.over)
	})
	if steps := stepsOf(fills); len(steps) != len(leaving) {
		return fmt.Errorf("row security: %q have more steps in the key fill than one for each: %q", leaving, steps)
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
	earlier, later := contentLeftThrough(RowSecurityClasses, migration), contentLeftThrough(RowSecurityClasses, migration)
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
