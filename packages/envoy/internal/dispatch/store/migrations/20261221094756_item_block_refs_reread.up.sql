create function public.dispatch_reread_item_block_refs(cursor_key jsonb, batch_size integer,
  out written bigint, out last_key jsonb)
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  kinds text[];
  ids text[];
begin
  with batch as materialized (
    select b.artifact_id, b.block_id, b.to_kind, b.to_id, b.kind from public.block_refs b
    where b.to_kind in ('ask', 'ask_block', 'ask_part', 'comment', 'comment_block')
      and (cursor_key is null or (b.artifact_id, b.block_id, b.to_kind, b.to_id, b.kind) >
        ((cursor_key ->> 0)::uuid, cursor_key ->> 1, cursor_key ->> 2, cursor_key ->> 3, cursor_key ->> 4))
    order by b.artifact_id, b.block_id, b.to_kind, b.to_id, b.kind limit batch_size
  )
  select array_agg(b.to_kind), array_agg(b.to_id),
    (select jsonb_build_array(artifact_id, block_id, to_kind, to_id, kind) from batch
      order by artifact_id desc, block_id desc, to_kind desc, to_id desc, kind desc limit 1)
  into kinds, ids, last_key from batch b;
  if last_key is null then
    written := 0;
    return;
  end if;

  -- Read the targets in a new statement after a session placement's lock releases.
  perform public.dispatch_share_item_targets(kinds, ids);
  with batch as materialized (
    select b.artifact_id, b.block_id, b.to_kind, b.to_id, b.kind, b.target_project_key as stored,
      public.dispatch_project_of_item(b.to_kind, b.to_id) as target
    from public.block_refs b
    where b.to_kind in ('ask', 'ask_block', 'ask_part', 'comment', 'comment_block')
      and (cursor_key is null or (b.artifact_id, b.block_id, b.to_kind, b.to_id, b.kind) >
        ((cursor_key ->> 0)::uuid, cursor_key ->> 1, cursor_key ->> 2, cursor_key ->> 3, cursor_key ->> 4))
      and (b.artifact_id, b.block_id, b.to_kind, b.to_id, b.kind) <=
        ((last_key ->> 0)::uuid, last_key ->> 1, last_key ->> 2, last_key ->> 3, last_key ->> 4)
  ), changed as (
    update public.block_refs t set target_project_key = b.target from batch b
    where (t.artifact_id, t.block_id, t.to_kind, t.to_id, t.kind) = (b.artifact_id, b.block_id, b.to_kind, b.to_id, b.kind)
      and b.target is distinct from b.stored and t.target_project_key is not distinct from b.stored
    returning 1
  )
  select count(*) into written from changed;
end $$;
revoke execute on function public.dispatch_reread_item_block_refs(jsonb, integer) from public;
grant execute on function public.dispatch_reread_item_block_refs(jsonb, integer) to dispatch_app;
