//go:build testhooks

package store

import (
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

// leftThrough gives each table that leaves the key fill with a later migration than this one its place in it back, and
// leaves out each table whose keys a later one makes. Before messagesLeftMigration, the message tables stand in it too.
func leftThrough(source RowSecurityList, migration string) RowSecurityList {
	if migration < messagesLeftMigration {
		source = withMessages(source)
	}
	classes := withLeftTables(source, droppedTables)
	for name, table := range classes {
		if contentMadeLater[name] > migration {
			delete(classes, name)
			continue
		}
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

// RowSecurityLeavingSQL renders the migration with which the tables that name it in Leaving leave the key fill.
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
