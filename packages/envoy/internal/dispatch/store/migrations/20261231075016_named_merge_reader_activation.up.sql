-- The flag declares the binary's workflow reader, independently of its installed document schema.
-- ADD COLUMN takes ACCESS EXCLUSIVE on the process registry for this migration's transaction.
alter table public.server_processes add column named_merge_reader boolean not null default false;

create table public.named_merge_legacy_instances (
  instance uuid primary key
);

create table public.named_merge_activation (
  singleton boolean primary key default true check (singleton),
  fence uuid,
  activated_at timestamptz,
  check (activated_at is null or fence is not null)
);

insert into public.named_merge_activation default values;
insert into public.named_merge_legacy_instances (instance)
select instance from public.server_processes where not named_merge_reader;

create function public.named_merge_track_legacy_instance() returns trigger
language plpgsql
set lock_timeout = '5s'
as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-named-merge-activation'), 0);
  if exists (select from public.named_merge_activation where fence is not null) then
    raise exception using errcode = 'check_violation',
      message = 'the named-merge rollout is fenced; use a Dispatch build that reads named merge tasks';
  end if;
  insert into public.named_merge_legacy_instances (instance) values (new.instance) on conflict do nothing;
  return new;
end $$;

create trigger server_processes_workflow_named_merge_reader_floor before insert on public.server_processes
  for each row when (not new.named_merge_reader) execute function public.named_merge_track_legacy_instance();

-- The deployment verifies that a compatible process serves and inventories every earlier process,
-- including those pruned before this migration. After this fence no earlier process can register.
create function public.begin_named_merge_activation(fence_token uuid) returns uuid[]
language plpgsql
set lock_timeout = '5s'
as $$
declare known uuid[];
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-named-merge-activation'), 0);
  if fence_token is null or not exists (
    select from public.server_processes
    where named_merge_reader and heartbeat_at > pg_catalog.clock_timestamp() - interval '15 seconds'
  ) then
    return null;
  end if;
  update public.named_merge_activation set fence = fence_token
  where activated_at is null and (fence is null or fence = fence_token);
  if not found then
    return null;
  end if;
  select coalesce(pg_catalog.array_agg(instance order by instance), array[]::uuid[])
    into known from public.named_merge_legacy_instances;
  return known;
end $$;

-- The deployment supplies the returned IDs only after verifying that every incompatible process
-- in its inventory has stopped serving. An expired or pruned registry row is insufficient.
create function public.finish_named_merge_activation(fence_token uuid, departed uuid[]) returns boolean
language plpgsql
set lock_timeout = '5s'
as $$
declare known uuid[];
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-named-merge-activation'), 0);
  select coalesce(pg_catalog.array_agg(instance order by instance), array[]::uuid[])
    into known from public.named_merge_legacy_instances;
  if fence_token is null or departed is null
      or pg_catalog.cardinality(departed) <> pg_catalog.cardinality(known)
      or not (departed @> known and known @> departed)
      or exists (select from public.server_processes where not named_merge_reader
                 and heartbeat_at > pg_catalog.clock_timestamp() - interval '15 seconds')
      or not exists (select from public.server_processes where named_merge_reader
                     and heartbeat_at > pg_catalog.clock_timestamp() - interval '15 seconds') then
    return false;
  end if;
  update public.named_merge_activation set activated_at = coalesce(activated_at, pg_catalog.clock_timestamp())
  where fence = fence_token;
  return found;
end $$;

create function public.cancel_named_merge_activation(fence_token uuid) returns boolean
language plpgsql
set lock_timeout = '5s'
as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-named-merge-activation'), 0);
  update public.named_merge_activation set fence = null where fence = fence_token and activated_at is null;
  return found;
end $$;

revoke execute on function public.begin_named_merge_activation(uuid) from public;
revoke execute on function public.finish_named_merge_activation(uuid, uuid[]) from public;
revoke execute on function public.cancel_named_merge_activation(uuid) from public;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (named_merge_reader) on public.server_processes to dispatch_reader;
    grant select (instance) on public.named_merge_legacy_instances to dispatch_reader;
    grant select (singleton, activated_at) on public.named_merge_activation to dispatch_reader;
  end if;
end $$;
