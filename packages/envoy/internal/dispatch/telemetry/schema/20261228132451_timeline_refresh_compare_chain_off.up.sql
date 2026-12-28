-- The timeline refresh (events.issue_timeline_rows_refresh) plans its query without ClickHouse's
-- optimize_and_compare_chain pass. That pass adds comparisons that an AND chain implies; on the
-- layered timeline views the refresh reads (events.stage_visits above all), it held most of the
-- refresh's planning time: on ClickHouse 26.8.34.13 the refresh's SELECT over the timeline volume
-- fixture took 2.7 s of query analysis with the pass and 0.9 s without it, and read the same rows
-- (INFRA-9347). The pass changes no answer: it adds only conditions the chain implies.
--
-- The query is that of 20261225073000_timeline_refresh_batch with one setting added to its
-- SETTINGS. Its batch of 250, its mark, its period, its definer and its other settings do not
-- change. Like that migration, this one can run again.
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
)
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0, optimize_and_compare_chain = 0;
