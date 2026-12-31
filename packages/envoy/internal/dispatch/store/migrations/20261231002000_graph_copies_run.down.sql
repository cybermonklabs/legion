-- 20261231002000_graph_copies_run.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as. It loses the record of
-- the run that deletes the copies in graph_tuples: a later run then compares with what it finds at
-- its own first start. The last statement deletes the migration's version row, so the next boot of a
-- release that carries it applies it again.
set local lock_timeout = '500ms';
drop table if exists public.graph_copies_run;
delete from schema_migrations where version = 20261231002000;
