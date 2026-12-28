-- Roll the image back past the release that introduced this table before dropping it.
-- Every boot of that release reads it, so the last statement deletes the migration's version
-- row: the next upgrade applies the migration again, and its fill reads again each version whose
-- text or tasks it could not read.
drop table if exists public.task_run_starts_fill_unreadable;
delete from schema_migrations where version = 20261227170753;
