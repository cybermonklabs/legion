-- The read login may not read ci_merged_head_runs while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.ci_merged_head_runs') is null then
    return;
  end if;
  alter table only public.ci_merged_head_runs enable row level security;
  create policy dispatch_every_row on public.ci_merged_head_runs using (true);
  create policy dispatch_read_login on public.ci_merged_head_runs as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('ci_merged_head_runs', false) and (select public.dispatch_reads_table('ci_merged_head_runs', false)));
end
$$;
