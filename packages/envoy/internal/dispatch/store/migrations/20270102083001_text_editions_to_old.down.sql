-- 20270102083001_text_editions_to_old.down.sql — an operator runs this by hand, once no server of this release runs. No release
-- asks for it: an image rollback needs no down file.
--
-- A write of text_editions after this leaves the old tables as they are, so the release before would miss it.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop function if exists public.text_editions_follow(text, uuid, boolean);
alter function public.text_editions_follow_rows(text, uuid, boolean) rename to text_editions_follow;
drop trigger if exists text_editions_keys_to_old on public.text_editions;
drop function if exists public.text_editions_keys_to_old();
drop trigger if exists text_editions_to_old on public.text_editions;
drop function if exists public.text_editions_to_old();
drop function if exists public.text_editions_to_ask_blocks(public.text_editions);
drop function if exists public.text_editions_to_comment_blocks(public.text_editions);
drop function if exists public.text_editions_close_ask(uuid, text[], text);
revoke execute on function public.text_editions_ask_event(jsonb) from dispatch_app;
drop function if exists public.text_editions_open(text, uuid);
drop function if exists public.text_editions_next_correction();
delete from schema_migrations where version = 20270102083001;
