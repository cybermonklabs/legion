-- pgmigrate:non-transactional
-- 20261202084235_issues_done_closed.up.sql
--
-- The index of the done issues in (closed_at, key) order, which the check-result retention walks
-- (api/results_retention.go, dispatch://INFRA-7337): each pass takes the next done issues after
-- its cursor, `status = 'done' and (closed_at, key) > (cursor) order by closed_at, key limit n`,
-- and the run ends once no done issue after the cursor closed a week before. The predicate is
-- the walk's own clause, so the planner proves it from the read, and the key is the walk's order,
-- so each pass reads n entries of the index and no row of issues it does not judge. An issue enters
-- it as it closes and leaves it as it reopens, which costs a write to this index on those updates
-- alone.
--
-- It is built `concurrently`, outside the runner's transaction, as issues_done_p0
-- (20261127112234) is and for its reason: issues is the table every issue write, claim, route and
-- status change writes, and a plain build holds SHARE on it for one read of the table.
create index concurrently if not exists issues_done_closed on issues (closed_at, key)
    where status = 'done';
