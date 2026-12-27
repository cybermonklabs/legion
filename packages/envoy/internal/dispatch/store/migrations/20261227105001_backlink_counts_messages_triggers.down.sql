set local lock_timeout = '500ms';
drop trigger backlink_mark_messages_update on public.messages;
drop trigger backlink_mark_messages_delete on public.messages;
drop trigger backlink_mark_messages_truncate on public.messages;
drop function public.backlink_mark_messages();
