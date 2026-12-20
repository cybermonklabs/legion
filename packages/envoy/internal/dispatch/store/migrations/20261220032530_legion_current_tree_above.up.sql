-- pgmigrate:non-transactional
-- 20261220032530_legion_current_tree_above.up.sql
--
-- Serves the scope walk of a Legion facts pass (metrics' scopeWalk, through metrics.ReadIssues
-- and metrics.TreeLinksOf, legion/metrics/population.go): its step down from an issue of the scope
-- to each issue whose reported `tree` names that issue. legion_current's primary key
-- (project, issue_key, field) answers the step up, an issue's own `tree`, and issues_parent_key
-- (0032_refs_provenance) answers the step down by the parent link; nothing answered "which issues
-- does the daemon report under this one" but a read of every row of the project. With this index the
-- walk reads one index range for each issue of the scope, the rows it answers alone.
--
-- The key is the project and the text of the `tree` value, `value #>> '{}'`, the expression the
-- walk's step down compares with the issue it stands on. The predicate is the walk's own literal
-- `field = 'tree'`, which the planner proves under the generic plan as under the plan for the
-- walk's values. A change to either owes a migration that builds the index again with it.
--
-- Cost: one entry for each `tree` row of legion_current, one row for each issue the daemon ever
-- reported a tree for, and none for a row of any other field. legion_current's upsert (its trigger
-- on legion_observations, 20261117022936_legion_current) rewrites `value`, which an index of this
-- table now names, so an upsert that moves a value is no longer a HOT update and writes a new entry
-- of the primary key as well: one more index entry for each observation the intake records, which
-- writes a row only where a value moved.
--
-- Built concurrently outside the runner's transaction to avoid holding off the intake's writes:
-- the build takes SHARE UPDATE EXCLUSIVE, which holds off no ordinary read or write of
-- legion_current. A failed build leaves an INVALID index of this name, which the runner drops with
-- DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists legion_current_tree_above
    on legion_current (project, (value #>> '{}'))
    where field = 'tree';
