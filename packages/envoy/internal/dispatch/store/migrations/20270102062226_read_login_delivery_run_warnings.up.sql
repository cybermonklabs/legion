-- The read login may not read delivery_run_warnings while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.delivery_run_warnings') is null then
    return;
  end if;
  alter table only public.delivery_run_warnings enable row level security;
  create policy dispatch_every_row on public.delivery_run_warnings using (true);
  create policy dispatch_read_login on public.delivery_run_warnings as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('delivery_run_warnings', false) and (select public.dispatch_reads_table('delivery_run_warnings', false)));
end
$$;
