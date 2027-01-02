//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
)

const threadFollowsLeaveMigration = "20270102031500_thread_follows_leave_the_key_fill"

// droppedAfterLeaving holds each table that a migration dropped after it had left the key fill. like names a table whose rule
// equals the one it had, and left the migration with which it left. The files before the drop still render it.
var droppedAfterLeaving = map[string]struct{ like, left string }{
	"comment_thread_follows": {like: "comment_mentions", left: threadFollowsLeaveMigration},
}

func withDroppedAfterLeaving(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, dropped := range droppedAfterLeaving {
		table := classes[dropped.like]
		table.Leaving = dropped.left
		classes[name] = table
	}
	return classes
}

// leftThrough gives each table that leaves the key fill with a later migration than this one its place in it back.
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

// RowSecurityLeavingSQL renders the migration with which the tables that name it in Leaving leave the key fill.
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
