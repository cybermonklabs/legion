-- Drops refs_decisions_forms_seed_owed, which no server reads or writes. 20270101050002 copied what waited in it into refs_forms_owed.
--
-- No .down.sql: no release at or above the rollback floor reads or writes this table.
set local lock_timeout = '1s';
-- legion-envoy-vNEXT stopped using refs_decisions_forms_seed_owed.
-- squawk-ignore ban-drop-table
drop table public.refs_decisions_forms_seed_owed;
