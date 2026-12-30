-- The step records are kept from sources that a writer may not see, so what keeps them runs as its owner.
--
-- PostgreSQL asks for EXECUTE on a trigger's function when the trigger is made, not when it fires. A login that bound one
-- of these functions to a table of its own before this migration would keep that trigger and its owner's rights, so the
-- migration refuses to run beside one. It cannot see a trigger that an open transaction has made.
set local lock_timeout = '500ms';
lock table public.workflow_nodes, public.workflow_step_order in share row exclusive mode;

revoke all on function public.workflow_step_group_changed(text, text, bigint) from public;
revoke all on function public.workflow_step_order_changed() from public;
revoke all on function public.workflow_sync_step(text) from public;
revoke all on function public.workflow_sync_step_node() from public;
revoke all on function public.workflow_sync_step_link() from public;
revoke all on function public.workflow_truncate_step_order() from public;

do $bindings$
declare
  foreign_triggers text;
begin
  select string_agg(format('%I on %I.%I, which %I owns, runs public.%I()',
           t.tgname, n.nspname, c.relname, pg_catalog.pg_get_userbyid(c.relowner), p.proname),
           '; ' order by n.nspname, c.relname, t.tgname)
    into foreign_triggers
    from pg_catalog.pg_trigger t
    join pg_catalog.pg_class c on c.oid = t.tgrelid
    join pg_catalog.pg_namespace n on n.oid = c.relnamespace
    join pg_catalog.pg_proc p on p.oid = t.tgfoid
   where t.tgfoid in ('public.workflow_step_order_changed()'::regprocedure, 'public.workflow_sync_step_link()'::regprocedure,
           'public.workflow_sync_step_node()'::regprocedure, 'public.workflow_truncate_step_order()'::regprocedure)
     and pg_catalog.pg_get_userbyid(c.relowner) <> current_user;
  if foreign_triggers is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a trigger on a table that %I does not own could change the workflow step records as %I: %s; remove each such trigger, then migrate again',
        current_user, current_user, foreign_triggers);
  end if;
end
$bindings$;

alter function public.workflow_step_group_changed(text, text, bigint) security definer;
alter function public.workflow_step_order_changed() security definer;
alter function public.workflow_sync_step(text) security definer;
alter function public.workflow_sync_step_node() security definer;
alter function public.workflow_sync_step_link() security definer;
alter function public.workflow_truncate_step_order() security definer;

-- Each new table gives dispatch_app these rights, and a policy admits a reader's write for an issue that they see.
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
revoke all on function public.workflow_sync_step(text) from public;

create or replace trigger workflow_step_order_changed
  after insert or delete or update of edge, id, issue, task, generation, started on public.workflow_step_order
  for each row execute function public.workflow_step_order_changed();
alter table public.workflow_step_order enable always trigger workflow_step_order_changed;

create or replace trigger workflow_step_node_update
  after update of kind, id, attributes, state, visibility on public.workflow_nodes
  for each row when ((old.kind = 'step' or new.kind = 'step') and
    ((old.kind, old.id, old.state, old.visibility) is distinct from (new.kind, new.id, new.state, new.visibility) or
      (old.attributes->'generation', old.attributes->'task', old.attributes->'started_at') is distinct from
      (new.attributes->'generation', new.attributes->'task', new.attributes->'started_at')))
  execute function public.workflow_sync_step_node();
alter table public.workflow_nodes enable always trigger workflow_step_node_update;
