-- A commit keeps that it has reached the default branch. The triggers of the landed commits set it (20261230220012).
set local lock_timeout = '500ms';
alter table public.branch_commits add column on_default_branch boolean not null default false;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (on_default_branch) on public.branch_commits to dispatch_reader;
  end if;
end
$$;
