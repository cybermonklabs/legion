-- A batch of 250: the timeline refresh (events.issue_timeline_rows_refresh) computes at most 250
-- stale issues a run, not 2,000 (INFRA-979 row 9). After the load of Dispatch's history, a batch of
-- 2,000 needed more memory than the refresh's definer, legion_schema, may use for one query in
-- production (max_memory_usage 4,000,000,000 bytes, 3.73 GiB), so from 2026-12-25 06:33Z every run
-- failed and the stored timeline stopped. Measured that night (TELEMETRY), the refresh's SELECT
-- used 1.70 GiB for 100 issues, 1.65 to 3.72 GiB for 500 depending on the issues, 5.17 GiB for
-- 1,000 and over 7.46 GiB for 2,000; no single issue used over 733 MiB. A batch of 500 reached the
-- limit, so the batch is 250, and a burst, such as a load of history, takes a refresh per 250
-- issues.
--
-- The query is that of 20261224013000_issue_lives_starting_state with four numbers changed: it
-- reads the first 251 stale issues (LIMIT 251), computes the first 250 (arraySlice(stale, 1, 250))
-- and, where more than 250 are stale (length(stale) > 250), moves the mark to the 251st issue's
-- first stale row (stale[251].3). Its period, its definer and its settings do not change. At
-- 2026-12-25 07:20:57Z production's refresh was given the same four changes by hand (ALTER TABLE
-- ... MODIFY QUERY), on the query of 20261223060000_stored_ci_segments it ran then, so once
-- production has applied 20261224013000 and this migration its refresh has this query. A deploy
-- that applies 20261224013000 without this migration sets the batch back to 2,000. The statement
-- can run again, as any MODIFY QUERY to the query a view has can.
ALTER TABLE events.issue_timeline_rows_refresh MODIFY QUERY
WITH
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    (SELECT max(through) FROM events.issue_timeline_rows) AS mark,
    (SELECT groupArray((p, k, first)) FROM (
        SELECT c.project AS p, c.issue_key AS k, min((c.changed_at, toString(c.project), c.issue_key)) AS first
        FROM events.timeline_changes AS c
        LEFT JOIN (
            SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_timeline_rows
            WHERE (project, issue_key) IN (SELECT project, issue_key FROM events.timeline_changes
                WHERE changed_at >= mark.1 AND (changed_at, toString(project), issue_key) >= mark)
            GROUP BY project, issue_key
        ) AS s ON s.project = c.project AND s.issue_key = c.issue_key
        WHERE c.changed_at >= mark.1 AND (c.changed_at, toString(c.project), c.issue_key) >= mark
            AND c.changed_at > s.computed_at - INTERVAL 10 SECOND
        GROUP BY p, k
        ORDER BY first
        LIMIT 251)
    ) AS stale,
    arraySlice(stale, 1, 250) AS batch,
    -- The batch as the set forms' parameter takes it. A parameterized view's argument is a literal or
    -- a scalar subquery, not an expression (UNKNOWN_QUERY_PARAMETER), so this is a scalar subquery
    -- of the batch, computed once.
    (SELECT arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)), batch)) AS batch_issues,
    if(length(stale) > 250, stale[251].3, (now64(3, 'UTC') - INTERVAL 10 SECOND, '', '')) AS through
SELECT project, issue_key, groupArrayArray(visit_rows) AS visits, arraySort(x -> x.2, groupArrayArray(segment_rows)) AS segments,
    groupArrayArray(lives)[1] AS life, groupArrayArray(span_rows) AS spans, groupArrayArray(pull_request_rows) AS pull_requests,
    groupArrayArray(claim_rows) AS segment_claims, through, now64(3, 'UTC') AS computed_at
FROM (
    SELECT project, issue_key, groupArray(tuple(* EXCEPT (project, issue_key))) AS visit_rows, [] AS segment_rows, [] AS lives,
        [] AS span_rows, [] AS pull_request_rows, [] AS claim_rows
    FROM events.stage_visits
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], groupArray(tuple(* EXCEPT (project, issue_key))), [], [], [], []
    FROM events.issue_intervals
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], [], [(issue_type, filed_at, if(done_count > 0, done_at, NULL))], [], [], []
    FROM events.issue_lives
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    UNION ALL
    -- The spans, and the root's waits on a person's review of a spec version as claims (rank 3).
    SELECT project, issue_key, [], [], [], groupArray(tuple(* EXCEPT (project, issue_key))), [],
        groupArrayIf((started_at, ifNull(ended_at, no_end), toUInt8(3)), field = 'waitingOn' AND value = 'gate')
    FROM events.issue_state_spans
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    -- The pull requests, and their stays in the merge queue as claims (rank 2).
    SELECT project, issue_key, [], [], [], [], groupArray(tuple(* EXCEPT (project, issue_key))),
        arrayFlatten(groupArray(arrayMap(s -> (s.1, ifNull(s.2, no_end), toUInt8(2)), queue_stays)))
    FROM events.issue_pull_requests
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    -- Closed design gates as claims (rank 3).
    SELECT project, issue_key, [], [], [], [], [], arrayMap(h -> (h.1, h.2, toUInt8(3)), holds)
    FROM events.issue_design_gate_holds_of(issues = batch_issues)
    UNION ALL
    SELECT tupleElement(x, 1), tupleElement(x, 2), [], [], [], [], [], [] FROM (SELECT arrayJoin(batch) AS x)
    UNION ALL
    SELECT project, issue_key, [], [], [], [], [], [] FROM events.dispatch_events WHERE cityHash64(event_id, payload) = 0
)
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0;
