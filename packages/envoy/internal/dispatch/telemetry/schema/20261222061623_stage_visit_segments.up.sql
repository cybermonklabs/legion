-- Each stage visit's time cut into segments by what held the issue's work at each moment, with no
-- overlap, so a visit's segments add up to its length. A moment of a visit (events.stage_visits, as
-- the issue's stored row holds it, from its start to its end, or to now while it is open) takes the
-- first of these that covers it:
--   1. ci: CI on the issue's pull requests: a closed job's runner queue and its execution, and a
--      completed workflow attempt with no captured job, the intervals events.issue_ci_summary
--      unions (its rules, restated below), so a visit's ci seconds are that view's observed queue,
--      run and unsplit seconds inside the visit;
--   2. merge_queue: a credited pull request's stay in the merge queue (events.issue_pull_requests'
--      queue_stays), to no end while it stays;
--   3. spec_lock: the daemon holding the issue's work on its spec: a closed design gate of any
--      step (the state lane's designGate change, value closed), to the gate's next change of that
--      step or to the issue's next designGate change that names no step, whichever comes first,
--      and the root waiting on a person's review of a spec version (waitingOn, kind gate);
--   4. other: the rest of the visit.
-- One row per visit with a start and per segment, the four segments of every such visit, a
-- segment no moment takes with 0 seconds; a visit whose start is missing has no length to split
-- and no row. spans holds the segment's pieces of the visit, in order, so a reader can cut the
-- other segment again by sources of its own. private_repo_count is the issue's credited pull
-- requests' private repositories: the public view leaves out an issue with any.
--
-- The view is parameterized by project and issue_key, as the CI views it reads are. It reads the
-- visits from the issue's stored row (events.issue_timeline_rows, by key), not from the live
-- events.stage_visits, whose analysis inside a parameterized view would take its second of 2 CPUs
-- at each read: the visits are as the refresh last computed them (computed_at), and an issue no
-- refresh has stored yet has no row. The issue's claims on its time come from one row of UNION ALL
-- parts, aggregated with no GROUP BY, so the row exists even when no part has a claim; each visit
-- is cut by them in arrays, the way events.issue_intervals cuts an issue's open time. A claim is a
-- tuple (from, to, rank), and an open claim runs to no_end, past any visit's end.
CREATE OR REPLACE VIEW events.stage_visit_segments
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    'Tuple(from_at DateTime64(3, \'UTC\'), to_at DateTime64(3, \'UTC\'), rank UInt8)' AS claim_row,
    ['ci', 'merge_queue', 'spec_lock', 'other'] AS kinds
SELECT project, issue_key, stage, visit, vid, started_at, ended_at, open, sessions, computed_at,
    kinds[k] AS segment,
    arraySum(arrayMap(r -> dateDiff('millisecond', r.1, r.2), arrayFilter(r -> r.3 = k, runs))) / 1000 AS seconds,
    dateDiff('millisecond', t0, t1) / 1000 AS visit_seconds,
    CAST(arrayMap(r -> (r.1, r.2), arrayFilter(r -> r.3 = k, runs)), 'Array(Tuple(DateTime64(3, \'UTC\'), DateTime64(3, \'UTC\')))') AS spans,
    private_repo_count
FROM (
    SELECT v.project AS project, v.issue_key AS issue_key, v.stage AS stage, v.visit AS visit, v.vid AS vid,
        v.started_at AS started_at, v.ended_at AS ended_at, v.open AS open, v.sessions AS sessions, v.computed_at AS computed_at,
        c.private_repo_count AS private_repo_count,
        assumeNotNull(v.started_at) AS t0,
        greatest(t0, ifNull(v.ended_at, as_of)) AS t1,
        -- The visit's cuts: its ends and every claim's ends inside it. A claim covers each piece
        -- between two cuts whole or not at all, so the piece's start tells.
        arraySort(arrayDistinct(arrayConcat([t0, t1], arrayFilter(t -> t > t0 AND t < t1,
            arrayConcat(arrayMap(x -> x.from_at, c.claims), arrayMap(x -> x.to_at, c.claims)))))) AS cuts,
        arrayMap(j -> arrayMin(arrayConcat([toUInt8(4)],
                arrayMap(x -> x.rank, arrayFilter(x -> x.from_at <= cuts[j] AND x.to_at > cuts[j], c.claims)))),
            range(1, length(cuts))) AS ranks,
        -- Neighbouring pieces of one rank are one run: (from, to, rank).
        arrayFilter(j -> j = 1 OR ranks[j] != ranks[j - 1], arrayEnumerate(ranks)) AS firsts,
        arrayMap(n -> (cuts[firsts[n]], cuts[if(n = length(firsts), length(cuts), firsts[n + 1])], ranks[firsts[n]]),
            arrayEnumerate(firsts)) AS runs
    FROM (
        SELECT project, issue_key, s.stage AS stage, s.visit AS visit, s.vid AS vid, s.started_at AS started_at,
            s.ended_at AS ended_at, s.open AS open, s.sessions AS sessions, computed_at
        FROM events.issue_timeline_rows FINAL
        ARRAY JOIN visits AS s
        WHERE project = {project:String} AND issue_key = {issue_key:String} AND s.started_at IS NOT NULL
    ) AS v
    CROSS JOIN (
        SELECT groupArrayArray(part_claims) AS claims, sum(part_private) AS private_repo_count
        FROM (
            -- 1. CI, as events.issue_ci_summary reads it: each job, and each workflow attempt
            -- that no captured job of its run can belong to (a job of the same attempt number or
            -- of none can, and any job of the run can belong to an attempt with no number).
            SELECT groupArray(CAST((ci.1, ci.2, 1), claim_row)) AS part_claims, toUInt64(0) AS part_private
            FROM (
                SELECT arrayJoin(arrayFilter(x -> x.3, [
                    -- A closed job's runner queue: to its start, or for a job that did not run
                    -- and was not skipped, to its completion.
                    (ifNull(queued_at, no_end), ifNull(queue_end, no_end),
                        ifNull(observation = 'job' AND NOT is_open AND queued_at IS NOT NULL AND queue_end IS NOT NULL
                            AND queue_end >= queued_at, false)),
                    -- A closed job's execution.
                    (ifNull(started_at, no_end), ifNull(completed_at, no_end),
                        ifNull(observation = 'job' AND NOT is_open AND NOT did_not_run AND started_at IS NOT NULL
                            AND completed_at IS NOT NULL AND completed_at >= started_at, false)),
                    -- A completed jobless workflow attempt, from its start (else its queue time).
                    (ifNull(ifNull(started_at, queued_at), no_end), ifNull(completed_at, no_end),
                        ifNull(observation = 'run' AND status = 'completed' AND ifNull(started_at, queued_at) IS NOT NULL
                            AND completed_at IS NOT NULL AND completed_at >= ifNull(started_at, queued_at), false))])) AS ci
                FROM (
                    SELECT *, if(observation = 'job' AND NOT is_open, if(did_not_run, if(conclusion != 'skipped', completed_at, NULL), started_at), NULL) AS queue_end
                    FROM (
                        SELECT *, groupUniqArrayIf(attempt, observation = 'job') OVER (PARTITION BY repo, number, run_id) AS job_attempts
                        FROM (
                            SELECT repo, number, 'job' AS observation, run_id, ifNull(run_attempt, toUInt32(0)) AS attempt,
                                status, conclusion, queued_at, started_at, completed_at, is_open, did_not_run
                            FROM events.issue_ci_jobs(project = {project:String}, issue_key = {issue_key:String})
                            UNION ALL
                            SELECT repo, number, 'run', run_id, ifNull(run_attempt, toUInt32(0)),
                                status, conclusion, queued_at, started_at, completed_at, toUInt8(completed_at IS NULL), toUInt8(0)
                            FROM events.issue_ci_runs(project = {project:String}, issue_key = {issue_key:String})
                        )
                    )
                    WHERE observation = 'job' OR empty(job_attempts)
                        OR (attempt != 0 AND NOT has(job_attempts, attempt) AND NOT has(job_attempts, 0))
                )
            )
            UNION ALL
            -- 2. Each stay of a credited pull request in the merge queue.
            SELECT arrayFlatten(groupArray(arrayMap(s -> CAST((s.1, ifNull(s.2, no_end), 2), claim_row), queue_stays))), toUInt64(0)
            FROM events.issue_pull_requests
            WHERE project = {project:String} AND issue_key = {issue_key:String}
            UNION ALL
            -- 3. Each closed design gate, ended at the issue's next designGate change that names no
            -- step where that comes before the gate's own next change, and each wait of the root
            -- on a person's review of a spec version.
            SELECT arrayConcat(
                    arrayMap(g -> CAST((g.1, least(ifNull(g.2, no_end), arrayMin(arrayConcat([no_end], arrayFilter(o -> o > g.1, stepless)))), 3), claim_row),
                        gates),
                    arrayMap(w -> CAST((w.1, ifNull(w.2, no_end), 3), claim_row), waits)), toUInt64(0)
            FROM (
                SELECT groupArrayIf((started_at, ended_at), field = 'designGate' AND value = 'closed') AS gates,
                    groupArrayIf(started_at, field = 'designGate' AND step = '') AS stepless,
                    groupArrayIf((started_at, ended_at), field = 'waitingOn' AND value = 'gate') AS waits
                FROM events.issue_state_spans
                WHERE project = {project:String} AND issue_key = {issue_key:String}
                    AND field IN ('designGate', 'waitingOn')
            )
            UNION ALL
            -- The issue's credited pull requests in a private repository.
            SELECT CAST([], concat('Array(', claim_row, ')')), uniqExactIf(repo, repo IN (SELECT repository FROM events.private_repositories))
            FROM events.pull_request_credits
            WHERE project = {project:String} AND issue_key = {issue_key:String}
        )
    ) AS c
)
ARRAY JOIN arrayEnumerate(kinds) AS k;

-- A public project's visit segments, once Dispatch's first visibility snapshot says which
-- repositories are private, and only of an issue with no credited pull request in a private
-- repository: its CI and queue seconds would show a private repository's work.
CREATE OR REPLACE VIEW events.stage_visit_segments_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (private_repo_count)
FROM events.stage_visit_segments(project = {project:String}, issue_key = {issue_key:String})
WHERE private_repo_count = 0 AND project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0;

GRANT ON CLUSTER events SELECT ON events.stage_visit_segments TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.stage_visit_segments_public TO legion_reader, legion_dispatch_reader;
