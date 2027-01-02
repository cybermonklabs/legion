-- Drops refs_grammar_owed, which no server reads or writes. Each row that it took stands in refs_forms_owed too.
--
-- No .down.sql: no release at or above the rollback floor reads or writes this table.
set local lock_timeout = '1s';
-- legion-envoy-vNEXT stopped using refs_grammar_owed.
-- squawk-ignore ban-drop-table
drop table public.refs_grammar_owed;
