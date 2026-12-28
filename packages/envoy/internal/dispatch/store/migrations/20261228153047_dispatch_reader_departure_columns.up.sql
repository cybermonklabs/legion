do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (named_pull_requests) on public.merge_bot_staging_left to dispatch_reader;
end
$$;
