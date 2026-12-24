-- What an issue's work was accepted and delivered by, apart from its merges and its move to done,
-- and what blocked it when: each result recorded against a check of the issue's Verification
-- document, with its retraction; each deploy Dispatch announced on the issue; and each edge of the
-- issue's blocked_by set, from the event that added it to the event that removed it. REFERENCE.md
-- says what each view answers and what each column holds.
--
-- The views are plain per-issue views, as the timeline's (20261222030000_issue_timeline) are: a
-- reader names the issues in its WHERE, by project and issue key, and ClickHouse moves that filter
-- into events.issue_facts, which each view reads by its sort key, because each view groups by project
-- and issue_key.
--
-- Each view runs as its definer and reads every project's rows: legion_dispatch_reader reads it.
-- Its twin <view>_public keeps only the rows of projects marked public (events.public_projects), and
-- legion_reader reads that twin alone.
--
-- Every statement can run again over what it made: ALTER ... ADD COLUMN IF NOT EXISTS, CREATE OR
-- REPLACE VIEW and a GRANT.

-- The facts of Dispatch's result and deploy events, as columns of events.issue_facts computed from
-- each event's payload as the timeline's columns are, empty (0, or NULL for a time) for any other
-- type:
--   result.recorded and result.retracted (api/results.go and results_retract.go, appended on the
--     check's issue): result_id; result_issue, the issue the result was recorded on, which is the
--     check's issue or one under it; result_check, the check's block id; result_commit, the commit
--     the check ran at; and for result.recorded alone result_check_version, result_when (the check's
--     when: before_merge, after_merge, ...), result_verdict and result_role, and for
--     result.retracted alone result_retract_reason. The payload carries no observed text, surface,
--     run or negative control: those stay in Dispatch.
--   deploy.recorded (delivery/deploy_fan_out.go, appended on each open issue that holds a live
--     production or graph result of the deploy's program, and on no other): deploy_repo,
--     deploy_program, deploy_commit, deploy_at (the deployment time) and deploy_source (route or
--     delivery_run). The payload carries no URL, run or generation.
--   issue.deployed (delivery/deployed.go, appended on the issue of a merged pull request a
--     production run shipped): deploy_repo, deploy_pull_request, deploy_run_id and deploy_at (the
--     run's production job's completion).
-- A row an earlier migration stored has these columns empty: REFERENCE.md gives the statements an
-- agent runs once to compute them again from the stored events.
ALTER TABLE events.issue_facts
    ADD COLUMN IF NOT EXISTS result_id String DEFAULT if(type IN ('result.recorded', 'result.retracted'),
        JSONExtractString(payload, 'result_id'), ''),
    ADD COLUMN IF NOT EXISTS result_issue String DEFAULT if(type IN ('result.recorded', 'result.retracted'),
        JSONExtractString(payload, 'issue'), ''),
    ADD COLUMN IF NOT EXISTS result_check String DEFAULT if(type IN ('result.recorded', 'result.retracted'),
        JSONExtractString(payload, 'check_block_id'), ''),
    ADD COLUMN IF NOT EXISTS result_check_version UInt32 DEFAULT if(type = 'result.recorded',
        toUInt32(JSONExtractUInt(payload, 'check_version')), 0),
    ADD COLUMN IF NOT EXISTS result_when LowCardinality(String) DEFAULT if(type = 'result.recorded',
        JSONExtractString(payload, 'when'), ''),
    ADD COLUMN IF NOT EXISTS result_verdict LowCardinality(String) DEFAULT if(type = 'result.recorded',
        JSONExtractString(payload, 'verdict'), ''),
    ADD COLUMN IF NOT EXISTS result_role LowCardinality(String) DEFAULT if(type = 'result.recorded',
        JSONExtractString(payload, 'role'), ''),
    ADD COLUMN IF NOT EXISTS result_commit String DEFAULT if(type IN ('result.recorded', 'result.retracted'),
        JSONExtractString(payload, 'commit_sha'), ''),
    ADD COLUMN IF NOT EXISTS result_retract_reason String DEFAULT if(type = 'result.retracted',
        JSONExtractString(payload, 'reason'), ''),
    ADD COLUMN IF NOT EXISTS deploy_repo LowCardinality(String) DEFAULT if(type IN ('deploy.recorded', 'issue.deployed'),
        JSONExtractString(payload, 'repo'), ''),
    ADD COLUMN IF NOT EXISTS deploy_program LowCardinality(String) DEFAULT if(type = 'deploy.recorded',
        JSONExtractString(payload, 'program'), ''),
    ADD COLUMN IF NOT EXISTS deploy_commit String DEFAULT if(type = 'deploy.recorded',
        JSONExtractString(payload, 'commit'), ''),
    ADD COLUMN IF NOT EXISTS deploy_at Nullable(DateTime64(3, 'UTC')) DEFAULT multiIf(
        type = 'deploy.recorded', parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'deployed_at'), 3, 'UTC'),
        type = 'issue.deployed', parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'completed_at'), 3, 'UTC'),
        NULL),
    ADD COLUMN IF NOT EXISTS deploy_source LowCardinality(String) DEFAULT if(type = 'deploy.recorded',
        JSONExtractString(payload, 'source'), ''),
    ADD COLUMN IF NOT EXISTS deploy_pull_request UInt64 DEFAULT if(type = 'issue.deployed',
        JSONExtractUInt(payload, 'number'), 0),
    ADD COLUMN IF NOT EXISTS deploy_run_id UInt64 DEFAULT if(type = 'issue.deployed',
        JSONExtractUInt(payload, 'run_id'), 0);

