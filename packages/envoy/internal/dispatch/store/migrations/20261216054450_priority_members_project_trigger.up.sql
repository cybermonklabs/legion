-- 20261216054450_priority_members_project_trigger.up.sql — the deferred constraint trigger on
-- `issues` that recomputes the rows of `priority_members` of an issue and the issues below it when
-- the issue moves to another project, and its immediate twin.
--
-- `inherited_via` (20261216054449) holds, on each row that inherits its priority, the projects of
-- the issues above the row's issue up to the nearest one that states the priority. A move of one of
-- those issues to another project changes it on the row of each issue below the moved one that
-- inherits through it. No route moves an issue to another project (api/project_scope.go), but a
-- write of the database can, and `issues_priority_members_fields` (20261206010101) writes only the
-- moved issue's own rows. So:
--
--   - `issues_priority_members_project`: after an update that changes `project_key`, it recomputes
--     every priority's rows of the issue and of the issues below it, through
--     `issues_priority_members_recompute` (20261203101732), at the commit of the writer's
--     transaction, as a move of the issue under another parent does.
--   - `issues_priority_members_project_exclusive`: on the same writes, with the same column and
--     `when` condition, it marks the transaction to take the lock of priority_members exclusive at
--     its commit (priority_members_mark_exclusive, 20261206010000): the recompute takes the lock
--     exclusive, and `issues_priority_members_fields`, which the same write queues, then takes it
--     exclusive too rather than shared first (TestEveryTriggerThatTakesThePriorityMembersLockExclusiveHasAFlagTwin).
--
-- Locks: every statement here is a `set` or `create trigger`, catalog-only: no row of any existing
-- table is read or rewritten. `create trigger` takes SHARE ROW EXCLUSIVE on `issues` (waits for
-- writers only, never for readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`,
-- and this migration locks no other existing table, for the reason 20261206010100 gives.
set local lock_timeout = '500ms';

create constraint trigger issues_priority_members_project
  after update of project_key on issues
  deferrable initially deferred
  for each row
  when (old.project_key is distinct from new.project_key)
  execute function issues_priority_members_recompute();

create trigger issues_priority_members_project_exclusive
  after update of project_key on issues
  for each row
  when (old.project_key is distinct from new.project_key)
  execute function priority_members_mark_exclusive();
