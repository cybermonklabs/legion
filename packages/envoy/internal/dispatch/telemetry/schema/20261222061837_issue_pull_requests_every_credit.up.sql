-- Every pull request Dispatch credits to an issue is one of the issue's pull requests (INFRA-979
-- R62). events.issue_pull_requests (20261222030000_issue_timeline) joined the credits to GitHub's
-- deliveries with an INNER JOIN and kept a pull request only where a delivery gave it an event, so
-- a credited pull request with no delivery in the store (one GitHub sent before the store began
-- taking deliveries, 2026-12-17 23:41Z) was no row of its issue. The view now keeps every credit,
-- and a pull request with no delivery the rules read has GitHub's fields empty: each time and wait
-- NULL, no queue removal and no queue stay.
--
-- The join stays as it was written, the deliveries on the left and the credits on the right, and
-- becomes a RIGHT JOIN, which keeps every row of the right side. The readers' roles and the refresh
-- keep each join's right side as the view writes it (query_plan_join_swap_table = 0), so ClickHouse
-- still builds the join from the issue's credits, the side a reader's filter on project and
-- issue_key reaches, and reads the deliveries of those pull requests alone; a LEFT JOIN from the
-- credits would build it from every pull request's deliveries. The project, issue, repository and
-- number are the credit's, which a pull request with no delivery has too: the repository in lower
-- case, as GitHub's (events.pull_request_credit_events), so events.issue_pull_requests_public's
-- rule, which keeps out a repository of a project not marked public, reads it as before.
-- events.issue_pull_requests_public reads this view (SELECT *) and is unchanged.
CREATE OR REPLACE VIEW events.issue_pull_requests
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, repo, number,
    if(oi > 0, toNullable(ev[oi].1), NULL) AS opened_at,
    if(ri > 0, toNullable(ev[ri].1), NULL) AS reviewed_at,
    if(ai > 0, toNullable(ev[ai].1), NULL) AS approved_at,
    if(qi > 0, toNullable(ev[qi].1), NULL) AS queued_at,
    if(mi > 0, toNullable(ev[mi].1), NULL) AS merged_at,
    if(ci > 0, toNullable(ev[ci].1), NULL) AS closed_at,
    if(ri > 0 AND ai > 0, dateDiff('millisecond', ev[ri].1, ev[ai].1) / 1000, NULL) AS code_owner_wait_s,
    if(qi > 0 AND mi > 0, dateDiff('millisecond', ev[qi].1, ev[mi].1) / 1000, NULL) AS queue_wait_s,
    if(ri > 0 AND ai = 0 AND mi = 0 AND ci = 0, toNullable(ev[ri].1), NULL) AS awaiting_approval_since,
    if(notEmpty(stays) AND stays[-1].2 IS NULL AND mi = 0 AND ci = 0, toNullable(stays[-1].1), NULL) AS in_queue_since,
    removals AS queue_removals,
    stays AS queue_stays
FROM (
    SELECT c.project AS project, c.issue_key AS issue_key, toString(c.repo) AS repo, c.number AS number,
        -- Each delivery once, at its earliest copy (a copy can carry another delivery time), and
        -- of those, the ones the rules read; none where the store holds no delivery of it.
        arraySort(x -> (x.fact_key, x.at), groupUniqArrayMerge(d.deliveries)) AS copies,
        arrayFilter((x, i) -> x.event != '' AND (i = 1 OR x.fact_key != copies[i - 1].fact_key), copies, arrayEnumerate(copies)) AS kept,
        arraySort(x -> (x.1, x.2 != 'queued'), arrayMap(x -> (x.at, x.event, x.detail), kept)) AS ev,
        arrayFirstIndex(x -> x.2 = 'opened', ev) AS oi,
        arrayFirstIndex(x -> x.2 = 'merged', ev) AS mi,
        arrayFirstIndex(x -> x.2 = 'closed' AND mi = 0, ev) AS ci,
        toUInt32(length(arrayFilter(x -> x.2 = 'dequeued' AND x.3 != 'MERGE'
            AND NOT (mi > 0 AND x.1 <= ev[mi].1 AND dateDiff('millisecond', x.1, ev[mi].1) <= 1000), ev))) AS removals,
        arrayLastIndex(x -> x.2 = 'queued' AND (mi = 0 OR x.1 <= ev[mi].1), ev) AS qi,
        arrayLastIndex(x -> x.2 = 'reviewed' AND x.3 = 'approved' AND (qi = 0 OR x.1 <= ev[qi].1)
            AND (mi = 0 OR x.1 <= ev[mi].1), ev) AS ai,
        arrayLastIndex(x -> x.2 = 'reviewed' AND x.3 NOT IN ('approved', 'dismissed', 'pending')
            AND (ai = 0 OR x.1 <= ev[ai].1) AND (mi = 0 OR x.1 <= ev[mi].1), ev) AS ri,
        arrayMap(i -> (ev[i].1, if(arrayFirstIndex((y, j) -> j > i AND y.2 IN ('dequeued', 'merged', 'closed'), ev, arrayEnumerate(ev)) = 0,
                CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                toNullable(ev[arrayFirstIndex((y, j) -> j > i AND y.2 IN ('dequeued', 'merged', 'closed'), ev, arrayEnumerate(ev))].1))),
            arrayFilter(i -> ev[i].2 = 'queued', arrayEnumerate(ev))) AS stays
    FROM events.pull_request_deliveries AS d
    RIGHT JOIN events.pull_request_credits AS c ON c.repo = d.repository AND c.number = d.number
    GROUP BY project, issue_key, repo, number
);
