drop trigger if exists backlink_mark_text_links_insert on public.text_links;
drop trigger if exists backlink_mark_text_links_update on public.text_links;
drop trigger if exists backlink_mark_text_links_delete on public.text_links;
drop trigger if exists backlink_mark_text_links_truncate on public.text_links;
drop function if exists public.backlink_mark_text_links();
