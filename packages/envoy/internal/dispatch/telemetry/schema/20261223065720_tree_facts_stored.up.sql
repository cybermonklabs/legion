-- Tree facts, stored (INFRA-979). 20261222030200_tree_facts made events.issue_root_paths (behind
-- events.issue_roots and events.issue_roots_public) and events.first_starts (behind
-- events.first_starts_public) as live views: each read grouped every issue of events.issue_facts
-- FINAL, and the tree walk looked each parent up in an array of every issue's key with
-- indexOfAssumeSorted, which ClickHouse 26.8 runs over a full copy of that array for each issue. On a
-- store of 3 million facts over 25,000 issues, one issue's tree took 4.7 s as legion_dispatch_reader
-- and read all 3.1 million facts, and the first starts of all projects read every fact too. This
-- migration stores both answers once a minute and makes the views read them. The views' names,
-- parameters, columns and grants do not change, so no reader changes.
--
-- What is stored. Each issue's tree as a list of time intervals: for each interval [from_at, to_at),
-- the issue's parent, root and depth and the issues its walk visits, as the live walk gives them for
-- any `at` in the interval. An issue's parent changes only at the time of one of its own whole facts,
-- and its walk changes only where an issue on the walk changes its parent or gets its first whole
-- fact. The last interval of an issue has no end (to_at is NULL). So the intervals cover every `at`,
-- the largest DateTime64(3) too: a read at `at` reads the row whose interval holds `at`, and no
-- `at` needs the live path. Each issue's first start is stored in a row of its own. The refresh
-- computes both with the live views' rules from events.issue_facts FINAL, so Decision 3 (the later
-- write of an event id wins) holds as it does in the live views.
--
-- How fresh. A refresh reads the facts that its replica holds when it starts. So a stored answer is
-- the live view's answer over the facts as they were at the newest whole snapshot. A fact written
-- after that snapshot reaches the views with the next refresh: within a minute, plus the time the
-- refresh runs (about 2 s on the store above, on 2 CPUs). The views do not add the facts written
-- after the snapshot: to do that, every read would need the live walk, and ClickHouse takes 90 to
-- 200 ms to analyse such a view before it reads a row, more than one issue's bound of 100 ms.
--
-- The snapshots. A refreshable view appends the rows of each refresh to events.tree_fact_rows as one
-- snapshot. Each row carries the start of the refresh (snapshot_at) and its query ID (snapshot_id),
-- and one header row more holds the number of rows that the snapshot wrote (snapshot_rows, 0 in
-- every other row). A reader reads the newest snapshot that its replica holds whole, that is with
-- as many rows as its header gives, found in the projection snapshot_counts. So a reader never reads
-- a snapshot whose parts are still being written or replicated. The refresh appends, and does not
-- replace the table: to replace it, the refresh would make, exchange and drop a table through the
-- Replicated database's DDL queue every minute, and a replica could exchange in a table whose rows
-- had not reached it yet. The append needs INSERT on events.*, which the schema login holds. No
-- block of a snapshot is dropped as a copy of an earlier one (replicated_deduplication_window = 0).
-- A part holds one hour of snapshots, and a merge drops it when all its rows are more than an hour
-- old (ttl_only_drop_parts). So when a refresh fails, the views read the last whole snapshot for an
-- hour or more. When no whole snapshot is left, a read fails with an error that says so, rather than
-- give an empty answer: the subquery that finds the newest snapshot fails, and ClickHouse runs it
-- while it analyses the read, before any filter. This migration stores the first snapshot itself,
-- so a read after the migration always has one.
--
-- The query condition cache. ClickHouse 26.8.34.13 keeps, for each part a read reads, the granules
-- in which a condition matched no row, under the table, the part's name and a hash of the read's
-- condition (src/Processors/QueryPlan/Optimizations/updateQueryConditionCache.cpp,
-- MergeTreeDataSelectExecutor::filterPartsByQueryConditionCache). On 26.8 the step it tags can be a
-- filter above the read that the read's condition does not hold (fixed by ClickHouse#121946 in
-- 26.12.3.7), so a cached granule can be skipped by a later read that would have found a row in it,
-- and the reader roles read with the cache off (20261222131609_reader_query_condition_cache). Not
-- every reader of these views holds a reader role, and a readonly login cannot turn the cache off,
-- so each read of events.tree_fact_rows below also requires snapshot_at > now64(3) - 1 day, which
-- holds for every snapshot a read could pick (a snapshot is dropped about an hour after it is
-- stored) and makes the read's condition non-deterministic. ClickHouse then neither tags a step nor
-- records the read's index analysis in the cache (updateQueryConditionCache.cpp and
-- ReadFromMergeTree.cpp, each through isDeterministicAllowingTopKFilter, which refuses a constant
-- folded from now64), and a lookup finds no entry, since the condition's hash holds the value of
-- each of its constants (ActionsDAG::Node::updateHash), now64's among them. So no reader's roles or
-- settings matter. The snapshot and the public projects are also named by scalar subqueries of a
-- String or a DateTime64, which ClickHouse puts in the condition by value, not by the subquery's
-- text as it does an array or a tuple (src/Analyzer/Resolve/evaluateScalarSubqueryIfNeeded.cpp).
--
-- Each statement can run again over what it made: CREATE ... IF NOT EXISTS, the INSERT of the first
-- snapshot (a second run stores one snapshot more), CREATE OR REPLACE VIEW and a GRANT.

