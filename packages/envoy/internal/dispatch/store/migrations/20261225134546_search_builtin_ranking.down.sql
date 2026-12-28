-- Roll the image back past the release that introduced this table before dropping it.
-- Every boot of that release needs the table, so the last statement deletes the migration's version
-- row: the next upgrade applies the migration again.
drop table if exists public.search_builtin_ranking;
delete from schema_migrations where version = 20261225134546;
