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
--      step (the state lane's designGate change, value closed; older daemons), to the gate's next
--      change of that step or to the issue's next designGate change that names no step (to any
--      value, null among them), whichever comes first in the lane's order; a stepless designGate
--      change to closed (a daemon that keeps one gate per issue, when the owner's work starts
--      before the person's approval), to the issue's next stepless change to another value; and
--      the root waiting on a person's review of a spec version (waitingOn, kind gate; older
--      daemons);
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
-- parts, aggregated with no GROUP BY, so the row exists even when no part has a claim. A claim is a
-- tuple (from, to, rank), and an open claim runs to no_end, past any visit's end. Each visit is cut
-- by one sweep over its claims' ends, sorted once, as events.issue_ci_summary unions its
-- intervals: a running count of the claims of each rank open after each end, so the cost grows
-- with the claims, not with claims times ends (8,000 jobs give 16,000 claims).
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
        arrayFilter(x -> x.from_at < t1 AND x.to_at > t0, c.claims) AS inside,
        -- Each end of a claim inside the visit, with what it adds to the open claims of ranks 1, 2
        -- and 3, and the visit's own ends, sorted by time.
        arraySort(b -> b.1, arrayConcat([(t0, toInt64(0), toInt64(0), toInt64(0)), (t1, toInt64(0), toInt64(0), toInt64(0))],
            arrayMap(x -> (greatest(x.from_at, t0), toInt64(x.rank = 1), toInt64(x.rank = 2), toInt64(x.rank = 3)), inside),
            arrayMap(x -> (least(x.to_at, t1), -toInt64(x.rank = 1), -toInt64(x.rank = 2), -toInt64(x.rank = 3)), inside))) AS ends,
        arrayCumSum(arrayMap(b -> b.2, ends)) AS open_ci,
        arrayCumSum(arrayMap(b -> b.3, ends)) AS open_queue,
        arrayCumSum(arrayMap(b -> b.4, ends)) AS open_lock,
        -- The pieces between neighbouring ends, each of the first rank open after its start (4,
        -- other, where none is); a piece between two ends at one instant has no length and goes.
        arrayFilter(p -> p.2 > p.1, arrayMap(i -> (ends[i].1, ends[i + 1].1,
                toUInt8(multiIf(open_ci[i] > 0, 1, open_queue[i] > 0, 2, open_lock[i] > 0, 3, 4))),
            range(1, length(ends)))) AS pieces,
        -- Neighbouring pieces of one rank are one run: (from, to, rank). The pieces are contiguous,
        -- so a run ends where the next run's first piece starts.
        arrayFilter(j -> j = 1 OR pieces[j].3 != pieces[j - 1].3, arrayEnumerate(pieces)) AS firsts,
        arrayMap(n -> (pieces[firsts[n]].1, if(n = length(firsts), pieces[length(pieces)].2, pieces[firsts[n + 1]].1), pieces[firsts[n]].3),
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
            -- 3. Each closed design gate, read from the state lane itself as
            -- events.issue_state_spans reads it, but keeping every change, a change to null among
            -- them, in the lane's order (commit time, store, sequence, place in the event), so a
            -- change later in that order at the same instant counts after it:
            --   * a step's change to closed (older daemons, a gate per step) runs to the next
            --     designGate change of the same step or of no step, to any value;
            --   * a stepless change to closed (a daemon that keeps one gate per issue writes it once,
            --     when the owner's work starts before the person's approval) runs to the issue's next
            --     stepless change to another value: the person's approval opens it.
            SELECT arrayConcat(
                    arrayMap(i -> CAST((g[i].1,
                            if(arrayExists((x, j) -> j > i AND (x.5 = g[i].5 OR x.5 = ''), g, arrayEnumerate(g)),
                                arrayFirst((x, j) -> j > i AND (x.5 = g[i].5 OR x.5 = ''), g, arrayEnumerate(g)).1, no_end), 3), claim_row),
                        arrayFilter(i -> g[i].5 != '' AND g[i].6 = 'closed', arrayEnumerate(g))),
                    arrayMap(i -> CAST((g[i].1,
                            if(arrayExists((x, j) -> j > i AND x.5 = '' AND x.6 != 'closed', g, arrayEnumerate(g)),
                                arrayFirst((x, j) -> j > i AND x.5 = '' AND x.6 != 'closed', g, arrayEnumerate(g)).1, no_end), 3), claim_row),
                        arrayFilter(i -> g[i].5 = '' AND g[i].6 = 'closed', arrayEnumerate(g)))), toUInt64(0)
            FROM (
                SELECT arraySort(x -> (x.1, x.2, x.3, x.4), groupArray((at, state_id, seq, place, step, new_text))) AS g
                FROM (
                    SELECT at, state_id, seq, place, JSONExtractString(change, 'step') AS step,
                        if(JSONType(change, 'new') = 'String', JSONExtractString(change, 'new'), '') AS new_text
                    FROM events.legion_state_events FINAL
                    ARRAY JOIN JSONExtractArrayRaw(event, 'changes') AS change, arrayEnumerate(JSONExtractArrayRaw(event, 'changes')) AS place
                    WHERE kind = 'change' AND project = {project:String} AND issue_key = {issue_key:String}
                        AND JSONExtractString(change, 'field') = 'designGate'
                )
            )
            UNION ALL
            -- Each wait of the root on a person's review of a spec version.
            SELECT groupArray(CAST((started_at, ifNull(ended_at, no_end), 3), claim_row)), toUInt64(0)
            FROM events.issue_state_spans
            WHERE project = {project:String} AND issue_key = {issue_key:String} AND field = 'waitingOn' AND value = 'gate'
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
