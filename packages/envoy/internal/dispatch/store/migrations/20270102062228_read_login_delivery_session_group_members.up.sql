-- The read login may not read delivery_session_group_members while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.delivery_session_group_members') is null then
    return;
  end if;
  alter table only public.delivery_session_group_members enable row level security;
  create policy dispatch_every_row on public.delivery_session_group_members using (true);
  create policy dispatch_read_login on public.delivery_session_group_members as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('delivery_session_group_members', false) and (select public.dispatch_reads_table('delivery_session_group_members', false)));
end
$$;
