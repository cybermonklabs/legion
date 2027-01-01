-- The views of the stored snapshot tables read one snapshot. events.tree_fact_rows,
-- events.issue_blocker_wait_rows and events.issue_blocked_by_edge_rows each hold the snapshots that
-- a refresh appends (20261223065720_tree_facts_stored says what a whole snapshot is). A view that
-- names its table's newest whole snapshot with a subquery and reads that snapshot's rows in the same
-- query reads the table more than once, and a view of SQL SECURITY DEFINER gives those reads no one
-- set of parts. ClickHouse 26.8.34.13 runs such a view in a query context of its own
-- (src/Storages/StorageInMemoryMetadata.cpp, lines 158-171). Only the query that a client sends
-- gets the cache through which its reads share each table's parts (src/Interpreters/executeQuery.cpp,
-- lines 3062-3066), so each read in the view takes the parts as they are when it starts
-- (src/Storages/MergeTree/MergeTreeData.cpp, lines 12857-12868), whatever
-- enable_shared_storage_snapshot_in_query the read or the view sets. The read of the rows takes its
-- parts as ClickHouse analyses its FROM, before it runs the subqueries of its WHERE
-- (src/Analyzer/Resolve/QueryAnalyzer.cpp, lines 6612-6631), so a snapshot stored between the two
-- is named by the subqueries and missing from the parts of the read, which then gives no row.
--
-- So each such view is two. events.<view>_of_snapshot reads one snapshot, which its parameter
-- snapshot names by its snapshot_at and snapshot_id, one tuple; it fails the read with the view's
-- error when snapshot_id is empty, while ClickHouse analyses the read, so no filter of a reader skips
-- the check. events.<view> reads events.<view>_of_snapshot with the newest whole snapshot of the
-- last day, found by one scalar subquery: the largest (snapshot_at, snapshot_id) among the whole
-- snapshots and a tuple of the epoch and an empty snapshot_id, so that the subquery gives a tuple,
-- and the read the view's error, also where no snapshot is whole and a reader's settings make an
-- aggregate of no row NULL or no row. ClickHouse resolves each argument of a parameterized view to a
-- constant before it builds the view's query from them, with either planner
-- (src/Analyzer/Resolve/QueryAnalyzer.cpp, lines 4668-4714; src/Interpreters/Context.cpp, lines
-- 3374-3408), so the read of the rows takes its parts after the subquery named the snapshot, and
-- finds it whole: the table only gains rows, a merge keeps them, and a part is dropped only when
-- all its rows are more than an hour old. A read can miss its snapshot only where the newest whole
-- snapshot is more than an hour old, the refreshes having failed for that long, and a merge drops
-- it between the subquery and the read.
--
-- Each view returns the rows and columns it returned before, from the snapshot it read before, and
-- keeps its parameters. Each read of a stored table requires a snapshot of the last day, which keeps
-- it out of the query condition cache (20261223065720_tree_facts_stored says why). A public view
-- keeps the form of 20261229030000_public_views_derived: the visibility rule first in the PREWHERE
-- of the table it reads, and rowNumberInAllBlocks() in its WITH. The views of one snapshot are of
-- SQL SECURITY INVOKER: with enable_analyzer = 0, ClickHouse 26.8.34.13 lets a login with no grant
-- on a parameterized view of SQL SECURITY DEFINER read it, and a view of SQL SECURITY INVOKER reads
-- the stored table with the rights of the login that reads it. events.<view> reads its view of one
-- snapshot as its definer; legion_dispatch_reader, which reads the stored tables, may read the views
-- of one snapshot too; legion_reader reads none of them, and keeps its grants on the public views by
-- name.
--
-- A reader reads these views with the analyzer, ClickHouse's default. In the replicated database
-- events, the former planner of ClickHouse 26.8.34.13 (enable_analyzer = 0) reads no view that
-- reads a parameterized view (UNKNOWN_FUNCTION), as it reads no events.issue_roots, which reads
-- events.issue_root_paths.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW, which keeps the grants,
-- and GRANT.

-- The tree at `at` from one snapshot, as 20261223065720_tree_facts_stored reads the newest whole one.
CREATE OR REPLACE VIEW events.issue_root_paths_of_snapshot
SQL SECURITY INVOKER AS
WITH
    {scope:String} = 'public' AS public_only,
    {issues:String} AS pattern,
    {at:DateTime64(3, 'UTC')} AS read_at,
    {snapshot:Tuple(DateTime64(3, 'UTC'), String)} AS snapshot,
    (SELECT throwIf(snapshot.2 = '', 'events.tree_fact_rows holds no whole snapshot: see events.tree_fact_rows_refresh in system.view_refreshes')) AS missing,
    (SELECT arrayStringConcat(groupArray(project_key), ',') FROM events.public_projects WHERE public_only) AS public_list,
    splitByChar(',', public_list) AS public_keys