-- The rows of each snapshot, sorted by the snapshot and then by what the views filter on: the
-- project, the issue, the time. An issue that has a whole fact and whose project is the prefix of
-- its key has one row for each interval of its tree. An issue that has a fact of status in_progress
-- has one row more, with started 1, its first start, and an empty interval (from_at = to_at = 1970),
-- which no `at` falls in. The header row has the empty project and issue key and the same empty
-- interval.
CREATE TABLE IF NOT EXISTS events.tree_fact_rows (
    snapshot_at DateTime64(3, 'UTC'),
    snapshot_id LowCardinality(String),
    snapshot_rows UInt64,
    project LowCardinality(String),
    issue_key String,
    from_at DateTime64(3, 'UTC'),
    to_at Nullable(DateTime64(3, 'UTC')),
    parent String,
    root String,
    depth UInt8,
    ancestors Array(String),
    started Bool,
    start_at DateTime64(3, 'UTC'),
    start_actor_kind LowCardinality(String),
    start_actor_id String,
    PROJECTION snapshot_counts (SELECT snapshot_at, snapshot_id, count(), max(snapshot_rows) GROUP BY snapshot_at, snapshot_id)
) ENGINE = ReplicatedMergeTree
PARTITION BY toStartOfHour(snapshot_at)
ORDER BY (snapshot_at, snapshot_id, project, issue_key, from_at)
TTL toDateTime(snapshot_at) + INTERVAL 1 HOUR
SETTINGS index_granularity = 256, ttl_only_drop_parts = 1, merge_with_ttl_timeout = 3600, replicated_deduplication_window = 0;

