-- The read login may not read delivery_reconcile_progress while a project is private or being made private.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.delivery_reconcile_progress') is null then
    return;
  end if;
  alter table only public.delivery_reconcile_progress enable row level security;
  create policy dispatch_every_row on public.delivery_reconcile_progress using (true);
  create policy dispatch_read_login on public.delivery_reconcile_progress as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('delivery_reconcile_progress', true) and (select public.dispatch_reads_table('delivery_reconcile_progress', true)));
end
$$;
