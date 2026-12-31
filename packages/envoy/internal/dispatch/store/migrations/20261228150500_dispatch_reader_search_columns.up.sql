-- Every column here comes from a migration numbered below the read role's cutover, 20261224052013,
-- which does not name it.
do $$
declare
  present text[];
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.related_checks') and attnum > 0 and not attisdropped);
  if 'cross_project_ms' = any (present) then
    grant select (cross_project_drop_reason, cross_project_dropped, cross_project_ms)
      on public.related_checks to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_records') and attnum > 0 and not attisdropped);
  if 'degraded' = any (present) then
    grant select (degraded, degraded_cause) on public.search_records to dispatch_reader;
  end if;
end
$$;
