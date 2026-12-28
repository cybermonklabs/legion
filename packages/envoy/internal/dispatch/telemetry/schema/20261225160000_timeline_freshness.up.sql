-- Whether each issue's stored timeline is current, for the readers that are not legion_schema
-- (INFRA-979; the activity app of INFRA-9398 reads it as ts_team). events.issue_timeline_public
-- gives computed_at, when the refresh computed an issue's row, but no public view gave the issue's
-- newest change, so a row the refresh no longer computes read as a current one: INFRA-665, left out
-- of the refresh by hand, read as of 06:39Z on 2026-12-25 and nothing said so.
--
-- events.issue_timeline_freshness_scoped(project String, issue String) gives one row for each issue
-- of one project, or for one issue of it where issue is not '', that has a stored row
-- (events.issue_timeline_rows) or a row in the log of changes (events.timeline_changes), and only of
-- a project marked public (events.public_projects), as events.issue_timeline_public does:
--   - computed_at, the greatest computed_at of its stored rows, NULL where it has none;
--   - changed_at, its newest row of the log, NULL where the log holds none (it keeps 30 days);
--   - stale, the refresh's own rule (events.issue_timeline_rows_refresh): 1 where changed_at >
--     computed_at - INTERVAL 10 SECOND, or where it has no stored row. The refresh applies the rule
--     to the log's rows from its mark on; the view applies it to the issue's newest row, wherever the
--     mark is, so an issue whose change the mark passed without its row being computed reads 1;
--   - refresh_mark_at, the time in the refresh's mark, the greatest through of the stored rows, the
--     same on every row: a stale issue whose changed_at is before it is one the refresh passed.
--
-- The scope is in the WHERE of each table's own read, because from ClickHouse 26.10 on a reader's
-- outer WHERE does not reach inside a view of SQL SECURITY DEFINER (ClickHouse#122330).
-- events.issue_timeline_rows is ordered by (project, issue_key), so its read takes the issue's
-- granules. events.timeline_changes is ordered by (changed_at, project, issue_key), the order the
-- refresh reads it in, so no scope of an issue selects its granules: the table gains the projection
-- newest_by_issue, each part's newest changed_at of each issue, ordered by (project, issue_key),
-- which the view's read of max(changed_at) by project and issue takes. The projection holds no row's
-- own changed_at, so the refreshes, which read the log from a time on, read the table as before.
--
-- A part written after this migration has the projection. A part written before has none, and
-- merges do not give it one: ClickHouse merges parts without the projection into a part without it,
-- and never with a part that has it. So the read reads those parts whole, with the same answer,
-- until their rows pass the log's 30 days or ALTER TABLE events.timeline_changes MATERIALIZE
-- PROJECTION newest_by_issue builds it for them: a mutation over the whole table, which this
-- migration does not run (REFERENCE.md).
--
-- While the table has a projection, ClickHouse refuses a lightweight DELETE or UPDATE of it (the
-- table's setting lightweight_mutation_projection_mode, 'throw' by default): a tool that takes rows
-- out of the log runs ALTER TABLE ... DELETE. A merge that drops rows past the TTL builds the
-- projection again from the rows it keeps.
--
-- Every statement can run again over what it made: ADD PROJECTION IF NOT EXISTS, CREATE OR REPLACE
-- VIEW and GRANT.
ALTER TABLE events.timeline_changes ADD PROJECTION IF NOT EXISTS newest_by_issue
    (SELECT project, issue_key, max(changed_at) GROUP BY project, issue_key);

CREATE OR REPLACE VIEW events.issue_timeline_freshness_scoped
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, max(stored_at) AS computed_at, max(logged_at) AS changed_at,
    toUInt8(ifNull(changed_at > computed_at - INTERVAL 10 SECOND, computed_at IS NULL)) AS stale,
    assumeNotNull((SELECT max(through).1 FROM events.issue_timeline_rows)) AS refresh_mark_at
FROM (
    SELECT project, issue_key, toNullable(max(computed_at)) AS stored_at, CAST(NULL, 'Nullable(DateTime64(3, \'UTC\'))') AS logged_at
    FROM events.issue_timeline_rows
    WHERE project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String})
        AND project IN (SELECT project_key FROM events.public_projects)
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, NULL, max(changed_at)
    FROM events.timeline_changes
    WHERE project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String})
        AND project IN (SELECT project_key FROM events.public_projects)
    GROUP BY project, issue_key
)
GROUP BY project, issue_key;

GRANT ON CLUSTER events SELECT ON events.issue_timeline_freshness_scoped TO legion_reader, legion_dispatch_reader;
