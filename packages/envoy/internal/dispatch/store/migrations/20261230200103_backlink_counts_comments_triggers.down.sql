-- The rollback an operator runs by hand: comments takes back no marking trigger, as before
-- 20261230200103, which a build of the release before this one, whose count reads no comment, needs
-- none of.
set local lock_timeout = '500ms';
drop trigger backlink_mark_comments_insert on public.comments;
drop trigger backlink_mark_comments_update on public.comments;
drop trigger backlink_mark_comments_delete on public.comments;
drop trigger backlink_mark_comments_truncate on public.comments;
drop function public.backlink_mark_comments();
delete from public.schema_migrations where version = 20261230200103;
