-- Every write of a row of events gives it a new xmin and ctid, so the two tell an operator whether
-- recording a delivery wrote the event. PostgreSQL checks a system column's privilege as any other
-- column's, so without this grant a member of the read role can read neither.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (xmin, ctid) on public.events to dispatch_reader;
  end if;
end
$$;
