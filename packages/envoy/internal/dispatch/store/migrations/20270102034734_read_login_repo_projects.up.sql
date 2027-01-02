-- The read login may not read repo_projects while a project is private or being made private.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.repo_projects') is null then
    return;
  end if;
  alter table only public.repo_projects enable row level security;
  create policy dispatch_every_row on public.repo_projects using (true);
  create policy dispatch_read_login on public.repo_projects as restrictive for select to dispatch_reader, dispatch_row_limited
    using (public.dispatch_reads_table_planned('repo_projects', true) and (select public.dispatch_reads_table('repo_projects', true)));
end
$$;
