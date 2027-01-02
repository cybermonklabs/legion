-- Drops refs_one_source_seed_cursor, which no server reads or writes. 20270101050002 owed each text that the seed had not reached in refs_forms_owed.
--
-- No .down.sql: no release at or above the rollback floor reads or writes this table.
set local lock_timeout = '1s';
-- legion-envoy-vNEXT stopped using refs_one_source_seed_cursor.
-- squawk-ignore ban-drop-table
drop table public.refs_one_source_seed_cursor;
