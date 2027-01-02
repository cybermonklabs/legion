-- 20270102030345_workflow_run_launches_branch.up.sql
--
-- The branch that the daemon named for a task's launch, in a confirmation of the launch after it
-- recorded the branch that the launch's brief gives the task (report.Binding.Branch). Dispatch keeps
-- the first branch that a confirmation names, and reads a task's branch from it before the order of
-- the issue's launches (report.TaskBranches): where the answer to a confirmation was lost, the daemon
-- can start another launch before it names a branch for the first one, so the order of the launches
-- that Dispatch confirmed can be other than the order in which the daemon gave the branches. Null for
-- a launch that names none: one that the release before confirmed, one that an import brought, and
-- one of a task that pushes no work.
--
-- Additive: the release before names its columns of workflow_run_launches, and the column has no
-- default, so no row is rewritten.
--
-- Locks: ACCESS EXCLUSIVE on workflow_run_launches, which each launch confirmation writes.
set local lock_timeout = '3s';

alter table public.workflow_run_launches add column branch text;

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (branch) on public.workflow_run_launches to dispatch_reader;
    end if;
end $$;
