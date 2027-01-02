-- The read login may not read comment_block_refs while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.comment_block_refs') is null then
    return;
  end if;
  alter table only public.comment_block_refs enable row level security;
  create policy dispatch_every_row on public.comment_block_refs using (true);
  create policy dispatch_read_login on public.comment_block_refs as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('comment_block_refs', false) and (select public.dispatch_reads_table('comment_block_refs', false)));
end
$$;
