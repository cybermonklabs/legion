-- 20270102083004_text_editions_follow_post_body_history_once.down.sql — an operator runs this by hand, before the down file of text_editions_to_old. No release
-- asks for it: an image rollback needs no down file.
--
-- The trigger follows each write of post_body_history again.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop trigger if exists text_editions_follow_once on public.post_body_history;
alter table public.post_body_history enable always trigger text_editions_follow;
delete from schema_migrations where version = 20270102083004;