-- The refresh, every minute, as its definer. One read of events.issue_facts FINAL gives each issue's
-- whole facts and first start, grouped by issue, in one array (a scalar subquery, so that the walk
-- below reads it as a constant). For each issued_at time of an issue's whole facts, the issue's
-- parent from that time on is the parent of the last of those facts in the order (issued_at,
-- event_id). So the issue's segments start at the times at which this parent changes, and the last
-- segment has no end (NULL). The walk then extends the segments of each issue one link at a time (a
-- recursive query). A piece of time whose walk ends at an issue with a parent is cut where the
-- parent's own segments change, and each part takes the parent's parent as its next link. A part
-- stops where its next link is empty, is already on the walk or is past 32 links, or where that
-- issue has no whole fact yet. The row of a piece is the time before the first whole fact of its
-- next link (the whole piece where the walk stops there), the time when the live walk stops at the
-- piece's last issue. Each issue on a walk has its key's prefix as its project, as in the live graph,
-- so the walk joins on the key alone.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.tree_fact_rows_refresh
REFRESH EVERY 1 MINUTE APPEND TO events.tree_fact_rows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH RECURSIVE
    toDateTime64(0, 3, 'UTC') AS no_time,
    (SELECT groupArray((issue_key, project, segments, started, first))
     FROM (
        SELECT project, issue_key,
            arraySort(fact -> (fact.1, fact.2), groupArrayIf((issued_at, event_id, parent), whole AND project = splitByChar('-', issue_key)[1])) AS facts,
            arrayFilter((fact, i) -> i = length(facts) OR fact.1 != facts[i + 1].1, facts, arrayEnumerate(facts)) AS lasts,
            arrayFilter((fact, i) -> i = 1 OR fact.3 != lasts[i - 1].3, lasts, arrayEnumerate(lasts)) AS changes,
            arrayMap((fact, i) -> (fact.1, if(i = length(changes), NULL, changes[i + 1].1), fact.3), changes, arrayEnumerate(changes)) AS segments,
            countIf(status = 'in_progress') > 0 AS started,
            argMinIf((issued_at, actor_kind, actor_id), (issued_at, event_id), status = 'in_progress') AS first
        FROM events.issue_facts FINAL
        GROUP BY project, issue_key
        HAVING notEmpty(segments) OR started
     )) AS issues,
    arrayFilter(issue -> notEmpty(issue.3), issues) AS tree,
    arrayMap(issue -> issue.1, tree) AS tree_keys,
    pieces AS (
        SELECT issue.1 AS issue_key, issue.2 AS project, segment.1 AS from_at, segment.2 AS to_at, segment.3 AS parent,
            [issue.1] AS path, segment.3 AS next
        FROM (SELECT arrayJoin(tree) AS issue)
        ARRAY JOIN issue.3 AS segment
        UNION ALL
        SELECT p.issue_key, p.project, greatest(p.from_at, n.from_at),
            if(p.to_at IS NULL, n.to_at, if(n.to_at IS NULL, p.to_at, least(p.to_at, n.to_at))),
            p.parent, arrayPushBack(p.path, p.next), n.parent
        FROM pieces AS p
        INNER JOIN (
            SELECT issue.1 AS issue_key, segment.1 AS from_at, segment.2 AS to_at, segment.3 AS parent
            FROM (SELECT arrayJoin(tree) AS issue)
            ARRAY JOIN issue.3 AS segment
        ) AS n ON n.issue_key = p.next
        WHERE (p.to_at IS NULL OR n.from_at < p.to_at) AND (n.to_at IS NULL OR n.to_at > p.from_at)
            AND NOT has(p.path, p.next) AND length(p.path) < 33
    )
SELECT now64(3, 'UTC') AS snapshot_at, queryID() AS snapshot_id, if(header = 1, count() OVER (), 0) AS snapshot_rows,
    project, issue_key, from_at, to_at, parent, root, depth, ancestors, started, start_at, start_actor_kind, start_actor_id
FROM (
    SELECT 1 AS header, '' AS project, '' AS issue_key, no_time AS from_at, CAST(no_time, 'Nullable(DateTime64(3, \'UTC\'))') AS to_at,
        '' AS parent, '' AS root, toUInt8(0) AS depth, CAST([], 'Array(String)') AS ancestors, false AS started, no_time AS start_at,
        '' AS start_actor_kind, '' AS start_actor_id
    UNION ALL
    SELECT 0, project, issue_key, from_at, until, parent, path[-1], toUInt8(length(path) - 1), arrayPopFront(path), false, no_time, '', ''
    FROM (
        SELECT project, issue_key, from_at, parent, path,
            if(next != '' AND NOT has(path, next) AND length(path) < 33
                    AND transform(next, tree_keys, arrayMap(key -> toUInt8(1), tree_keys), toUInt8(0)) = 1,
                if(to_at IS NULL, greatest(from_at, first_next), least(to_at, greatest(from_at, first_next))),
                to_at) AS until,
            transform(next, tree_keys, arrayMap(issue -> issue.3[1].1, tree), no_time) AS first_next
        FROM pieces
    )
    WHERE until IS NULL OR until > from_at
    UNION ALL
    SELECT 0, issue.2, issue.1, no_time, no_time, '', '', toUInt8(0), [], true, issue.5.1, toString(issue.5.2), issue.5.3
    FROM (SELECT arrayJoin(issues) AS issue)
    WHERE issue.4
)
SETTINGS max_threads = 2;

