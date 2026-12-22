-- REFERENCE.md gives the one-time issue_facts fill. New inserts already supply payload.
ALTER TABLE events.issue_facts ADD COLUMN IF NOT EXISTS parent String DEFAULT if(whole, JSONExtractString(payload, 'parent'), '');

-- Read the current edges once, including projects outside the seed pattern. Store the sorted
-- issue keys and their parent indexes in arrays, so a walk neither rescans facts for each link
-- nor does a linear search for a parent. Expand to rows only after walking the matched issues.
-- A scalar subquery keeps the graph constant during the array lambdas. An ordinary FROM
-- would replicate the entire captured array for each edge.
CREATE OR REPLACE VIEW events.issue_root_paths
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT toLowCardinality(result.1) AS project, result.2 AS issue_key, result.3 AS parent,
    result.4 AS root, result.5 AS depth
FROM (
    WITH
        {scope:String} = 'public' AS public_only,
        splitByChar('-', {issues:String})[1] AS seed_project,
        (
            SELECT arraySort(edge -> edge.1, groupArray((issue_key, project, parent_key)))
            FROM (
                SELECT project, issue_key, argMax(parent, (issued_at, event_id)) AS latest_parent,
                    if(public_only AND splitByChar('-', latest_parent)[1] NOT IN (SELECT project_key FROM events.public_projects), '', latest_parent) AS parent_key
                FROM events.issue_facts FINAL
                WHERE whole AND issued_at <= {at:DateTime64(3, 'UTC')}
                    AND project = splitByChar('-', issue_key)[1]
                    AND (NOT public_only OR project IN (SELECT project_key FROM events.public_projects))
                GROUP BY project, issue_key
            )
        ) AS graph,
        arrayMap(edge -> edge.1, graph) AS keys,
        arrayMap(edge -> toUInt32(indexOfAssumeSorted(keys, edge.3)), graph) AS links,
        arrayFilter((seed, edge) -> edge.2 = seed_project AND edge.1 LIKE {issues:String}, arrayEnumerate(graph), graph) AS seeds,
        arrayMap(seed -> arrayFold((path, step) ->
            if(links[path[-1]] = 0 OR has(path, links[path[-1]]), path, arrayPushBack(path, links[path[-1]])),
            range(32), [seed]), seeds) AS paths
    SELECT arrayMap((seed, path) -> (graph[seed].2, keys[seed], graph[seed].3, keys[path[-1]], toUInt8(length(path) - 1)), seeds, paths) AS results
    WHERE throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%') = 0
)
ARRAY JOIN results AS result;

CREATE OR REPLACE VIEW events.issue_roots
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_root_paths(issues = {issues:String}, at = {at:DateTime64(3, 'UTC')}, scope = 'all');

-- A public walk must not show a private ancestor or count links through one, even when the
-- seed issue is public. Filter the graph before the walk, not just the results afterward.
CREATE OR REPLACE VIEW events.issue_roots_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_root_paths(issues = {issues:String}, at = {at:DateTime64(3, 'UTC')}, scope = 'public');

CREATE OR REPLACE VIEW events.first_starts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, first.1 AS at, toLowCardinality(first.2) AS actor_kind, first.3 AS actor_id
FROM (
    SELECT project, issue_key, argMin((issued_at, actor_kind, actor_id), (issued_at, event_id)) AS first
    FROM events.issue_facts FINAL
    WHERE status = 'in_progress'
    GROUP BY project, issue_key
);

CREATE OR REPLACE VIEW events.first_starts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.first_starts
WHERE project IN (SELECT project_key FROM events.public_projects);

GRANT ON CLUSTER events SELECT ON events.issue_root_paths, SELECT ON events.issue_roots, SELECT ON events.first_starts,
    SELECT ON events.issue_roots_public, SELECT ON events.first_starts_public TO legion_dispatch_reader;
GRANT ON CLUSTER events SELECT ON events.issue_roots_public, SELECT ON events.first_starts_public TO legion_reader;
