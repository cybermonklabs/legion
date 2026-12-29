begin;
lock table public.server_processes in share row exclusive mode;
lock table public.qualified_need_activation in access exclusive mode;

do $$
begin
  if exists (select from public.qualified_need_activation where fence is not null) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'qualified need activation is fenced or complete; retain the compatibility floor and roll back to a compatible image';
  end if;
end $$;

create or replace function public.qualified_need_fleet_shares_graph(window_secs double precision)
returns boolean
language sql volatile as $$
  select not exists (
    select from public.server_processes
    where schema_version < 25
      and (window_secs is null
        or heartbeat_at > pg_catalog.now() - pg_catalog.make_interval(secs => window_secs)))
$$;

drop trigger server_processes_qualified_need_sealed_floor on public.server_processes;
drop function public.qualified_need_track_legacy_instance();
drop function public.begin_qualified_need_activation(uuid);
drop function public.finish_qualified_need_activation(uuid, uuid[]);
drop function public.cancel_qualified_need_activation(uuid);
drop table public.qualified_need_activation;
drop table public.qualified_need_legacy_instances;
delete from public.schema_migrations where version = 20261228190652;
commit;
