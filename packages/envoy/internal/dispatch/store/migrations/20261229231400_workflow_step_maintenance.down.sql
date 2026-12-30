set local lock_timeout = '500ms';
lock table public.workflow_nodes, public.workflow_step_order in share row exclusive mode nowait;

create or replace trigger workflow_step_node_update after update of kind, id, attributes on public.workflow_nodes
  for each row when ((old.kind = 'step' or new.kind = 'step') and
    ((old.kind, old.id) is distinct from (new.kind, new.id) or
      (old.attributes->'generation', old.attributes->'task', old.attributes->'started_at') is distinct from
      (new.attributes->'generation', new.attributes->'task', new.attributes->'started_at')))
  execute function public.workflow_sync_step_node();
alter table public.workflow_nodes enable always trigger workflow_step_node_update;

create or replace trigger workflow_step_order_changed after insert or update or delete on public.workflow_step_order
  for each row execute function public.workflow_step_order_changed();
alter table public.workflow_step_order enable always trigger workflow_step_order_changed;

create or replace function public.workflow_sync_step(p_id text) returns void
language plpgsql security invoker set search_path = pg_catalog, public, pg_temp as $$
begin
  perform 1 from public.workflow_nodes where kind = 'step' and id = p_id for no key update;
  if not found then
    delete from public.workflow_step_order where id = p_id collate "C";
    return;
  end if;

  delete from public.workflow_step_order o where o.id = p_id collate "C" and not exists (
    select 1 from public.workflow_tuples t where t.seq = o.edge and t.from_kind = 'step' and t.from_id = p_id
      and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted
  );

  insert into public.workflow_step_order as o (edge, id, issue, task, generation, started)
  select t.seq, p_id, t.to_id, coalesce(n.attributes->>'task', ''),
    coalesce((n.attributes->>'generation')::bigint, 0),
    coalesce(left(n.attributes->>'started_at', 19) ||
      rpad(split_part(split_part(n.attributes->>'started_at', '.', 2), 'Z', 1), 9, '0'), '')
  from public.workflow_nodes n
  join public.workflow_tuples t on t.from_kind = n.kind and t.from_id = n.id
  where n.kind = 'step' and n.id = p_id and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted
  on conflict (edge) do update set id = excluded.id, issue = excluded.issue, task = excluded.task,
    generation = excluded.generation, started = excluded.started
  where (o.id, o.issue, o.task, o.generation, o.started) is distinct from
    (excluded.id, excluded.issue, excluded.task, excluded.generation, excluded.started);
end
$$;
grant execute on function public.workflow_sync_step(text) to public;

grant insert, update, delete on public.workflow_step_order, public.workflow_step_groups, public.workflow_step_counts
  to dispatch_app;

alter function public.workflow_truncate_step_order() security invoker;
grant execute on function public.workflow_truncate_step_order() to public;
alter function public.workflow_sync_step_link() security invoker;
grant execute on function public.workflow_sync_step_link() to public;
alter function public.workflow_sync_step_node() security invoker;
grant execute on function public.workflow_sync_step_node() to public;
alter function public.workflow_step_order_changed() security invoker;
grant execute on function public.workflow_step_order_changed() to public;
alter function public.workflow_step_group_changed(text, text, bigint) security invoker;
grant execute on function public.workflow_step_group_changed(text, text, bigint) to public;
