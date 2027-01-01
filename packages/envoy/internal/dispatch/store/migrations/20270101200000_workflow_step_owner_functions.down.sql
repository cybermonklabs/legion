-- Run it after the down file of 20270101200200: under the policies of that file a request's write of a step fails with its
-- writer's own rights, or leaves the step's row wrong.
--
-- Locks: SHARE ROW EXCLUSIVE on workflow_nodes for the trigger, which stops its writes and no read until the commit. Run
-- the file again where the wait for it ends.
set local lock_timeout = '500ms';

grant insert, update, delete on public.workflow_step_order to dispatch_app, dispatch_open;

alter function public.workflow_truncate_step_order() security invoker;
alter function public.workflow_sync_step_link() security invoker;
alter function public.workflow_sync_step_node() security invoker;

create or replace function public.workflow_sync_step(p_id text) returns void
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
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

  insert into public.workflow_step_order as o (edge, id, issue, task, generation, started, writer_projects)
  select t.seq, p_id, t.to_id, coalesce(n.attributes->>'task', ''),
    coalesce((n.attributes->>'generation')::bigint, 0),
    coalesce(left(n.attributes->>'started_at', 19) ||
      rpad(split_part(split_part(n.attributes->>'started_at', '.', 2), 'Z', 1), 9, '0'), ''),
    public.workflow_step_writer_projects(n.made_by)
  from public.workflow_nodes n
  join public.workflow_tuples t on t.from_kind = n.kind and t.from_id = n.id
  where n.kind = 'step' and n.id = p_id and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted
  on conflict (edge) do update set id = excluded.id, issue = excluded.issue, task = excluded.task,
    generation = excluded.generation, started = excluded.started, writer_projects = excluded.writer_projects
  where (o.id, o.issue, o.task, o.generation, o.started, o.writer_projects) is distinct from
    (excluded.id, excluded.issue, excluded.task, excluded.generation, excluded.started, excluded.writer_projects);
end
$$;

grant execute on function public.workflow_sync_step(text) to public;

create or replace trigger workflow_step_node_update after update of kind, id, attributes, made_by on public.workflow_nodes
  for each row when ((old.kind = 'step' or new.kind = 'step') and
    ((old.kind, old.id, old.made_by) is distinct from (new.kind, new.id, new.made_by) or
      (old.attributes->'generation', old.attributes->'task', old.attributes->'started_at') is distinct from
      (new.attributes->'generation', new.attributes->'task', new.attributes->'started_at')))
  execute function public.workflow_sync_step_node();
alter table public.workflow_nodes enable always trigger workflow_step_node_update;

delete from public.schema_migrations where version = 20270101200000;
