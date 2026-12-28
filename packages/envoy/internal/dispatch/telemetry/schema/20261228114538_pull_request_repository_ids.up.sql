-- Which of two repositories of one name a pull request is (INFRA-979 plan row 78). A name names a
-- repository only at the time: a renamed repository's deliveries carry its new name, and a
-- repository made later under the old name, after the rename or a delete, carries that name too.
-- events.pull_request_deliveries kept a pull request by repository (owner/name) and number, and
-- Dispatch's credit events named the repository by its name alone, so the deliveries of two
-- repositories that held one name in turn folded into one pull request of each number, credited to
-- one issue. From this release, Dispatch's issue.pull_request_attribution_changed names GitHub's id
-- of the pull request's repository (repository_id) where its head row holds one, and each GitHub
-- delivery of a pull request already names it (20261222101353_github_repository_ids).
--
--   - events.pull_request_facts and events.pull_request_credit_events read repository_id from the
--     payload each is given, by a column's DEFAULT, as events.github_deliveries reads it: 0 where the
--     payload names none, an event or delivery from before the field.
--   - events.pull_request_deliveries keeps a row per repository, number and repository_id: the
--     column is added and appended to the sorting key in one ALTER, as ClickHouse requires of a
--     key column, and events.pull_request_deliveries_mv groups by it. A part written before keeps
--     its rows under repository_id 0, which reads as owner/name did.
--   - events.pull_request_credits gives a row per project, repository, number and repository_id:
--     each id the pull request's credit events of the project name, or one row of id 0 where none
--     names one. The issue of each row is the one the newest of its credit events names, among
--     those of its id and those of id 0, so an event from before the field counts for every
--     repository of its name, as it did for the one name.
--   - events.issue_pull_requests and events.issue_events_by_audience, the readers of
--     events.pull_request_deliveries, take a credit's deliveries where the two ids agree or either is
--     0, so two repositories of one name are two pull requests where both sides name their ids, and
--     a row from before the field joins by owner/name as before. Their columns do not change, so
--     events.issue_timeline_rows' stored pull requests and events.issue_pull_requests_public read
--     the first as it is.
--   - events.issue_events_by_audience is 20261228110200_private_record_derived_views' text with that
--     join in its GitHub branch, the last, and no other change. events.issue_events and
--     events.issue_events_public, that migration's readers of it for the authorized and the public
--     audience, are not made again here: both get the join through it.
--
-- No stored row is filled again: rows stored before keep repository_id 0 (REFERENCE.md, "Which of
-- two repositories of one name a pull request was, before the repositories' ids").
--
-- Every statement can run again over what it made: ADD COLUMN IF NOT EXISTS (with a MODIFY ORDER BY
-- to the key it already has), a MODIFY QUERY to the text it already has, and CREATE OR REPLACE
-- VIEW.

ALTER TABLE events.pull_request_facts
    ADD COLUMN IF NOT EXISTS repository_id UInt64 DEFAULT if(JSONHas(payload, 'repository_id'),
        toUInt64OrZero(JSONExtractString(payload, 'repository_id')), JSONExtractUInt(payload, 'repository', 'id'));

ALTER TABLE events.pull_request_credit_events
    ADD COLUMN IF NOT EXISTS repository_id UInt64 DEFAULT JSONExtractUInt(payload, 'repository_id');

ALTER TABLE events.pull_request_deliveries
    ADD COLUMN IF NOT EXISTS repository_id UInt64,
    MODIFY ORDER BY (repository, number, repository_id);

ALTER TABLE events.pull_request_deliveries_mv MODIFY QUERY
SELECT repository, number, repository_id,
    groupUniqArrayState(CAST((fact_key, kind, action, received_at, event, detail, at, state),
        'Tuple(fact_key String, kind String, action String, received_at DateTime64(3, \'UTC\'), event String, detail String, at DateTime64(3, \'UTC\'), state String)')) AS deliveries
FROM events.pull_request_facts
GROUP BY repository, number, repository_id;

CREATE OR REPLACE VIEW events.pull_request_credits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, repo, number, repository_id,
    tupleElement(arrayLast(e -> tupleElement(e, 3) = 0 OR tupleElement(e, 3) = repository_id, credits), 4) AS issue_key
FROM (
    SELECT project, repo, number,
        arraySort(e -> (tupleElement(e, 1), tupleElement(e, 2)), groupArray((issued_at, event_id, repository_id, to_issue))) AS credits,
        arrayDistinct(arrayFilter(id -> id != 0, arrayMap(e -> tupleElement(e, 3), credits))) AS ids
    FROM (
        SELECT project, repo, number, event_id,
            argMax(issued_at, (source_rank, is_deleted)) AS issued_at,
            argMax(repository_id, (source_rank, is_deleted)) AS repository_id,
            argMax(to_issue, (source_rank, is_deleted)) AS to_issue,
            argMax(is_deleted, (source_rank, is_deleted)) AS deleted
        FROM events.pull_request_credit_events
        GROUP BY project, repo, number, event_id
    )
    WHERE deleted = 0
    GROUP BY project, repo, number
)
ARRAY JOIN if(empty(ids), [toUInt64(0)], ids) AS repository_id
WHERE startsWith(issue_key, concat(toString(project), '-'));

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
        c.repository_id AS repository_id,
        -- Each delivery once, at its earliest copy (a copy can carry another delivery time), and
        -- of those, the ones the rules read; none where the store holds no delivery of it. A
        -- delivery of another repository of the name (both ids known and different) is not one.
        arraySort(x -> (x.fact_key, x.at), groupUniqArrayMergeIf(d.deliveries,
            c.repository_id = 0 OR d.repository_id = 0 OR d.repository_id = c.repository_id)) AS copies,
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
    GROUP BY project, issue_key, repo, number, repository_id
);

