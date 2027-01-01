//go:build testhooks

package store

import "strings"

const keyFillLeavesHead = `-- 20270101142001_key_fill_leaves_two_tables.up.sql
--
-- The key fill walks doc_conditional_edit_queue and project_role_holder_marks no more, and an update of a document passes
-- its keys on to doc_conditional_edit_queue no more. The files after this one drop both tables. This file comes first,
-- because it locks neither.
--
-- The rows of key_fills stay, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done.
insert into public.key_fills (table_name, done_at)
  values ('doc_conditional_edit_queue', now()), ('project_role_holder_marks', now())
  on conflict (table_name) do update set done_at = excluded.done_at where key_fills.done_at is null;
`

// RowSecurityKeyFillLeavesSQL takes two tables off the key fill, and renders the propagation of artifacts without the one
// of them that took keys from it. The trigger stays as 20270101125500_insert_pass made it.
func RowSecurityKeyFillLeavesSQL() (string, error) {
	classes := contentNewestRegistry()
	sql, err := classes.propagateSQL("artifacts", activePropagationTables(classes))
	function, _, _ := strings.Cut(sql, "create or replace trigger ")
	return keyFillLeavesHead + function, err
}
