-- Leaves the links that stand. Run it only once no process serves a build that reads them. Such a build needs the trigger, so the
-- version goes too: the next start of the build then makes the trigger again, and links each row that changed meanwhile.
set local lock_timeout = '500ms';
drop trigger comment_thread_follows_link on public.comment_thread_follows;
drop function public.comment_thread_follows_link();
drop function public.link_comment_thread_follow(uuid, text);
drop function public.comment_thread_follow_linked(public.comment_thread_follows);
delete from public.schema_migrations where version = 20270101041500;
