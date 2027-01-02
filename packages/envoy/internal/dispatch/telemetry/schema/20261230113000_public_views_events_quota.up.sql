CREATE OR REPLACE VIEW events.issue_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, issued_at AS at, 'dispatch' AS source, toString(type) AS kind, toString(actor_kind) AS actor_kind, actor_id,
    if(actor_kind = 'session', actor_id, '') AS session, '' AS role, '' AS repository, toString(event_id) AS ref,
    multiIf(type = 'comment.created', splitByChar('\n', body)[1], status != '', toString(status), type = 'handoff.recorded', toString(phase),
        startsWith(type, 'ask.'), toString(ask_state), '') AS detail
FROM events.issue_facts FINAL
PREWHERE project IN (SELECT project_key FROM events.public_projects)
    AND event_id NOT IN (SELECT event_id FROM events.issue_facts
        WHERE type IN ('result.recorded', 'result.retracted')
            AND splitByChar('-', result_issue)[1] NOT IN (SELECT project_key FROM events.public_projects))
    AND issue_key != ''
UNION ALL
SELECT project, issue_key, issued_at, 'record', toString(type), toString(actor_kind), actor_id,
    if(actor_kind = 'session', actor_id, ''), JSONExtractString(payload, 'role'), '', toString(event_id),
    trimBoth(concat(JSONExtractString(payload, 'kind'), ' ', JSONExtractString(payload, 'role'), ' ', JSONExtractString(payload, 'result')))
FROM events.dispatch_records FINAL
PREWHERE project IN (SELECT project_key FROM events.public_projects) AND issue_key != ''
UNION ALL
SELECT project, issue_key, at, 'state', toString(kind), 'daemon', toString(deployment), '', '', '',
    concat(state_id, ':', run, ':', toString(seq)),
    if(kind = 'change',
        arrayStringConcat(arrayMap(c -> concat(JSONExtractString(c, 'field'),
            if(JSONExtractString(c, 'role') != '', concat('[', JSONExtractString(c, 'role'), ']'), ''),
            '=', JSONExtractRaw(c, 'new')), JSONExtractArrayRaw(event, 'changes')), ' '),
        '')
FROM events.legion_state_events FINAL
PREWHERE project IN (SELECT project_key FROM events.public_projects) AND issue_key != ''
UNION ALL
SELECT project, issue_key, at, 'worker', toString(kind), 'daemon', toString(deployment), session, toString(role), '',
    concat(run, ':', outbox_key, ':', toString(event_index)),
    multiIf(kind = 'launch', trimBoth(concat(JSONExtractString(event, 'start'), ' ', JSONExtractString(event, 'model'))),
        kind IN ('prompt', 'prompt_refused'), JSONExtractString(event, 'reason'),
        kind = 'prompt_result', JSONExtractString(event, 'outcome'),
        '')
FROM events.legion_worker_events FINAL
PREWHERE project IN (SELECT project_key FROM events.public_projects) AND issue_key != ''
UNION ALL
SELECT project, issue_key, min(x.received_at), 'github', concat(any(x.kind), '.', any(x.action)), 'github', '', '', '', repo,
    x.fact_key, trimBoth(concat(repo, '#', toString(number), ' ', any(x.state)))
FROM (
    SELECT c.project AS project, c.issue_key AS issue_key, toString(d.repository) AS repo, d.number AS number,
        groupUniqArrayMerge(d.deliveries) AS rows
    FROM (
        SELECT repository, number, deliveries FROM events.pull_request_deliveries
        PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
            AND repository NOT IN (SELECT repository FROM events.private_repositories)
    ) AS d
    INNER JOIN (
        SELECT project, repo, number, argMax(to_issue, (issued_at, event_id)) AS issue_key
        FROM (
            SELECT project, repo, number, event_id,
                argMax(issued_at, (source_rank, is_deleted)) AS issued_at,
                argMax(to_issue, (source_rank, is_deleted)) AS to_issue,
                argMax(is_deleted, (source_rank, is_deleted)) AS deleted
            FROM events.pull_request_credit_events
            PREWHERE project IN (SELECT project_key FROM events.public_projects)
                AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
                AND repo NOT IN (SELECT repository FROM events.private_repositories)
            GROUP BY project, repo, number, event_id
        )
        WHERE deleted = 0
        GROUP BY project, repo, number
        HAVING startsWith(issue_key, concat(toString(project), '-'))
    ) AS c ON c.repo = d.repository AND c.number = d.number
    GROUP BY project, issue_key, repo, number
)
ARRAY JOIN rows AS x
GROUP BY project, issue_key, repo, number, x.fact_key;

CREATE OR REPLACE VIEW events.github_quota
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH rowNumberInAllBlocks() AS apart
SELECT
    reading_at AS read_at,
    scope_kind,
    scope_id,
    app_id,
    installation_id,
    CAST(account AS String) AS account,
    program,
    CAST(deployment AS String) AS deployment,
    CAST(process AS String) AS process,
    CAST(resource AS String) AS resource,
    window_limit AS `limit`,
    remaining,
    used,
    reset
FROM events.github_rate_readings FINAL
PREWHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects));
