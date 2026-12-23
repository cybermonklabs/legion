create function public.dispatch_reread_item_write_suggestions(cursor_id uuid, batch_size integer,
  out written bigint, out last_id uuid)
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  ids uuid[];
  kinds text[];
  items text[];
begin
  select array_agg(b.id order by b.id) into ids
  from (
    select w.id from public.write_suggestions w where (cursor_id is null or w.id > cursor_id)
      and (w.source_ask_id is not null or w.suggested_kind in ('ask', 'ask_block', 'ask_part', 'comment', 'comment_block'))
    order by w.id limit batch_size
  ) b;
  if ids is null then
    written := 0;
    return;
  end if;
  select array_agg(k.kind), array_agg(k.item) into kinds, items
  from public.write_suggestions w
  cross join lateral (values (w.suggested_kind, w.suggested_id), ('document', w.source_artifact_id::text),
    ('ask', w.source_ask_id::text)) as k(kind, item)
  where w.id = any(ids) and k.item is not null;
  perform public.dispatch_share_item_targets(coalesce(kinds, '{}'), coalesce(items, '{}'));

  with batch as materialized (
    select w.id, w.project_key as stored_project, w.target_project_key as stored_target,
      public.dispatch_project_of_suggestion_source(w.source_issue_key, w.source_artifact_id, w.source_ask_id) as project_key,
      public.dispatch_project_of_item(w.suggested_kind, w.suggested_id) as target_project_key
    from public.write_suggestions w where w.id = any(ids)
  ), changed as (
    update public.write_suggestions t set project_key = b.project_key, target_project_key = b.target_project_key
    from batch b where t.id = b.id
      and (b.project_key, b.target_project_key) is distinct from (b.stored_project, b.stored_target)
      and (t.project_key, t.target_project_key) is not distinct from (b.stored_project, b.stored_target)
    returning 1
  )
  select count(*) into written from changed;
  last_id := ids[cardinality(ids)];
end $$;
revoke execute on function public.dispatch_reread_item_write_suggestions(uuid, integer) from public;
grant execute on function public.dispatch_reread_item_write_suggestions(uuid, integer) to dispatch_app;
