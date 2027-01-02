//go:build testhooks

package store

import "strings"

const searchItemsUnstampedMigration = "20270102084100_search_items_unstamped"

const searchItemsUnkeyedHead = `.up.sql: an item of search_items is for whoever reads the issue, the document, the comment,
-- the question or the message that it is made from. So the key fill and the changes of their keys write no row of it.
--
-- The step of the table ends here, whether it has not begun, is at work or has ended. Its row stays, because a server of the
-- release before adds a missing one again at each start. Such a server passes over a step that has ended. A started_at that is
-- empty stays empty: it would say that the key fill has begun.
--
-- This file does not lock search_items. A batch of that step locks the table before its row in key_fills. So the triggers of
-- the table go in the file after this one: a transaction that held this row and waited for the table could wait for a batch
-- that waits for the row.
--
-- The columns of the keys stay, and the release before reads none of them. So the way back is an image rollback.
set local lock_timeout = '500ms';
insert into public.key_fills as fill (table_name, done_at, unsourced) values ('search_items', now(), 0)
on conflict (table_name) do update set done_at = coalesce(fill.done_at, now()), next_block = 0, stale = 0, unsourced = 0;
`

const searchItemsUnstampedHead = `-- ` + searchItemsUnstampedMigration + `.up.sql: a row of search_items is stored without keys, so its stamp goes. Only the two
-- triggers call the function. The way back is an image rollback.
`

func withSearchItemKeys(items RowSecurityTable) RowSecurityTable {
	items.Key, items.Source, items.EachTarget = "subject_project", true, true
	items.Parents, items.Targets = searchItemParents(), secondProjectsOf(searchItemParents())
	items.onePlan, items.primaryKeyRead = true, true
	return items
}

// RowSecuritySearchItemsUnstampedSQL drops the stamp of search_items.
func RowSecuritySearchItemsUnstampedSQL() (string, error) {
	const dropFunction = "drop function "
	dropped := strings.Replace(dropStampSQL("search_items"), dropFunction, "-- squawk-ignore ban-drop-function\n"+dropFunction, 1)
	return searchItemsUnstampedHead + RowSecurityClasses.readsStopped("500ms", []string{"search_items"}, dropped), nil
}
