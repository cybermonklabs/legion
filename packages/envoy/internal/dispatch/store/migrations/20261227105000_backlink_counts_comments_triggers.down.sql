set local lock_timeout = '500ms';
drop trigger backlink_mark_comments_update on public.comments;
drop trigger backlink_mark_comments_delete on public.comments;
drop trigger backlink_mark_comments_truncate on public.comments;
drop function public.backlink_mark_comments();