SELECT project, issue_key, shown_parent AS parent, shown_root AS root, shown_depth AS depth
FROM (
    SELECT project, issue_key,
        if(public_only AND NOT has(public_keys, splitByChar('-', parent)[1]), '', parent) AS shown_parent,
        if(public_only, arrayFirstIndex(key -> NOT has(public_keys, splitByChar('-', key)[1]), ancestors), 0) AS cut,
        if(cut > 0, arrayConcat([issue_key], ancestors)[cut], root) AS shown_root,
        if(cut > 0, toUInt8(cut - 1), depth) AS shown_depth
    FROM events.tree_fact_rows
    WHERE snapshot_at = snapshot.1 AND snapshot_id = snapshot.2 AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
        AND project = splitByChar('-', pattern)[1] AND issue_key LIKE pattern
        AND from_at <= read_at AND (to_at IS NULL OR read_at < to_at)
        AND (NOT public_only OR has(public_keys, toString(project)))
        AND missing = 0
)
WHERE throwIf(position(pattern, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%') = 0;

CREATE OR REPLACE VIEW events.issue_root_paths
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_root_paths_of_snapshot(scope = {scope:String}, issues = {issues:String}, at = {at:DateTime64(3, 'UTC')},
    snapshot = (SELECT argMaxOrDefault((snapshot_at, toString(snapshot_id)), (snapshot_at, snapshot_id))
        FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
            GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows)
            UNION ALL SELECT toDateTime64(0, 3, 'UTC'), '')))
ORDER BY issue_key;

-- Each issue's first start from one snapshot.
CREATE OR REPLACE VIEW events.first_starts_of_snapshot
SQL SECURITY INVOKER AS
WITH
    {snapshot:Tuple(DateTime64(3, 'UTC'), String)} AS snapshot,
    (SELECT throwIf(snapshot.2 = '', 'events.tree_fact_rows holds no whole snapshot: see events.tree_fact_rows_refresh in system.view_refreshes')) AS missing
SELECT project, issue_key, start_at AS at, start_actor_kind AS actor_kind, start_actor_id AS actor_id
FROM events.tree_fact_rows
WHERE snapshot_at = snapshot.1 AND snapshot_id = snapshot.2 AND snapshot_rows = 0 AND started AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
    AND missing = 0;

CREATE OR REPLACE VIEW events.first_starts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.first_starts_of_snapshot(
    snapshot = (SELECT argMaxOrDefault((snapshot_at, toString(snapshot_id)), (snapshot_at, snapshot_id))
        FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
            GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows)
            UNION ALL SELECT toDateTime64(0, 3, 'UTC'), '')));

-- The first starts of projects marked public, from one snapshot.
CREATE OR REPLACE VIEW events.first_starts_public_of_snapshot
SQL SECURITY INVOKER AS
WITH
    {snapshot:Tuple(DateTime64(3, 'UTC'), String)} AS snapshot,
    (SELECT throwIf(snapshot.2 = '', 'events.tree_fact_rows holds no whole snapshot: see events.tree_fact_rows_refresh in system.view_refreshes')) AS missing,
    rowNumberInAllBlocks() AS apart
SELECT project, issue_key, start_at AS at, start_actor_kind AS actor_kind, start_actor_id AS actor_id
FROM events.tree_fact_rows
PREWHERE project IN (SELECT project_key FROM events.public_projects)
    AND snapshot_at = snapshot.1 AND snapshot_id = snapshot.2 AND snapshot_rows = 0 AND started AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
    AND missing = 0;

CREATE OR REPLACE VIEW events.first_starts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.first_starts_public_of_snapshot(
    snapshot = (SELECT argMaxOrDefault((snapshot_at, toString(snapshot_id)), (snapshot_at, snapshot_id))
        FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
            GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows)
            UNION ALL SELECT toDateTime64(0, 3, 'UTC'), '')));