CREATE OR REPLACE VIEW events.issue_events_by_audience
SQL SECURITY INVOKER AS
SELECT project, issue_key, issued_at AS at, 'dispatch' AS source, toString(type) AS kind, toString(actor_kind) AS actor_kind, actor_id,
    if(actor_kind = 'session', actor_id, '') AS session, '' AS role, '' AS repository, toString(event_id) AS ref,
    multiIf(type = 'comment.created', splitByChar('\n', body)[1], status != '', toString(status), type = 'handoff.recorded', toString(phase),
        startsWith(type, 'ask.'), toString(ask_state), '') AS detail
FROM events.issue_facts FINAL
WHERE issue_key != ''
UNION ALL
SELECT project, issue_key, issued_at, 'record', toString(type), toString(actor_kind), actor_id,
    if(actor_kind = 'session', actor_id, ''), JSONExtractString(payload, 'role'), '', toString(event_id),
    trimBoth(concat(JSONExtractString(payload, 'kind'), ' ', JSONExtractString(payload, 'role'), ' ', JSONExtractString(payload, 'result')))
FROM (
    SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload
    FROM events.dispatch_records FINAL
    WHERE {audience:String} = 'authorized'
    UNION ALL
    SELECT DISTINCT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload
    FROM events.dispatch_records_public
    WHERE {audience:String} != 'authorized'
)
WHERE issue_key != ''
UNION ALL
SELECT project, issue_key, at, 'state', toString(kind), 'daemon', toString(deployment), '', '', '',
    concat(state_id, ':', run, ':', toString(seq)),
    if(kind = 'change',
        arrayStringConcat(arrayMap(c -> concat(JSONExtractString(c, 'field'),
            if(JSONExtractString(c, 'role') != '', concat('[', JSONExtractString(c, 'role'), ']'), ''),
            '=', JSONExtractRaw(c, 'new')), JSONExtractArrayRaw(event, 'changes')), ' '),
        '')
FROM events.legion_state_events FINAL
WHERE issue_key != ''
UNION ALL
SELECT project, issue_key, at, 'worker', toString(kind), 'daemon', toString(deployment), session, toString(role), '',
    concat(run, ':', outbox_key, ':', toString(event_index)),
    multiIf(kind = 'launch', trimBoth(concat(JSONExtractString(event, 'start'), ' ', JSONExtractString(event, 'model'))),
        kind IN ('prompt', 'prompt_refused'), JSONExtractString(event, 'reason'),
        kind = 'prompt_result', JSONExtractString(event, 'outcome'),
        '')
FROM events.legion_worker_events FINAL
WHERE issue_key != ''
UNION ALL
SELECT project, issue_key, min(x.received_at), 'github', concat(any(x.kind), '.', any(x.action)), 'github', '', '', '', repo,
    x.fact_key, trimBoth(concat(repo, '#', toString(number), ' ', any(x.state)))
FROM (
    SELECT c.project AS project, c.issue_key AS issue_key, toString(d.repository) AS repo, d.number AS number,
        c.repository_id AS repository_id,
        groupUniqArrayMergeIf(d.deliveries, c.repository_id = 0 OR d.repository_id = 0 OR d.repository_id = c.repository_id) AS rows
    FROM events.pull_request_deliveries AS d
    INNER JOIN events.pull_request_credits AS c ON c.repo = d.repository AND c.number = d.number
    GROUP BY project, issue_key, repo, number, repository_id
)
ARRAY JOIN rows AS x
GROUP BY project, issue_key, repo, number, x.fact_key;
