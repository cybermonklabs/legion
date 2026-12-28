do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  revoke select (named_pull_requests) on public.merge_bot_staging_left from dispatch_reader;
end
$$;
