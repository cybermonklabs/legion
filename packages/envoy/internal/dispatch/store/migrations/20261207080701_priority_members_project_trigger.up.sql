-- 20261207080701_priority_members_project_trigger.up.sql — the deferred constraint trigger on
-- `issues` that keeps the chains 20261207080700 stores on `priority_members` when an issue moves to
-- another project, and its immediate twin.
--
--   - `issues_priority_members_project`: after an update that changes `project_key`, it recomputes
--     the moved issue's subtree (issues_priority_members_project, 20261207080700), whose rows each
--     hold a chain through the moved issue, at the commit of the writer's transaction and under the
--     table's lock, exclusive, as the triggers of 20261203101732 recompute a reparented subtree.
--   - `issues_priority_members_project_exclusive`: on the same writes, with the same column and
--     `when` condition, it marks the transaction to take the lock exclusive at its commit
--     (priority_members_mark_exclusive, 20261206010000), as every deferred trigger whose function
--     takes the lock exclusive has its twin: the transaction's first trigger at its commit then
--     takes the lock exclusive, and no later one asks to raise a shared hold.
--
-- `issues_priority_members_fields` (20261206010101) writes the moved issue's own `project_key` onto
-- its rows as before; the recompute writes the rows of the subtree again after it, with their
-- chains. No route moves an issue to another project (api/project_scope.go), so only SQL fires
-- either trigger, and no write a route makes takes more of the lock than before. What each trigger
-- writes, which mode of the lock each writer takes and why no deadlock forms is written once, in
-- cmd/dispatch/README.md, "Database migrations", the paragraphs of the lock of priority_members.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create trigger`, so the
-- pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit` (catalog-only: no row
-- of any existing table is read or rewritten). `create trigger` takes SHARE ROW EXCLUSIVE on
-- `issues` (waits for writers only, never for readers), under a 500ms `lock_timeout` shorter than
-- `deadlock_timeout`, and this migration locks no other existing table, for the reason
-- 20261207080700 gives. Between 20261207080700 and this migration a project move fires neither
-- trigger, so the fill (20261207080702) waits for every transaction older than its progress row,
-- which this migration's commit precedes.
set local lock_timeout = '500ms';

create constraint trigger issues_priority_members_project
  after update of project_key on public.issues
  deferrable initially deferred
  for each row
  when (old.project_key is distinct from new.project_key)
  execute function public.issues_priority_members_project();

create trigger issues_priority_members_project_exclusive
  after update of project_key on public.issues
  for each row
  when (old.project_key is distinct from new.project_key)
  execute function public.priority_members_mark_exclusive();
