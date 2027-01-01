-- The functions that keep workflow_step_order run as its owner. So a write of a step keeps the step's row also where its
-- writer may not read a row that it is made from, and no request needs a right to write the table. Every server writes the
-- table through these functions alone, also one of the release before.
--
-- workflow_sync_step(text) also refuses a step that is gone or whose visibility is not project, and a step with more than
-- one asserted placement, because the row rule of the table reads a step by the one issue that it stands under. The
-- refusal undoes the write that asked for it. No server writes such a step. The update trigger looks at a node's state and
-- visibility too, so that it refuses at the write that changes them.
--
-- It comes before the policies of the table, because a request's write of a step runs these functions.
-- workflow_step_writer_projects(jsonb) and unfilled_step_writer_projects(text) stay open, because a request's statements
-- call them.
--
-- The three looks for a role's right, an open transaction's trigger and a trigger on another role's table are those of
-- 20261230112931_search_upkeep_function_owners. They come first, so that the file changes nothing beside what one of them
-- finds. The newest baseline takes EXECUTE on the three trigger functions from PUBLIC.
--
-- Locks: SHARE ROW EXCLUSIVE on workflow_nodes for the trigger, which stops its writes and no read until the commit. It
-- comes last, so that the lock is held for the shortest time, and after lock_timeout the runner tries again.

do $bindings$
declare
  open_rights text;
  unfinished text;
  foreign_triggers text;
begin
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('this migration needs read committed: under %s it would miss a trigger that is committed while it runs',
        current_setting('transaction_isolation'));
  end if;

  select string_agg(format('%s may execute public.%I()',
           case held.grantee when 0 then 'PUBLIC' else held.grantee::regrole::text end, p.proname),
           '; ' order by p.proname, held.grantee)
    into open_rights
    from pg_catalog.pg_proc p
    cross join lateral pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) held
   where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype
     and held.privilege_type = 'EXECUTE' and held.grantee <> p.proowner
     and (held.grantee <> 0 or p.proname in (
       'workflow_sync_step_link', 'workflow_sync_step_node', 'workflow_truncate_step_order'));
  if open_rights is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a role that may execute a trigger function can make a trigger that runs the role''s own code as %I: %s; revoke each such right, then migrate again',
        current_user, open_rights);
  end if;

  select string_agg(format('%s holds a lock on table %s',
           case when session.pid is not null then format('process %s of %s', session.pid, quote_ident(session.usename))
             when prepared.gid is not null then format('the prepared transaction %L of %s', prepared.gid, quote_ident(prepared.owner))
             else 'an unknown transaction' end,
           held.relation::regclass), '; ' order by held.pid, held.virtualtransaction, held.relation)
    into unfinished
    from pg_catalog.pg_locks held
    left join pg_catalog.pg_class locked on locked.oid = held.relation
    left join pg_catalog.pg_stat_activity session on session.pid = held.pid
    left join lateral (
      select p.gid, p.owner from pg_catalog.pg_prepared_xacts p
        join pg_catalog.pg_locks own on own.locktype = 'transactionid' and own.transactionid = p.transaction
       where held.pid is null and own.virtualtransaction = held.virtualtransaction) prepared on true
   where held.locktype = 'relation' and held.mode = 'ShareRowExclusiveLock' and held.granted
     and held.database = (select oid from pg_catalog.pg_database where datname = current_database())
     and held.pid is distinct from pg_backend_pid()
     and pg_catalog.pg_get_userbyid(locked.relowner) is distinct from current_user;
  if unfinished is not null then
    raise exception using errcode = 'lock_not_available',
      message = format('an open transaction can have made a trigger that would run its owner''s code as %I: %s; if one does not end by itself, end its session or roll the prepared transaction back, then migrate again',
        current_user, unfinished);
  end if;

  select string_agg(format('%I on %I.%I, which %I owns, runs public.%I()',
           t.tgname, n.nspname, c.relname, pg_catalog.pg_get_userbyid(c.relowner), p.proname),
           '; ' order by n.nspname, c.relname, t.tgname)
    into foreign_triggers
    from pg_catalog.pg_trigger t
    join pg_catalog.pg_class c on c.oid = t.tgrelid
    join pg_catalog.pg_namespace n on n.oid = c.relnamespace
    join pg_catalog.pg_proc p on p.oid = t.tgfoid
   where p.pronamespace = 'public'::regnamespace and pg_catalog.pg_get_userbyid(c.relowner) <> current_user;
  if foreign_triggers is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a trigger on a table that %I does not own could run its owner''s code as %I: %s; remove each such trigger, then migrate again',
        current_user, current_user, foreign_triggers);
  end if;
end
$bindings$;

set local lock_timeout = '500ms';

revoke execute on function public.workflow_sync_step(text) from public;

create or replace function public.workflow_sync_step(p_id text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
begin
  select state, visibility into held from public.workflow_nodes where kind = 'step' and id = p_id for no key update;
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

alter function public.workflow_sync_step_node() security definer;
alter function public.workflow_sync_step_link() security definer;
alter function public.workflow_truncate_step_order() security definer;

revoke insert, update, delete on public.workflow_step_order from dispatch_app;

create or replace trigger workflow_step_node_update
  after update of kind, id, attributes, made_by, state, visibility on public.workflow_nodes
  for each row when ((old.kind = 'step' or new.kind = 'step') and
    ((old.kind, old.id, old.made_by, old.state, old.visibility) is distinct from
      (new.kind, new.id, new.made_by, new.state, new.visibility) or
      (old.attributes->'generation', old.attributes->'task', old.attributes->'started_at') is distinct from
      (new.attributes->'generation', new.attributes->'task', new.attributes->'started_at')))
  execute function public.workflow_sync_step_node();
alter table public.workflow_nodes enable always trigger workflow_step_node_update;
