-- 20270102080003_text_links_back_decided.up.sql — block_refs follows the facts that say who decided.
--
-- text_links leaves out who decided a decision, since no text says that. This release states it in the graph
-- alone. The release before reads it from block_refs too, so each such fact writes or deletes its row there.
--
-- It runs at the commit, because the release before writes the row itself in the same transaction as the fact. Then
-- nothing is left to do. 20270102080002_text_links_back.up.sql says what the two settings are for.
--
-- A rollback is an image rollback.
set local lock_timeout = '500ms';

create function public.text_links_back_decided() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  mirrored constant text := coalesce(current_setting('dispatch.copy_mirrors', true), '');
  queued constant text := coalesce(current_setting('dispatch.text_links_queued', true), '');
  document uuid;
  address text;
  newest_version integer;
  fact record;
begin
  select a.id, a.ref_key, v.number into document, address, newest_version
  from public.artifacts a cross join lateral (
    select v.number from public.artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1
  ) v
  where a.ref_key = split_part(new.from_id, '#', 1);
  if document is null then
    return null;
  end if;
  select g.at, g.legacy_source_seq, g.asserted into fact from public.graph_tuples g
  where g.from_kind = new.from_kind and g.from_id = new.from_id and g.kind = new.kind and g.to_kind = new.to_kind and g.to_id = new.to_id
    and g.to_kind <> 'value' and g.kind <> 'delivered_to'
  order by g.seq desc limit 1;
  perform set_config('dispatch.copy_mirrors', 'on', true), set_config('dispatch.text_links_queued', queued || ',artifact ' || document || ',', true);
  if fact.asserted then
    insert into public.block_refs as held
      (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, created_version, created_at, source_seq)
    values (document, substr(new.from_id, length(address) + 2), new.from_id, new.from_kind, new.from_id, new.to_kind, new.to_id, new.kind,
      newest_version, fact.at, fact.legacy_source_seq)
    on conflict (artifact_id, block_id, to_kind, to_id, kind) do update set created_at = excluded.created_at, source_seq = excluded.source_seq
    where (held.created_at, held.source_seq) is distinct from (excluded.created_at, excluded.source_seq);
  else
    delete from public.block_refs r
    where r.artifact_id = document and r.block_id = substr(new.from_id, length(address) + 2)
      and r.to_kind = new.to_kind and r.to_id = new.to_id and r.kind = new.kind;
  end if;
  perform set_config('dispatch.copy_mirrors', mirrored, true), set_config('dispatch.text_links_queued', queued, true);
  return null;
end;
$$;

revoke execute on function public.text_links_back_decided() from public;

create constraint trigger text_links_back_decided
  after insert on public.graph_tuples deferrable initially deferred for each row
  when (new.kind = 'decided_by' and new.from_kind = 'block' and coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on')
  execute function public.text_links_back_decided();
