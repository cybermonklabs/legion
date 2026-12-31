-- A testing task's report keeps the commit whose checks decide it (the commit it names, or else the
-- head of its pull request when it arrived), and at a failure each applicable check that did not
-- pass there. A report also keeps what Dispatch told its author, so a replay and a read show it.
-- The columns are nullable and have no default: an earlier build writes this table without them.
set local lock_timeout = '3s';
alter table workflow_run_reports
  add column tested_commit text,
  add column checks_not_passed text[],
  add column notice text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (tested_commit, checks_not_passed, notice) on public.workflow_run_reports to dispatch_reader;
  end if;
end
$$;
