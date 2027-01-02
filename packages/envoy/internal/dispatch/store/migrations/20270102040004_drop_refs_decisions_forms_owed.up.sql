-- Drops refs_decisions_forms_owed, which no server reads or writes. 20270101050002 copied what waited in it into refs_forms_owed.
--
-- No .down.sql: no release at or above the rollback floor reads or writes this table.
set local lock_timeout = '1s';
-- legion-envoy-vNEXT stopped using refs_decisions_forms_owed.
-- squawk-ignore ban-drop-table
drop table public.refs_decisions_forms_owed;

-- No trigger runs this function since 20270101050004.
-- squawk-ignore ban-drop-function
drop function public.refs_decisions_forms_owe_inserted_comment_block_refs();
