-- Leaves the links that stand. Run it only once no process serves a build that reads them.
set local lock_timeout = '500ms';
drop trigger comment_thread_follows_link on public.comment_thread_follows;
drop function public.comment_thread_follows_link();
drop function public.link_comment_thread_follow(uuid, text);
drop function public.comment_thread_follow_linked(public.comment_thread_follows);
