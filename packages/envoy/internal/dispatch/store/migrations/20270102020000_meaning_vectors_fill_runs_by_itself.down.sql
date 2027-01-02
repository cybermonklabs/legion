-- 20270102020000_meaning_vectors_fill_runs_by_itself.down.sql
--
-- The rollback an operator runs by hand. The release before runs the fill as the up file left it, so this only deletes the
-- migration's version row. To hold the fill, run update meaning_vectors_fill set paused = true;.
delete from public.schema_migrations where version = 20270102020000;
