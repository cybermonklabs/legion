-- 20270102085500_text_editions_mark_backlink_counts.down.sql — an operator runs this by hand. No release asks for it: an
-- image rollback needs no down file, since the build before counts by its own triggers.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop trigger if exists backlink_mark_text_editions_insert on public.text_editions;
drop trigger if exists backlink_mark_text_editions_update on public.text_editions;
drop trigger if exists backlink_mark_text_editions_delete on public.text_editions;
drop trigger if exists backlink_mark_text_editions_truncate on public.text_editions;
drop function if exists public.backlink_mark_text_editions();
delete from schema_migrations where version = 20270102085500;
