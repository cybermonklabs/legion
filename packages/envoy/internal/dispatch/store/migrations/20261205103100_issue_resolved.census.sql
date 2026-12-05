-- 20261205103100 creates issue_resolved, its recompute function and its deferred constraint
-- triggers on issues: it reads no existing row, refuses none and rewrites none. Issues written
-- before the triggers existed are filled by the boot pass (store.FillIssueResolved) whose progress
-- row 20261205103102 creates.
select 0;
