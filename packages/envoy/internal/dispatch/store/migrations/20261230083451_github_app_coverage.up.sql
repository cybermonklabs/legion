create table github_app_coverage (
  app_client_id text primary key,
  checked_at timestamptz,
  reserved_until timestamptz
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (app_client_id, checked_at, reserved_until) on public.github_app_coverage to dispatch_reader;
  end if;
end;
$$;