-- Each stretch an issue waited on another issue, from one snapshot, as
-- 20261223110000_blocker_waits_stored reads the newest whole one.
CREATE OR REPLACE VIEW events.issue_blocker_waits_of_snapshot
SQL SECURITY INVOKER AS
WITH
    now64(3, 'UTC') AS as_of,
    {snapshot:Tuple(DateTime64(3, 'UTC'), String)} AS snapshot,
    (SELECT throwIf(snapshot.2 = '', 'events.issue_blocker_wait_rows holds no whole snapshot: see events.issue_blocker_wait_rows_refresh in system.view_refreshes')) AS missing,
    (SELECT throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%')) AS refused
SELECT project, issue_key, splitByChar('-', blocker_key)[1] AS blocker_project, blocker_key, blocker_known, from_at, to_at,
    dateDiff('millisecond', from_at, ifNull(to_at, as_of)) / 3600000 AS hours, open
FROM events.issue_blocker_wait_rows
WHERE snapshot_at = snapshot.1 AND snapshot_id = snapshot.2 AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
    AND project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String} AND missing = 0 AND refused = 0;

CREATE OR REPLACE VIEW events.issue_blocker_waits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_blocker_waits_of_snapshot(issues = {issues:String},
    snapshot = (SELECT argMaxOrDefault((snapshot_at, toString(snapshot_id)), (snapshot_at, snapshot_id))
        FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocker_wait_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
            GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows)
            UNION ALL SELECT toDateTime64(0, 3, 'UTC'), '')));

-- Each edge of an issue's blocked_by set and each recorded pull request wait between two issues,
-- from one snapshot.
CREATE OR REPLACE VIEW events.issue_blocked_by_edges_of_snapshot
SQL SECURITY INVOKER AS
WITH
    {snapshot:Tuple(DateTime64(3, 'UTC'), String)} AS snapshot,
    (SELECT throwIf(snapshot.2 = '', 'events.issue_blocked_by_edge_rows holds no whole snapshot: see events.issue_blocked_by_edge_rows_refresh in system.view_refreshes')) AS missing
SELECT project, issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id, removed_by,
    source, repo, pull_request, blocker_pull_request
FROM events.issue_blocked_by_edge_rows
WHERE snapshot_at = snapshot.1 AND snapshot_id = snapshot.2 AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
    AND missing = 0;

CREATE OR REPLACE VIEW events.issue_blocked_by_edges
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_blocked_by_edges_of_snapshot(
    snapshot = (SELECT argMaxOrDefault((snapshot_at, toString(snapshot_id)), (snapshot_at, snapshot_id))
        FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocked_by_edge_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
            GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows)
            UNION ALL SELECT toDateTime64(0, 3, 'UTC'), '')));

-- The edges whose issue's project and blocker's project are both marked public, from one snapshot.
CREATE OR REPLACE VIEW events.issue_blocked_by_edges_public_of_snapshot
SQL SECURITY INVOKER AS
WITH
    {snapshot:Tuple(DateTime64(3, 'UTC'), String)} AS snapshot,
    (SELECT throwIf(snapshot.2 = '', 'events.issue_blocked_by_edge_rows holds no whole snapshot: see events.issue_blocked_by_edge_rows_refresh in system.view_refreshes')) AS missing,
    rowNumberInAllBlocks() AS apart
SELECT project, issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id, removed_by,
    source, repo, pull_request, blocker_pull_request
FROM events.issue_blocked_by_edge_rows
PREWHERE project IN (SELECT project_key FROM events.public_projects)
    AND blocker_project IN (SELECT project_key FROM events.public_projects)
    AND snapshot_at = snapshot.1 AND snapshot_id = snapshot.2 AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
    AND missing = 0;

CREATE OR REPLACE VIEW events.issue_blocked_by_edges_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_blocked_by_edges_public_of_snapshot(
    snapshot = (SELECT argMaxOrDefault((snapshot_at, toString(snapshot_id)), (snapshot_at, snapshot_id))
        FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocked_by_edge_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
            GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows)
            UNION ALL SELECT toDateTime64(0, 3, 'UTC'), '')));

-- 20261217065554_events_store says why each statement runs ON CLUSTER events.
GRANT ON CLUSTER events SELECT ON events.issue_root_paths_of_snapshot, SELECT ON events.first_starts_of_snapshot,
    SELECT ON events.first_starts_public_of_snapshot, SELECT ON events.issue_blocker_waits_of_snapshot,
    SELECT ON events.issue_blocked_by_edges_of_snapshot, SELECT ON events.issue_blocked_by_edges_public_of_snapshot
    TO legion_dispatch_reader;
