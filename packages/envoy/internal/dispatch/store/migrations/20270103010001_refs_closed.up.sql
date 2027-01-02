-- 20270103010001_refs_closed.up.sql: refs takes no new value.
--
-- Its triggers go with it: nothing counts, queues or copies a link from here any more, since text_links holds it. A change
-- of the access columns still passes.
set local lock_timeout = '500ms';

drop trigger backlink_mark_refs_insert on public.refs;
drop trigger backlink_mark_refs_update on public.refs;
drop trigger backlink_mark_refs_delete on public.refs;
drop trigger backlink_mark_refs_truncate on public.refs;
drop trigger refs_excerpts_owed_notify on public.refs;
drop trigger refs_forms_owed_delete on public.refs;
drop trigger text_links_follow_insert on public.refs;
drop trigger text_links_follow_update on public.refs;
drop trigger text_links_follow_delete on public.refs;
drop function public.backlink_mark_refs();
drop function public.refs_excerpts_owed_notify();
drop function public.refs_forms_owe_deleted();

create trigger old_links_closed before insert or update of
    from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version
  on public.refs for each row execute function public.old_links_closed();
alter table public.refs enable always trigger old_links_closed;
