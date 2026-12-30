-- Run it only after 20261230085001_delivery_trigger_owners.down.sql, and before the down files of the
-- migrations that made these functions. It refuses, and changes nothing, while one of them runs as its owner.
grant execute on function public.event_delivery_changed() to public;
grant execute on function public.event_delivery_from_legacy() to public;
grant execute on function public.event_delivery_removed() to public;
grant execute on function public.event_delivery_truncated() to public;
grant execute on function public.outbox_task_reconciliation_scheduled() to public;

do $owners$
declare
  open_owner_functions text;
begin
  select string_agg(p.proname, ', ' order by p.proname)
    into open_owner_functions
    from pg_catalog.pg_proc p
   where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype and p.prosecdef
     and exists (select from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) held
       where held.grantee = 0 and held.privilege_type = 'EXECUTE');
  if open_owner_functions is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('PUBLIC would get EXECUTE on functions that run as their owner: %s; run the down files of the later migrations first', open_owner_functions);
  end if;
end
$owners$;

delete from public.schema_migrations where version = 20261230085000;
