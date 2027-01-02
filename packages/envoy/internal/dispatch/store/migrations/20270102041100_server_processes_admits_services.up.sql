-- server_processes.admits_services: whether the process serves the API and has heard from the secrets
-- broker once whether a service has ended, or has no broker to ask (processes.Process.AdmitsServices).
-- The registration and each heartbeat write it. A server that has no answer yet stays out of traffic
-- beside a live process with true here. Null, in the row of a build that does not write it, counts as
-- false: such a build may run the worker alone, and nobody must wait for that one.
-- Rollout: a nullable column that rewrites no row. The release before this one names its columns in every
-- insert and update, so it rolls beside this one (internal/dispatch/store/README.md, "Rolling releases").
set local lock_timeout = '500ms';
alter table public.server_processes add column admits_services boolean;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (admits_services) on public.server_processes to dispatch_reader;
  end if;
end
$$;