-- Each result recorded against a check of the issue's Verification document, from any issue, once by
-- its result id, with its retraction where one was recorded (Dispatch records at most one, and a
-- retracted result proves nothing). Dispatch appends both events on the check's issue, so the issue
-- here is the check's; recorded_on is the issue the result was recorded on. A retraction whose result
-- the store does not hold gives no row. The tuples hold, by position: a result (result_id,
-- recorded_at, event_id, recorded_on, check, check_version, when, verdict, role, commit, recorded_by)
-- and a retraction (result_id, retracted_at, event_id, retracted_by, reason).
CREATE OR REPLACE VIEW events.issue_check_results
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, r.5 AS check_id, r.6 AS check_version, r.7 AS check_when, r.1 AS result_id, r.4 AS recorded_on,
    r.8 AS verdict, r.9 AS role, r.10 AS commit_sha, r.2 AS recorded_at, r.11 AS recorded_by, r.3 AS event_id,
    toUInt8(t.1 != '') AS retracted, if(t.1 = '', NULL, toNullable(t.2)) AS retracted_at, t.4 AS retracted_by,
    t.5 AS retract_reason
FROM (
    SELECT project, issue_key,
        arraySort(x -> (x.2, x.3), groupArrayIf(CAST((result_id, issued_at, event_id, result_issue, result_check, result_check_version,
                toString(result_when), toString(result_verdict), toString(result_role), result_commit, concat(toString(actor_kind), ':', actor_id))
            AS Tuple(String, DateTime64(3, 'UTC'), UInt64, String, String, UInt32, String, String, String, String, String)),
            type = 'result.recorded')) AS recorded,
        arraySort(x -> (x.2, x.3), groupArrayIf(CAST((result_id, issued_at, event_id, concat(toString(actor_kind), ':', actor_id),
                result_retract_reason)
            AS Tuple(String, DateTime64(3, 'UTC'), UInt64, String, String)),
            type = 'result.retracted')) AS retractions,
        arrayMap(y -> arrayFirst(z -> z.1 = y.1, retractions), recorded) AS retraction_of
    FROM events.issue_facts FINAL
    WHERE issue_key != '' AND type IN ('result.recorded', 'result.retracted') AND result_id != ''
    GROUP BY project, issue_key
)
ARRAY JOIN recorded AS r, retraction_of AS t;

