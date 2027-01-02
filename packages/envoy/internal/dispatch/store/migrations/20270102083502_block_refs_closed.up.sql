-- 20270102065002_block_refs_closed.up.sql: block_refs takes no new value.
--
-- Its triggers go with it: nothing counts, queues or copies a link from here any more, since text_links holds it. A change
-- of the access columns still passes.
set local lock_timeout = '500ms';

drop trigger backlink_mark_block_refs_insert on public.block_refs;
drop trigger backlink_mark_block_refs_update on public.block_refs;
drop trigger backlink_mark_block_refs_delete on public.block_refs;
drop trigger backlink_mark_block_refs_truncate on public.block_refs;
drop trigger block_refs_decisions_forms_owed_insert on public.block_refs;
drop trigger block_refs_refs_forms_owed_delete on public.block_refs;
drop trigger text_links_follow_insert on public.block_refs;
drop trigger text_links_follow_update on public.block_refs;
drop trigger text_links_follow_delete on public.block_refs;
drop function public.backlink_mark_block_refs();
drop function public.refs_decisions_forms_owe_inserted_block_refs();
drop function public.refs_forms_owe_deleted_block_refs();

create trigger old_links_closed before insert or update of
    artifact_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq, created_version, to_types, node_kind, node_address
  on public.block_refs for each row execute function public.old_links_closed();
alter table public.block_refs enable always trigger old_links_closed;
