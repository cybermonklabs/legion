-- 20270102020242_workflow_run_launches_confirmed_at.up.sql
--
-- The time at which Dispatch confirmed a task's launch. Dispatch reads the branch of a task as the
-- daemon gives it, from the launches of the issue's tasks in the order they started
-- (report.TaskBranches), and an attempt can be taken long before its first launch. Null for a launch
-- confirmed before this column, and for one that an import brought: those are read in the order of
-- their attempts, before each launch with a time.
--
-- Additive: the release before names its columns of workflow_run_launches, and a launch that it
-- confirms keeps a null time. A nullable column with no default is a catalog change that rewrites no
-- row.
--
-- Locks: ACCESS EXCLUSIVE on workflow_run_launches, which each launch confirmation writes.
set local lock_timeout = '3s';

alter table public.workflow_run_launches add column confirmed_at timestamptz;

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (confirmed_at) on public.workflow_run_launches to dispatch_reader;
    end if;
end $$;
