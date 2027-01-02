-- 20270102060006_window_repair_tables_gone.up.sql: the two tables of the one-time repair of search windows go, with the
-- function of their triggers, and so does search_upkeep_kept_triggers_stand(), which answers false on every database.
--
-- No .down.sql: no release at or above the rollback floor reads or writes these tables, or calls that function.
set local lock_timeout = '1s';

lock table public.embedding_window_membership_owed, public.embedding_window_membership_repair in access exclusive mode nowait;

-- squawk-ignore ban-drop-table
drop table public.embedding_window_membership_owed;

-- squawk-ignore ban-drop-table
drop table public.embedding_window_membership_repair;

-- squawk-ignore ban-drop-function
drop function public.embedding_window_membership_guard();

-- squawk-ignore ban-drop-function
drop function public.search_upkeep_kept_triggers_stand();
