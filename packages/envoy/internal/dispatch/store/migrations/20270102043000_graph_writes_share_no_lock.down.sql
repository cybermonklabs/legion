-- 20270102043000_graph_writes_share_no_lock.down.sql
--
-- Gives the five functions back their lock of the whole deployment and the reader floor its read of the stored plans,
-- at an insert alone.

set local lock_timeout = '3s';

create or replace function public.qualified_need_reader_floor() RETURNS trigger
    LANGUAGE plpgsql
    SET lock_timeout TO '5s'
    AS $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  if exists (
    select
    from public.workflow_nodes node
    cross join lateral pg_catalog.jsonb_array_elements(
      case when pg_catalog.jsonb_typeof(node.attributes -> 'tasks') = 'array'
        then node.attributes -> 'tasks' else '[]'::pg_catalog.jsonb end) as task (body)
    cross join lateral pg_catalog.jsonb_array_elements(
      case when pg_catalog.jsonb_typeof(task.body -> 'qualified_needs') = 'array'
        then task.body -> 'qualified_needs' else '[]'::pg_catalog.jsonb end) as need (body)
    where node.kind = 'plan'
      and (need.body ->> 'issue') is distinct from (node.attributes ->> 'issue')
  ) then
    raise exception using
      errcode = 'check_violation',
      message = pg_catalog.format('%s refuses a process at block schema %s, below the qualified-need floor 25: a stored plan needs work of another issue, which a build below block schema 25 does not read; use a build at block schema 25 or later (the qualified-need floor in docs/site/src/content/docs/dispatch/server/processes.md)', tg_table_name, new.schema_version);
  end if;
  return new;
end $$;

create or replace trigger server_processes_qualified_need_reader_floor
    before insert on public.server_processes
    for each row when (new.schema_version < 25) execute function public.qualified_need_reader_floor();

create or replace function public.qualified_need_track_legacy_instance() RETURNS trigger
    LANGUAGE plpgsql
    SET lock_timeout TO '5s'
    AS $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  if exists (select from public.qualified_need_activation where fence is not null) then
    raise exception using errcode = 'check_violation',
      message = pg_catalog.format('%s refuses a process at block schema %s, below the qualified-need floor 25: the qualified-need rollout is fenced; use a build at block schema 25 or later', tg_table_name, new.schema_version);
  end if;
  insert into public.qualified_need_legacy_instances (instance) values (new.instance) on conflict do nothing;
  return new;
end $$;

create or replace function public.begin_qualified_need_activation(fence_token uuid) RETURNS uuid[]
    LANGUAGE plpgsql
    SET lock_timeout TO '5s'
    AS $$
declare known uuid[];
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  if fence_token is null or not exists (
    select from public.server_processes
    where schema_version >= 25 and heartbeat_at > pg_catalog.clock_timestamp() - interval '15 seconds'
  ) then
    return null;
  end if;
  update public.qualified_need_activation set fence = fence_token
  where activated_at is null and (fence is null or fence = fence_token);
  if not found then
    return null;
  end if;
  select coalesce(pg_catalog.array_agg(instance order by instance), array[]::uuid[])
    into known from public.qualified_need_legacy_instances;
  return known;
end $$;

create or replace function public.finish_qualified_need_activation(fence_token uuid, departed uuid[]) RETURNS boolean
    LANGUAGE plpgsql
    SET lock_timeout TO '5s'
    AS $$
declare known uuid[];
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  select coalesce(pg_catalog.array_agg(instance order by instance), array[]::uuid[])
    into known from public.qualified_need_legacy_instances;
  if fence_token is null or departed is null or not (departed @> known and known @> departed)
      or exists (select from public.server_processes where schema_version < 25
                 and heartbeat_at > pg_catalog.clock_timestamp() - interval '15 seconds') then
    return false;
  end if;
  update public.qualified_need_activation set activated_at = coalesce(activated_at, pg_catalog.clock_timestamp())
  where fence = fence_token;
  return found;
end $$;

create or replace function public.cancel_qualified_need_activation(fence_token uuid) RETURNS boolean
    LANGUAGE plpgsql
    SET lock_timeout TO '5s'
    AS $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  update public.qualified_need_activation set fence = null where fence = fence_token and activated_at is null;
  return found;
end $$;
