-- The read login may not read merge_bot_runner_events_parked while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.merge_bot_runner_events_parked') is null then
    return;
  end if;
  alter table only public.merge_bot_runner_events_parked enable row level security;
  create policy dispatch_every_row on public.merge_bot_runner_events_parked using (true);
  create policy dispatch_read_login on public.merge_bot_runner_events_parked as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('merge_bot_runner_events_parked', false) and (select public.dispatch_reads_table('merge_bot_runner_events_parked', false)));
end
$$;
