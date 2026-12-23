-- The pull requests Dispatch records as waiting for other pull requests, and the blocked-by edges
-- between issues they make: each pull request a merge bot group leaves out because it waits for
-- the layer below it (merge_bot.group_recorded, mergebotstore.RecordGroup), and each ready upper
-- layer of a GitHub stack that lends its rank to the open lower layer it waits for
-- (merge_window.stack_lending_changed, mergewindow's storeStackLending). Dispatch appends each on
-- every project that names the repository, with the whole set at its pass, and names the pull
-- requests by number alone; the issues are their credits' (events.pull_request_credits).
-- events.issue_blocked_by_edges, made by 20261222070702_acceptance_edges from the issues' own
-- blocked_by sets, takes these edges too. REFERENCE.md says what each object answers and what each
-- column holds.
--
-- Every statement can run again over what it made: CREATE ... IF NOT EXISTS, CREATE OR REPLACE
-- VIEW and a GRANT.

-- Each record of a repository's pull requests that wait for others, one row for each repository,
-- source and record: Dispatch appends the same record on each project that names the repository,
-- and the copies share the key, so FINAL keeps one. source is waits_for_layer (a merge bot group)
-- or stack_lending (the merge window's stack lending). sequence orders a source's records: a
-- group's judgement, or a lending pass's number, both from Dispatch's merge_window_judgements, so
-- the order holds whatever the replicas' clocks say, and two records of one time stay two; record
-- is the group's id (a recheck of the current judgement that records another group keeps the
-- judgement, a later pass time and its own id), empty for a lending. edges holds, by
-- position, (the waiting pull request, the pull request it waits for). Filled by
-- events.pull_request_prerequisite_records_mv from each insert into events.dispatch_events. Both
-- events are newer than the history load (events.dispatch_events_history), which holds none.
CREATE TABLE IF NOT EXISTS events.pull_request_prerequisite_records (
    repo LowCardinality(String),
    source LowCardinality(String),
    sequence UInt64,
    pass_at DateTime64(6, 'UTC'),
    record String,
    edges Array(Tuple(UInt64, UInt64)),
    event_id UInt64,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repo, source, sequence, pass_at, record)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_prerequisite_records_mv TO events.pull_request_prerequisite_records
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    lower(JSONExtractString(payload, 'repo')) AS repo,
    if(type = 'merge_bot.group_recorded', 'waits_for_layer', 'stack_lending') AS source,
    if(type = 'merge_bot.group_recorded', JSONExtractUInt(payload, 'judgement'), JSONExtractUInt(payload, 'pass')) AS sequence,
    parseDateTime64BestEffort(JSONExtractString(payload, 'pass_at'), 6, 'UTC') AS pass_at,
    if(type = 'merge_bot.group_recorded', JSONExtractString(payload, 'group'), '') AS record,
    if(type = 'merge_bot.group_recorded',
        arrayMap(w -> (JSONExtractUInt(w, 'number'), JSONExtractUInt(w, 'behind')), JSONExtractArrayRaw(payload, 'waits')),
        arrayMap(l -> (JSONExtractUInt(l, 'lender'), JSONExtractUInt(l, 'lower')), JSONExtractArrayRaw(payload, 'lending'))) AS edges,
    event_id,
    written_at
FROM events.dispatch_events
WHERE issue_key = '' AND type IN ('merge_bot.group_recorded', 'merge_window.stack_lending_changed');

-- Each wait of a pull request for another, from the first record that holds it to the first later
-- record of its repository and source that does not, or to no end while it stays: each record is
-- the whole set at its pass, in the order of (sequence, pass_at, record), never of pass_at alone.
-- A wait ends no earlier than the latest pass of the records that hold it, from its start to its
-- end, so a record whose clock runs behind, or a run of them, ends it at that pass rather than
-- before it began. The tuples hold, by position: a record (pass_at, edges, event_id, sequence,
-- record); a start and its end (the start's index, the end's index, 0 for none); a wait
-- (pull_request, prerequisite, from_at, to_at, added_event_id, removed_event_id).
CREATE OR REPLACE VIEW events.pull_request_prerequisites
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repo, source, w.1 AS pull_request, w.2 AS prerequisite, w.3 AS from_at, w.4 AS to_at, toUInt8(w.4 IS NULL) AS open,
    w.5 AS added_event_id, w.6 AS removed_event_id
FROM (
    SELECT repo, source,
        arraySort(x -> (x.4, x.1, x.5), groupArray(CAST((pass_at, edges, event_id, sequence, record)
            AS Tuple(DateTime64(6, 'UTC'), Array(Tuple(UInt64, UInt64)), UInt64, UInt64, String)))) AS sets,
        arrayFlatten(arrayMap(p -> arrayMap(ik -> (p.1, p.2, sets[ik.1].1,
                    if(ik.2 = 0, NULL, toNullable(greatest(sets[ik.2].1,
                        arrayMax(x -> x.1, arraySlice(sets, ik.1, greatest(ik.2 - ik.1, 1)))))),
                    sets[ik.1].3, sets[ik.2].3),
                arrayMap(i -> (i, arrayFirstIndex((y, j) -> j > i AND NOT has(y.2, p), sets, arrayEnumerate(sets))),
                    arrayFilter(i -> has(sets[i].2, p) AND (i = 1 OR NOT has(sets[i - 1].2, p)), arrayEnumerate(sets)))),
            arraySort(arrayDistinct(arrayFlatten(arrayMap(x -> x.2, sets)))))) AS waits
    FROM events.pull_request_prerequisite_records FINAL
    GROUP BY repo, source
)
ARRAY JOIN waits AS w;

-- Each edge of an issue's blocked_by set (source blocked_by), as 20261222070702_acceptance_edges
-- reads it from the sets the issue's events carry; and each wait of a pull request for another
-- that Dispatch records (source waits_for_layer or stack_lending), as an edge from the waiting pull
-- request's issue to the issue of the pull request it waits for, each the issue its project's
-- newest credit names (events.pull_request_credits). A wait between two pull requests of one issue,
-- or of a pull request no issue is credited, makes no edge. The tuples of the first part hold, by
-- position: a set (at, event_id, blockers, writer); an edge (blocker, from_at, added_event_id,
-- added_by, to_at, removed_event_id, removed_by).
CREATE OR REPLACE VIEW events.issue_blocked_by_edges
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, e.1 AS blocker_key, splitByChar('-', e.1)[1] AS blocker_project, e.2 AS from_at, e.5 AS to_at,
    toUInt8(e.5 IS NULL) AS open, e.3 AS added_event_id, e.4 AS added_by, e.6 AS removed_event_id, e.7 AS removed_by,
    'blocked_by' AS source, '' AS repo, toUInt64(0) AS pull_request, toUInt64(0) AS blocker_pull_request
FROM (
    SELECT project, issue_key,
        arraySort(x -> (x.1, x.2), groupArrayIf(CAST((issued_at, event_id, blocked_by, concat(toString(actor_kind), ':', actor_id))
            AS Tuple(DateTime64(3, 'UTC'), UInt64, Array(String), String)), whole)) AS sets,
        arrayFlatten(arrayMap(b -> arrayMap(i -> (b, sets[i].1, sets[i].2, sets[i].4,
                    if(arrayFirstIndex((y, j) -> j > i AND NOT has(y.3, b), sets, arrayEnumerate(sets)) = 0, NULL,
                        toNullable(sets[arrayFirstIndex((y, j) -> j > i AND NOT has(y.3, b), sets, arrayEnumerate(sets))].1)),
                    sets[arrayFirstIndex((y, j) -> j > i AND NOT has(y.3, b), sets, arrayEnumerate(sets))].2,
                    sets[arrayFirstIndex((y, j) -> j > i AND NOT has(y.3, b), sets, arrayEnumerate(sets))].4),
                arrayFilter(i -> has(sets[i].3, b) AND (i = 1 OR NOT has(sets[i - 1].3, b)), arrayEnumerate(sets))),
            arraySort(arrayDistinct(arrayFlatten(arrayMap(x -> x.3, sets)))))) AS edges
    FROM events.issue_facts FINAL
    WHERE issue_key != '' AND whole
    GROUP BY project, issue_key
)
ARRAY JOIN edges AS e
UNION ALL
SELECT c.project AS project, c.issue_key AS issue_key, b.issue_key AS blocker_key, splitByChar('-', b.issue_key)[1] AS blocker_project,
    toDateTime64(p.from_at, 3, 'UTC') AS from_at,
    if(p.to_at IS NULL, CAST(NULL AS Nullable(DateTime64(3, 'UTC'))), toDateTime64(assumeNotNull(p.to_at), 3, 'UTC')) AS to_at,
    p.open AS open, p.added_event_id AS added_event_id,
    if(p.source = 'waits_for_layer', 'system:merge-bot', 'system:merge-window') AS added_by,
    p.removed_event_id AS removed_event_id,
    if(p.open = 1, '', if(p.source = 'waits_for_layer', 'system:merge-bot', 'system:merge-window')) AS removed_by,
    p.source AS source, p.repo AS repo, p.pull_request AS pull_request, p.prerequisite AS blocker_pull_request
FROM events.pull_request_prerequisites AS p
INNER JOIN events.pull_request_credits AS c ON c.repo = p.repo AND c.number = p.pull_request
INNER JOIN (
    SELECT repo, number, issue_key FROM events.pull_request_credits
    WHERE (repo, number) IN (SELECT repo, prerequisite FROM events.pull_request_prerequisites)
) AS b ON b.repo = p.repo AND b.number = p.prerequisite
WHERE c.issue_key != b.issue_key;

-- The view legion_reader reads: the one above, keeping the edges whose issue's project and
-- blocker's project are both marked public (events.public_projects). Made again so it takes the
-- view's new columns.
CREATE OR REPLACE VIEW events.issue_blocked_by_edges_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_blocked_by_edges
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND blocker_project IN (SELECT project_key FROM events.public_projects);

-- legion_dispatch_reader reads the records and the waits; legion_reader reads them only as edges,
-- through events.issue_blocked_by_edges_public, since they name repositories and pull requests of
-- projects not marked public (20261217065554_events_store says why each statement runs ON CLUSTER
-- events).
GRANT ON CLUSTER events SELECT ON events.pull_request_prerequisite_records, SELECT ON events.pull_request_prerequisites
    TO legion_dispatch_reader;
