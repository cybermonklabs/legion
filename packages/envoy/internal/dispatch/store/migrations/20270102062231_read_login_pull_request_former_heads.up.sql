-- The read login may not read pull_request_former_heads while a project is private or being made private.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.pull_request_former_heads') is null then
    return;
  end if;
  alter table only public.pull_request_former_heads enable row level security;
  create policy dispatch_every_row on public.pull_request_former_heads using (true);
  create policy dispatch_read_login on public.pull_request_former_heads as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('pull_request_former_heads', true) and (select public.dispatch_reads_table('pull_request_former_heads', true)));
end
$$;
