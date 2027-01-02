-- The read login may not read merge_bot_target_report_chunks while a project is private or being made private.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.merge_bot_target_report_chunks') is null then
    return;
  end if;
  alter table only public.merge_bot_target_report_chunks enable row level security;
  create policy dispatch_every_row on public.merge_bot_target_report_chunks using (true);
  create policy dispatch_read_login on public.merge_bot_target_report_chunks as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('merge_bot_target_report_chunks', true) and (select public.dispatch_reads_table('merge_bot_target_report_chunks', true)));
end
$$;
