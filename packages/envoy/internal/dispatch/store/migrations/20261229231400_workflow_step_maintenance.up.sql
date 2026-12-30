-- The step records are kept from sources that a writer may not see, so what keeps them runs as its owner.
-- 20261229060000_trigger_functions_closed takes EXECUTE on the three trigger functions from PUBLIC, and
-- 20261229060001_check_scope_trigger_owners refuses to run beside a trigger that another login has bound to one of them.
set local lock_timeout = '500ms';

revoke all on function public.workflow_sync_step(text) from public;

alter function public.workflow_sync_step_node() security definer;
alter function public.workflow_sync_step_link() security definer;
alter function public.workflow_truncate_step_order() security definer;

-- Each new table and view gives dispatch_app these rights, and a policy admits a reader's write for an issue that they see.
revoke insert, update, delete on public.workflow_step_order, public.workflow_step_groups, public.workflow_step_counts
  from dispatch_app;

create or replace function public.workflow_sync_step(p_id text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
begin
  select state, visibility into held from public.workflow_nodes
  where kind = 'step' and id = p_id for no key update;
  if not found then
    delete from public.workflow_step_order where id = p_id collate "C";
    return;
  end if;

  if held.state = 'gone' or held.visibility <> 'project' then
    raise exception 'workflow step % must be live with project visibility', p_id using errcode = '23514';
  end if;
  if (select count(*) from public.workflow_tuples where from_kind = 'step' and from_id = p_id
      and kind = 'part_of' and to_kind = 'issue' and asserted) > 1 then
    raise exception 'workflow step % has more than one asserted issue placement', p_id using errcode = '23514';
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

create or replace trigger workflow_step_node_update
  after update of kind, id, attributes, state, visibility on public.workflow_nodes
  for each row when ((old.kind = 'step' or new.kind = 'step') and
    ((old.kind, old.id, old.state, old.visibility) is distinct from (new.kind, new.id, new.state, new.visibility) or
      (old.attributes->'generation', old.attributes->'task', old.attributes->'started_at') is distinct from
      (new.attributes->'generation', new.attributes->'task', new.attributes->'started_at')))
  execute function public.workflow_sync_step_node();
alter table public.workflow_nodes enable always trigger workflow_step_node_update;