-- Each deploy Dispatch announced on the issue, and each production run that shipped one of its pull
-- requests: a deploy.recorded, which Dispatch appends on each open issue holding a live production
-- or graph result of the deploy's program when the deploy is recorded, and an issue.deployed, which
-- the delivery timeline appends on the issue of a merged pull request once a production run ships
-- it. current is 1 for the newest deploy.recorded of its repository and program on the issue (the
-- greatest deployed_at, then the newest event): the program's deployed build as the issue last heard
-- of it. A deploy of a program the issue holds no live result of, or recorded while the issue was
-- closed, is announced nowhere on it. The tuples hold, by position: (type, repo, program, commit,
-- deployed_at, source, pull_request, run_id, announced_at, event_id, recorded_by).
CREATE OR REPLACE VIEW events.issue_deploys
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, d.1 AS type, d.2 AS repo, d.3 AS program, d.4 AS commit_sha, d.5 AS deployed_at, d.6 AS source,
    d.7 AS pull_request, d.8 AS run_id, d.9 AS announced_at, d.11 AS recorded_by, d.10 AS event_id, toUInt8(c) AS current
FROM (
    SELECT project, issue_key,
        arraySort(x -> (x.9, x.10), groupArray(CAST((toString(type), toString(deploy_repo), toString(deploy_program), deploy_commit,
                deploy_at, toString(deploy_source), deploy_pull_request, deploy_run_id, issued_at, event_id,
                concat(toString(actor_kind), ':', actor_id))
            AS Tuple(String, String, String, String, Nullable(DateTime64(3, 'UTC')), String, UInt64, UInt64, DateTime64(3, 'UTC'), UInt64, String)))) AS deploys,
        -- Whether each is the newest deploy.recorded of its repository and program: none of theirs
        -- has a later deployed_at, or the same one and a later event.
        arrayMap(d -> d.1 = 'deploy.recorded' AND NOT arrayExists(y -> y.1 = 'deploy.recorded' AND y.2 = d.2 AND y.3 = d.3
                AND (ifNull(y.5, toDateTime64(0, 3, 'UTC')), y.10) > (ifNull(d.5, toDateTime64(0, 3, 'UTC')), d.10), deploys),
            deploys) AS currents
    FROM events.issue_facts FINAL
    WHERE issue_key != '' AND type IN ('deploy.recorded', 'issue.deployed')
    GROUP BY project, issue_key
)
ARRAY JOIN deploys AS d, currents AS c;

-- Each edge of an issue's blocked_by set, from the event that put the blocker in the set to the
-- event that took it out, or to no end while it stays: every issue.created, issue.updated and
-- issue.closed carries the whole issue after its write, its blocked_by among it, so an edge's
-- history is the sets those events carry in the order Dispatch wrote them (issued_at, then
-- event_id). Dispatch keeps a blocked_by edge as a link between two issues (issue_links, kind
-- blocked_by, whose target is an issue key), so a blocker is always an issue key: a pull request
-- blocks an issue only through the issue it is credited to. A stacked prerequisite recorded as a
-- blocker keeps its edge after it is removed, with when it was added and removed, and by whom. The
-- tuples hold, by position: a set (at, event_id, blockers, writer); an edge (blocker, from_at,
-- added_event_id, added_by, to_at, removed_event_id, removed_by).
CREATE OR REPLACE VIEW events.issue_blocked_by_edges
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, e.1 AS blocker_key, splitByChar('-', e.1)[1] AS blocker_project, e.2 AS from_at, e.5 AS to_at,
    toUInt8(e.5 IS NULL) AS open, e.3 AS added_event_id, e.4 AS added_by, e.6 AS removed_event_id, e.7 AS removed_by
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
ARRAY JOIN edges AS e;

-- The views legion_reader reads: each view above, keeping the rows of projects marked public
-- (events.public_projects); an edge, only where its blocker's project is public too. A reader's filter
-- on project and issue_key reaches through each to the view under it.
CREATE OR REPLACE VIEW events.issue_check_results_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_check_results
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_deploys_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_deploys
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_blocked_by_edges_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_blocked_by_edges
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND blocker_project IN (SELECT project_key FROM events.public_projects);

-- legion_dispatch_reader reads every view of this file, legion_reader the public views alone
-- (20261217065554_events_store says why each statement runs ON CLUSTER events, and the timeline
-- migration why each GRANT names many views).
GRANT ON CLUSTER events SELECT ON events.issue_check_results, SELECT ON events.issue_deploys, SELECT ON events.issue_blocked_by_edges
    TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.issue_check_results_public, SELECT ON events.issue_deploys_public,
    SELECT ON events.issue_blocked_by_edges_public
    TO legion_reader, legion_dispatch_reader;
