//go:build testhooks

package store

import "strings"

const windowStatesTable = "embedding_window_states"

const windowStatesMigration = "20270102040015_keys_leave_window_states"

const windowStatesHead = `-- ` + windowStatesMigration + `.up.sql: a change of a document, a question, a comment or a message passes its keys on to
-- embedding_window_states no more, and the key fill walks that table no more. The next file drops it. This file comes first,
-- because it locks no table.
--
-- The row of key_fills stays, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done. It gets both times, because the fill of an earlier release passes over a step at once only
-- where the row has both.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '500ms';
insert into public.key_fills as fill (table_name, started_at, done_at)
  values ('` + windowStatesTable + `', now(), now())
  on conflict (table_name) do update
    set started_at = coalesce(fill.started_at, excluded.started_at), done_at = coalesce(fill.done_at, excluded.done_at);
`

// withWindowStates is the registry that the files before windowStatesMigration were rendered from. Those files stand, and
// they name a table that a later file drops.
func withWindowStates(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	classes[windowStatesTable] = RowSecurityTable{
		Class: RowSecurityLink, NobodyWhen: noneOf(windowOwnerOf("owner_key")), Parents: windowOwnerOf("owner_key"), Owner: deploymentOwned,
		Targets: secondProjectsOf(windowOwnerOf("owner_key")), EachTarget: true, Surface: "content", Activated: true,
		GeneratorMarks: GeneratorMarks{onePlan: true, primaryKeyRead: true},
	}
	return classes
}

// RowSecurityWindowStatesLeftSQL renders the functions that passed keys on to embedding_window_states without it. Each trigger
// stays as an earlier file made it.
func RowSecurityWindowStatesLeftSQL() (string, error) {
	classes := contentNewestRegistry()
	installed := activePropagationTables(classes)
	sql := windowStatesHead
	for _, name := range []string{"artifacts", "asks", "comments", "messages"} {
		propagation, err := classes.propagateSQL(name, installed)
		if err != nil {
			return "", err
		}
		function, _, _ := strings.Cut(propagation, "create or replace trigger ")
		sql += function
	}
	return sql, nil
}
