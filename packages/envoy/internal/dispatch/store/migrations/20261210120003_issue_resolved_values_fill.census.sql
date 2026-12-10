-- 20261210120003 creates issue_resolved_values_fill and inserts its single progress row after an
-- ACCESS SHARE existence check on issues: it touches no other existing table, reads at most one row
-- and rewrites none. The fill that row records runs at boot in committed batches outside every
-- migration transaction (store.FillIssueResolvedValues).
select 0;
