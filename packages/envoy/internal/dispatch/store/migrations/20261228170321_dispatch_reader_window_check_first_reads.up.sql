do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (repo, number, head_sha, records, updated_at, required_check_started_at)
      on public.pull_request_window_check_first_reads to dispatch_reader;
end
$$;
