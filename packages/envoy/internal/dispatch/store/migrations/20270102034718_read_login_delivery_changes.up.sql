-- The read login may not read delivery_changes while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.delivery_changes') is null then
    return;
  end if;
  alter table only public.delivery_changes enable row level security;
  create policy dispatch_every_row on public.delivery_changes using (true);
  create policy dispatch_read_login on public.delivery_changes as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('delivery_changes', false) and (select public.dispatch_reads_table('delivery_changes', false)));
end
$$;