-- The first snapshot, which the migration stores with the refresh's own query, so that a read right
-- after the migration has one. TestTheTreeFactsMigrationStoresItsFirstSnapshotWithTheRefreshQuery
-- checks that the two queries are the same text.
INSERT INTO events.tree_fact_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, from_at, to_at, parent, root, depth, ancestors,
    started, start_at, start_actor_kind, start_actor_id)
WITH RECURSIVE
    toDateTime64(0, 3, 'UTC') AS no_time,
    (SELECT groupArray((issue_key, project, segments, started, first))
     FROM (
        SELECT project, issue_key,
            arraySort(fact -> (fact.1, fact.2), groupArrayIf((issued_at, event_id, parent), whole AND project = splitByChar('-', issue_key)[1])) AS facts,
            arrayFilter((fact, i) -> i = length(facts) OR fact.1 != facts[i + 1].1, facts, arrayEnumerate(facts)) AS lasts,
            arrayFilter((fact, i) -> i = 1 OR fact.3 != lasts[i - 1].3, lasts, arrayEnumerate(lasts)) AS changes,
            arrayMap((fact, i) -> (fact.1, if(i = length(changes), NULL, changes[i + 1].1), fact.3), changes, arrayEnumerate(changes)) AS segments,
            countIf(status = 'in_progress') > 0 AS started,
            argMinIf((issued_at, actor_kind, actor_id), (issued_at, event_id), status = 'in_progress') AS first
        FROM events.issue_facts FINAL
        GROUP BY project, issue_key
        HAVING notEmpty(segments) OR started
     )) AS issues,
    arrayFilter(issue -> notEmpty(issue.3), issues) AS tree,
    arrayMap(issue -> issue.1, tree) AS tree_keys,
    pieces AS (
        SELECT issue.1 AS issue_key, issue.2 AS project, segment.1 AS from_at, segment.2 AS to_at, segment.3 AS parent,
            [issue.1] AS path, segment.3 AS next
        FROM (SELECT arrayJoin(tree) AS issue)
        ARRAY JOIN issue.3 AS segment
        UNION ALL
        SELECT p.issue_key, p.project, greatest(p.from_at, n.from_at),
            if(p.to_at IS NULL, n.to_at, if(n.to_at IS NULL, p.to_at, least(p.to_at, n.to_at))),
            p.parent, arrayPushBack(p.path, p.next), n.parent
        FROM pieces AS p
        INNER JOIN (
            SELECT issue.1 AS issue_key, segment.1 AS from_at, segment.2 AS to_at, segment.3 AS parent
            FROM (SELECT arrayJoin(tree) AS issue)
            ARRAY JOIN issue.3 AS segment
        ) AS n ON n.issue_key = p.next
        WHERE (p.to_at IS NULL OR n.from_at < p.to_at) AND (n.to_at IS NULL OR n.to_at > p.from_at)
            AND NOT has(p.path, p.next) AND length(p.path) < 33
    )
SELECT now64(3, 'UTC') AS snapshot_at, queryID() AS snapshot_id, if(header = 1, count() OVER (), 0) AS snapshot_rows,
    project, issue_key, from_at, to_at, parent, root, depth, ancestors, started, start_at, start_actor_kind, start_actor_id
