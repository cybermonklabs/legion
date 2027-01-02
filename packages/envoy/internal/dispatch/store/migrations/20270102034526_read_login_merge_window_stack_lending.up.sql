-- The read login may not read merge_window_stack_lending while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.merge_window_stack_lending') is null then
    return;
  end if;
  alter table only public.merge_window_stack_lending enable row level security;
  create policy dispatch_every_row on public.merge_window_stack_lending using (true);
  create policy dispatch_read_login on public.merge_window_stack_lending as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('merge_window_stack_lending', false) and (select public.dispatch_reads_table('merge_window_stack_lending', false)));
end
$$;
