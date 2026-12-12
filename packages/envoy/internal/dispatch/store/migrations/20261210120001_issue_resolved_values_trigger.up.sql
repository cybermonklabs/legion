-- 20261210120001_issue_resolved_values_trigger.up.sql — the writer of the issue fields' copies
-- 20261210120000 adds to issue_resolved: the two deferred constraint triggers on issues that run
-- issues_issue_resolved_values at the commit of each write that changes a copied field.
--
--   - issues_issue_resolved_values_insert: after an insert of an issue, every one.
--   - issues_issue_resolved_values_update: after an update of rank, created_at, project_key or
--     status that changes one of them, the test the function repeats in its own `where`, so an
--     update of the title alone, or `set status = status`, fires nothing and writes no row.
--
-- For one row event Postgres fires deferred triggers in name order. These sort after
-- issues_issue_resolved_insert and issues_issue_resolved_update (`v` after `i` and `u`), so an
-- inserted issue's row of issue_resolved exists when the insert trigger writes it and a write that
-- also recomputes the issue has rewritten its row first, and before issues_priority_members_* (`i`
-- before `p`). No copy column is in the column list or the `when` of any other trigger. A status
-- write fires the update trigger whether or not an event goes with it, so a status change by
-- operator or seed SQL keeps the copy.
--
-- Locks and pre-deploy census: `set` and `create trigger` alone, which the census exempts from
-- pgmigrate.CensusTableLimit. `create trigger` takes SHARE ROW EXCLUSIVE on issues, which waits for
-- every transaction that wrote an issue before it, under a 500ms lock_timeout shorter than
-- deadlock_timeout, and the migration locks no other existing table. So every issue is either
-- committed before the triggers, and written by the boot fill (store.FillIssueResolvedValues), or
-- written under them.
set local lock_timeout = '500ms';

create constraint trigger issues_issue_resolved_values_insert
  after insert on issues
  deferrable initially deferred
  for each row
  execute function issues_issue_resolved_values();

create constraint trigger issues_issue_resolved_values_update
  after update of rank, created_at, project_key, status on issues
  deferrable initially deferred
  for each row
  when (old.rank is distinct from new.rank
        or old.created_at is distinct from new.created_at
        or old.project_key is distinct from new.project_key
        or old.status is distinct from new.status)
  execute function issues_issue_resolved_values();
