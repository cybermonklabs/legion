-- 20270102083511_text_links_back_gone.up.sql: a write of text_links is carried nowhere.
--
-- 20270102083500_old_link_tables_closed.up.sql ended the copying. These are its last triggers and functions.
set local lock_timeout = '500ms';

drop trigger text_links_back_insert on public.text_links;
drop trigger text_links_back_update on public.text_links;
drop trigger text_links_back_delete on public.text_links;
drop function public.text_links_back();
drop function public.text_links_follow_row();
drop function public.text_link_old_kind(text, text);
