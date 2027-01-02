//go:build testhooks

package store

import "strings"

func withEditQueue(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	stamp := classes["agreements"]
	queue := RowSecurityTable{Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Surface: "content", Activated: true}
	queue.onePlan, queue.primaryKeyRead = stamp.onePlan, stamp.primaryKeyRead
	classes["doc_conditional_edit_queue"] = queue
	return classes
}

const editQueueKeysEndHead = `-- 20270103090000_key_fill_leaves_edit_queue.up.sql
--
-- No document passes its keys on to doc_conditional_edit_queue any more, and the key fill walks it no more. 20270103090001
-- drops the table. This file comes first, because it does not lock it.
--
-- The row of key_fills stays, as ended: a server of the release before adds a missing one again at each start, and the fill
-- would then never count as done. It gets both times, because the fill of that release passes over a step at once only
-- where the row has both.
insert into public.key_fills as fill (table_name, started_at, done_at)
  values ('doc_conditional_edit_queue', now(), now())
  on conflict (table_name) do update
    set started_at = coalesce(fill.started_at, excluded.started_at), done_at = coalesce(fill.done_at, excluded.done_at);
`

// RowSecurityEditQueueKeysEndSQL renders the function that passes a document's keys on, without doc_conditional_edit_queue.
func RowSecurityEditQueueKeysEndSQL() (string, error) {
	classes := contentNewestRegistry()
	artifacts, err := classes.propagateSQL("artifacts", activePropagationTables(classes))
	if err != nil {
		return "", err
	}
	function, _, _ := strings.Cut(artifacts, "create or replace trigger ")
	return editQueueKeysEndHead + function, nil
}
