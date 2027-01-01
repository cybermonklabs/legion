-- The registry prunes stale rows without stopping their processes. Keep the identities that
-- could still serve below the floor until the deployment owner certifies their departure.
create table public.qualified_need_legacy_instances (
  instance uuid primary key
);

create table public.qualified_need_activation (
  singleton boolean primary key default true check (singleton),
  fence uuid,
  activated_at timestamptz,
  check (activated_at is null or fence is not null)
);

insert into public.qualified_need_activation default values;

lock table public.server_processes in share row exclusive mode;
insert into public.qualified_need_legacy_instances (instance)
select instance from public.server_processes where schema_version < 25;

create function public.qualified_need_track_legacy_instance() returns trigger
language plpgsql
set lock_timeout = '5s'
as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  if exists (select from public.qualified_need_activation where fence is not null) then
    raise exception using errcode = 'check_violation',
      message = pg_catalog.format('%s refuses a process at block schema %s, below the qualified-need floor 25: the qualified-need rollout is fenced; use a build at block schema 25 or later', tg_table_name, new.schema_version);
  end if;
  insert into public.qualified_need_legacy_instances (instance) values (new.instance) on conflict do nothing;
  return new;
end $$;

create trigger server_processes_qualified_need_sealed_floor before insert or update of schema_version on public.server_processes
  for each row when (new.schema_version < 25) execute function public.qualified_need_track_legacy_instance();

-- The deployer checks its complete serving set and that a compatible replica answers before
-- fencing. Once the fence commits no new incompatible process can register. The returned IDs
-- include already-pruned rows. The deployer must also account for processes pruned before this
-- migration, which the database cannot enumerate.
create function public.begin_qualified_need_activation(fence_token uuid) returns uuid[]
language plpgsql
set lock_timeout = '5s'
as $$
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

-- departed is the deployer's assertion after it positively verified termination or fencing for
-- every incompatible writer in its complete inventory. Registry absence is not that proof.
create function public.finish_qualified_need_activation(fence_token uuid, departed uuid[]) returns boolean
language plpgsql
set lock_timeout = '5s'
as $$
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

create function public.cancel_qualified_need_activation(fence_token uuid) returns boolean
language plpgsql
set lock_timeout = '5s'
as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  update public.qualified_need_activation set fence = null where fence = fence_token and activated_at is null;
  return found;
end $$;

revoke execute on function public.begin_qualified_need_activation(uuid) from public;
revoke execute on function public.finish_qualified_need_activation(uuid, uuid[]) from public;
revoke execute on function public.cancel_qualified_need_activation(uuid) from public;

-- Keep the old signature because a compatible replica can still use it during the roll and on
-- image rollback. Time can disprove a seal if an old row is still live; it cannot create one.
create or replace function public.qualified_need_fleet_shares_graph(window_secs double precision)
returns boolean
language sql volatile as $$
  select exists (select from public.qualified_need_activation where activated_at is not null)
    and not exists (
      select from public.server_processes
      where schema_version < 25
        and (window_secs is null
          or heartbeat_at > pg_catalog.now() - pg_catalog.make_interval(secs => window_secs)))
$$;
