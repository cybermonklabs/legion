-- priority_members.newest_event_hour (20261218171510) has a lower version than the read role's
-- cutover (20261224052013), whose list of columns does not name it. The cutover ends every earlier
-- grant, so the grant follows it here.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (newest_event_hour) on public.priority_members to dispatch_reader;
  end if;
end
$$;
