-- Roll the image back past the release that introduced these tables before dropping them.
-- Every boot of that release reads them, so the last statement deletes the migration's version
-- row: the next upgrade applies the migration again, and its fill starts over from the first
-- version, passing each version that already holds its value.
drop table if exists public.task_run_starts_fill_unreadable;
drop table if exists public.task_run_starts_fill_documents;
drop table if exists public.task_run_starts_fill;
delete from schema_migrations where version = 20261227170753;
