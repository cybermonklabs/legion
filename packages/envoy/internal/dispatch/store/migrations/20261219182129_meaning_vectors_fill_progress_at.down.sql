-- 20261219182129_meaning_vectors_fill_progress_at.down.sql
--
-- Drops the trigger, its function and meaning_vectors_fill.progress_at. The server's builds before
-- and after the up file name no progress_at, so no image rollback is needed first; a reader of
-- progress_at outside the server finds the column gone.
drop trigger if exists meaning_vectors_fill_progress on public.meaning_vectors_fill;
drop function if exists public.meaning_vectors_fill_progress();
alter table public.meaning_vectors_fill drop column if exists progress_at;
