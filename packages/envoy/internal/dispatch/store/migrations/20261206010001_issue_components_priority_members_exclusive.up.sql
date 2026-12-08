-- 20261206010001_issue_components_priority_members_exclusive.up.sql — the immediate twins of
-- `issue_components_issue_resolved` and `issue_components_issue_resolved_moved` (20261205103101),
-- whose recompute (`issue_resolved_recompute`) takes `priority_members_lock` exclusive.
--
--   - `issue_components_issue_resolved_exclusive`: on the same writes as
--     `issue_components_issue_resolved`, an insert or a delete of a row, it marks the transaction
--     to take the lock exclusive at its commit (priority_members_mark_exclusive, 20261206010000).
--   - `issue_components_issue_resolved_moved_exclusive`: on the same writes as
--     `issue_components_issue_resolved_moved`, with its column and its `when` condition, it marks the
--     transaction so.
--
-- It sorts after 20261206010000, which creates `priority_members_mark_exclusive`, and before the
-- stored fields' migrations, so that every twin exists by the commit of 20261206010101, which
-- creates the first triggers that take the lock shared; the twins of the two triggers 20261205103100
-- puts on `issues` are 20261206010101's own, created in the transaction that creates those shared
-- triggers. Why each rule is needed is written once, in cmd/dispatch/README.md, "Database
-- migrations", the paragraphs of 20261206010000, 20261206010001 and of the lock of
-- priority_members.
--
-- Locks and pre-deploy census: every statement here is a `set` or `create trigger`, so the
-- pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit` (catalog-only: no row
-- of any existing table is read or rewritten). `create trigger` takes SHARE ROW EXCLUSIVE on
-- `issue_components` (waits for writers only, never for readers), under a 500ms `lock_timeout`
-- shorter than `deadlock_timeout`, and this migration locks no other existing table: it is a
-- migration of its own, apart from the twins on `priority_tuples` and on `issues`, for the reason
-- 20261205103101 is apart from 20261205103100: no transaction holds the lock of one of those tables
-- while it waits for another's, behind a writer that writes them in the other order and waits on it.
set local lock_timeout = '500ms';

create trigger issue_components_issue_resolved_exclusive
  after insert or delete on issue_components
  for each row
  execute function priority_members_mark_exclusive();

create trigger issue_components_issue_resolved_moved_exclusive
  after update of issue_key on issue_components
  for each row
  when (old.issue_key is distinct from new.issue_key)
  execute function priority_members_mark_exclusive();
