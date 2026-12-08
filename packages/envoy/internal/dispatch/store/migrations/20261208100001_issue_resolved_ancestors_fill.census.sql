-- 20261208100001 creates issue_resolved_ancestors_fill and its singleton progress row, touching
-- no existing table and rewriting no existing row. Store.FillIssueResolvedAncestors runs the
-- backfill in committed keyset batches after the recompute replacement has committed.
select 0;
