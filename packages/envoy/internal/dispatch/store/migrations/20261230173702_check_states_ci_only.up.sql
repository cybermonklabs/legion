-- A purge confirmation owes a refresh of stored CI without another task-gate read.
set local lock_timeout = '3s';

alter table check_states_owed add column ci_only boolean not null default false;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (ci_only) on public.check_states_owed to dispatch_reader;
end
$$;