FROM (
    SELECT 1 AS header, '' AS project, '' AS issue_key, no_time AS from_at, CAST(no_time, 'Nullable(DateTime64(3, \'UTC\'))') AS to_at,
        '' AS parent, '' AS root, toUInt8(0) AS depth, CAST([], 'Array(String)') AS ancestors, false AS started, no_time AS start_at,
        '' AS start_actor_kind, '' AS start_actor_id
    UNION ALL
    SELECT 0, project, issue_key, from_at, until, parent, path[-1], toUInt8(length(path) - 1), arrayPopFront(path), false, no_time, '', ''
    FROM (
        SELECT project, issue_key, from_at, parent, path,
            if(next != '' AND NOT has(path, next) AND length(path) < 33
                    AND transform(next, tree_keys, arrayMap(key -> toUInt8(1), tree_keys), toUInt8(0)) = 1,
                if(to_at IS NULL, greatest(from_at, first_next), least(to_at, greatest(from_at, first_next))),
                to_at) AS until,
            transform(next, tree_keys, arrayMap(issue -> issue.3[1].1, tree), no_time) AS first_next
        FROM pieces
    )
    WHERE until IS NULL OR until > from_at
    UNION ALL
    SELECT 0, issue.2, issue.1, no_time, no_time, '', '', toUInt8(0), [], true, issue.5.1, toString(issue.5.2), issue.5.3
    FROM (SELECT arrayJoin(issues) AS issue)
    WHERE issue.4
)
SETTINGS max_threads = 2;

-- The tree at `at` from the newest whole snapshot: the row of each matched issue whose interval holds
-- `at` (an interval with no end holds every `at` from its start), read by the table's key. The
-- public scope cuts the same walk at its first issue of a project not marked public, as the live
-- public walk stops there, since the live public graph has no such issue and no link to one: the
-- issue before the cut is the root, and the links before it are the depth. A parent in such a project
-- shows empty, and an issue of such a project has no row.
--
-- newest_id and newest_at name the snapshot, and public_list the public projects, each a scalar
-- subquery of a String or a DateTime64, never an array or a tuple (the header says why), and every
-- read of events.tree_fact_rows requires a snapshot of the last day, which keeps it out of the
-- query condition cache. newest_id fails the read when no whole snapshot of the last day is left,
-- while ClickHouse analyses the query, so no filter of a reader can skip the check.
CREATE OR REPLACE VIEW events.issue_root_paths
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {scope:String} = 'public' AS public_only,
    {issues:String} AS pattern,
    {at:DateTime64(3, 'UTC')} AS read_at,
    (SELECT if(throwIf(count() = 0, 'events.tree_fact_rows holds no whole snapshot: see events.tree_fact_rows_refresh in system.view_refreshes') = 0,
            toString(argMax(snapshot_id, (snapshot_at, snapshot_id))), '')
     FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows))) AS newest_id,
    (SELECT max(snapshot_at) FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id)
     WHERE snapshot_id = newest_id) AS newest_at,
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
    WHERE snapshot_at = newest_at AND snapshot_id = newest_id AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
        AND project = splitByChar('-', pattern)[1] AND issue_key LIKE pattern
        AND from_at <= read_at AND (to_at IS NULL OR read_at < to_at)
        AND (NOT public_only OR has(public_keys, toString(project)))
)
WHERE throwIf(position(pattern, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%') = 0
ORDER BY issue_key;

-- Each issue's first start from the newest whole snapshot, found as events.issue_root_paths finds it.
-- A reader filters by project and issue_key, and the filter reaches the table's key.
CREATE OR REPLACE VIEW events.first_starts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT if(throwIf(count() = 0, 'events.tree_fact_rows holds no whole snapshot: see events.tree_fact_rows_refresh in system.view_refreshes') = 0,
            toString(argMax(snapshot_id, (snapshot_at, snapshot_id))), '')
     FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows))) AS newest_id,
    (SELECT max(snapshot_at) FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id)
     WHERE snapshot_id = newest_id) AS newest_at
SELECT project, issue_key, start_at AS at, start_actor_kind AS actor_kind, start_actor_id AS actor_id
FROM events.tree_fact_rows
WHERE snapshot_at = newest_at AND snapshot_id = newest_id AND snapshot_rows = 0 AND started AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY;

-- legion_dispatch_reader reads the stored rows, as it reads events.issue_facts; legion_reader reads
-- the trees and first starts through their _public views alone, whose grants
-- 20261222030200_tree_facts gave.
GRANT ON CLUSTER events SELECT ON events.tree_fact_rows TO legion_dispatch_reader;
