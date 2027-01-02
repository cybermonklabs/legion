-- The read login may not read search_coverage_deltas while a project is private or being made private.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.search_coverage_deltas') is null then
    return;
  end if;
  alter table only public.search_coverage_deltas enable row level security;
  create policy dispatch_every_row on public.search_coverage_deltas using (true);
  create policy dispatch_read_login on public.search_coverage_deltas as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('search_coverage_deltas', true) and (select public.dispatch_reads_table('search_coverage_deltas', true)));
end
$$;
