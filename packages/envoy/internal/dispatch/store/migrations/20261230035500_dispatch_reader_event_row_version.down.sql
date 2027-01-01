-- Run by hand. An image rollback can leave the grant in place, since no build of Dispatch reads as
-- the read role.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke select (xmin, ctid) on public.events from dispatch_reader;
  end if;
end
$$;
delete from schema_migrations where version = 20261230035500;
