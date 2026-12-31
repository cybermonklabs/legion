-- Several days of CI across three repositories, with edits, skipped and running jobs, retry
-- attempts, merge groups and both named and unnamed pull requests. Timestamp fractions are exact
-- binary values so the two plans can sum waits in different orders and still be compared exactly.
INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, status, conclusion, name, path, event, head_branch, head_sha, pull_requests, created_at, run_started_at, updated_at, delivery_id, received_at, written_at)
SELECT repository, run_id, run_attempt,
    if(done, 'completed', 'in_progress'), if(done, 3, 2), if(done, 'completed', 'in_progress'),
    if(done, ['success', 'failure', 'cancelled', 'success', 'success'][1 + h % 5], ''),
    ['CI', 'PR title', 'Slow', 'Deploy', 'Check'][wf], ['.github/workflows/ci.yml', '.github/workflows/pr-title.yml', '.github/workflows/slow.yml', '.github/workflows/deploy.yml', '.github/workflows/check.yml'][wf],
    event,
    multiIf(event = 'merge_group', concat('gh-readonly-queue/main/pr-', toString(pr), '-', lower(hex(cityHash64(head, 7)))), event = 'push', ['main', 'work'][1 + h % 2], event = 'workflow_dispatch', 'main', concat('b', toString(pr))),
    head_sha, if(event IN ('pull_request', 'pull_request_target') AND h % 11 != 0, [toUInt64(pr)], []),
    created, if(h % 13 = 0, NULL, created + toIntervalSecond(1 + h % 9)),
    created + toIntervalSecond(60 + h % 5400), concat('gr', toString(run_id), '-', toString(run_attempt)), created + toIntervalSecond(60 + h % 5400), now64(3)
FROM (
    SELECT ['gen/one', 'gen/two', 'gen/three'][1 + number % 3] AS repository, 500000 + number AS run_id,
        toUInt32(1 + (cityHash64(number, 1) % 10 = 0) + (cityHash64(number, 1) % 30 = 0)) AS run_attempt,
        cityHash64(number, 2) AS h, cityHash64(number, 3) % 400 AS head, 1 + head % 150 AS pr,
        leftPad(lower(hex(cityHash64(head, repository))) || lower(hex(cityHash64(head, 99))), 40, '0') AS head_sha,
        ['pull_request', 'pull_request', 'pull_request', 'pull_request_target', 'merge_group', 'merge_group', 'push', 'workflow_dispatch', 'schedule', 'pull_request'][1 + cityHash64(number, 4) % 10] AS event,
        1 + cityHash64(number, 5) % 5 AS wf,
        toDateTime64('2026-12-01 00:00:00', 3, 'UTC') + toIntervalSecond(cityHash64(number, 6) % 864000) + toIntervalMillisecond(125 * (cityHash64(number, 8) % 8)) AS created,
        cityHash64(number, 9) % 10 != 0 AS done
    FROM numbers(9000)
);

INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, status, conclusion, name, workflow_name, head_branch, head_sha, labels, runner_name, created_at, started_at, completed_at, delivery_id, received_at, written_at, runner_group_name, default_branch, steps, steps_read)
SELECT r.repository, r.run_id, r.run_attempt, r.run_id * 10 + r.k, if(r.jdone, 'completed', 'in_progress'), if(r.jdone, 4, 3), if(r.jdone, 'completed', 'in_progress'),
    if(r.jdone, ['success', 'failure', 'cancelled', 'skipped', 'success', 'success'][1 + r.jh % 6], ''),
    ['ci-ok', 'build', 'test', 'lint', 'pr-title'][1 + (r.k + r.run_id) % 5], r.name, r.head_branch, r.head_sha,
    [['ubuntu-24.04'], ['ubuntu-24.04-4core'], ['linux-4cpu'], ['ubuntu-slim'], ['macos-14-large'], ['self-hosted-x']][1 + r.jh % 6],
    if(r.jh % 9 = 0, '', concat('runner-', toString(r.jh % 50))),
    r.queued, if(r.jh % 17 = 0, NULL, r.queued + toIntervalSecond(r.jh % 300)),
    if(r.jdone, if(r.jh % 23 = 0, r.queued - toIntervalSecond(1), r.queued + toIntervalSecond(r.jh % 300 + 30 + (r.jh % 7) * (r.jh % 2700))), NULL),
    concat('gj', toString(r.run_id * 10 + r.k)), r.queued + toIntervalSecond(r.jh % 4000), now64(3),
    ['GitHub Actions', 'proofs', 'Default', 'GitHub Actions'][1 + r.jh % 4], if(r.jh % 5 = 0, 'trunk', 'main'),
    if(r.jh % 3 = 0, [], [CAST((toUInt32(1), 'Set up job', 'completed', 'success', r.queued + toIntervalSecond(r.jh % 300), r.queued + toIntervalSecond(r.jh % 300 + 5)), 'Tuple(number UInt32, name String, status String, conclusion String, started_at Nullable(DateTime64(3, \'UTC\')), completed_at Nullable(DateTime64(3, \'UTC\')))'),
        CAST((toUInt32(2), 'run', 'completed', 'success', r.queued + toIntervalSecond(r.jh % 300 + 5), if(r.jh % 29 = 0, NULL, r.queued + toIntervalSecond(r.jh % 300 + 25))), 'Tuple(number UInt32, name String, status String, conclusion String, started_at Nullable(DateTime64(3, \'UTC\')), completed_at Nullable(DateTime64(3, \'UTC\')))')]),
    toUInt8(r.jh % 19 != 0)
FROM (
    SELECT x.*, k, cityHash64(x.run_id, k, 20) AS jh, jh % 8 != 0 AS jdone,
        assumeNotNull(x.created_at) + toIntervalSecond(5 + k * 40 + jh % 120) AS queued
    FROM (SELECT repository, run_id, run_attempt, name, head_branch, head_sha, created_at FROM events.ci_runs FINAL WHERE repository LIKE 'gen/%') AS x
    ARRAY JOIN range(toUInt64(cityHash64(x.run_id, 10) % 5)) AS k
) AS r
;

INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, written_at)
SELECT concat('github.gen', toString(n)), concat('gd', toString(n)), concat('ge', toString(n)), repository, 'pr', action, pr, at,
    concat('{"action":"', action, '","number":', toString(pr), ',"head_sha":"', head_sha, '","base_ref":"', if(n % 7 = 0, 'trunk', 'main'), '"',
        if(action = 'dequeued', concat(',"reason":"', ['MERGE', 'CI_FAILURE', 'MANUAL'][1 + n % 3], '"'), ''),
        if(action = 'closed' AND n % 3 != 0, concat(',"merged":"true","merged_at":"', formatDateTime(at - toIntervalSecond(n % 3), '%Y-%m-%dT%H:%i:%SZ', 'UTC'), '"'), ''),
        '}'),
    concat('notifications.github.', repository, '.pull_request'), now64(3)
FROM (
    SELECT number AS n, r.repository AS repository, r.pr AS pr, r.head_sha AS head_sha,
        ['opened', 'synchronize', 'edited', 'labeled', 'unlabeled', 'reopened', 'enqueued', 'dequeued', 'closed', 'synchronize', 'edited'][1 + cityHash64(number, 11) % 11] AS action,
        r.created + toIntervalMillisecond(toInt64(cityHash64(number, 12) % 9000) - 6000) AS at
    FROM numbers(12000) AS x
    INNER JOIN (
        SELECT row_number() OVER (ORDER BY run_id) - 1 AS i, repository, toUInt64(arrayElement(pull_requests, 1)) AS pr, head_sha, assumeNotNull(created_at) AS created
        FROM events.ci_runs FINAL WHERE repository LIKE 'gen/%' AND notEmpty(pull_requests)
    ) AS r ON r.i = x.number % 4000
);

INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) VALUES
    ('CI', 'public', 1, 1, ['gen/one']), ('PRIV', 'private', 2, 1, ['gen/two']);

INSERT INTO events.pull_request_head_events (repository, number, fact_key, head_sha, received_at)
SELECT repository, pull_requests[1], concat('heads-', toString(run_id)), head_sha, assumeNotNull(created_at) - INTERVAL 1 SECOND
FROM events.ci_runs FINAL
WHERE repository IN ('gen/one', 'gen/two') AND event = 'pull_request' AND notEmpty(pull_requests) AND run_attempt = 1
  AND pull_requests[1] IN (7, 8, 9, 10);

INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, repo, number, to_issue, written_at) VALUES
    ('CI', 101, '2026-12-01 00:00:00', 'gen/one', 7, 'CI-1', now64(3)),
    ('CI', 102, '2026-12-01 00:00:00', 'gen/one', 8, 'CI-1', now64(3)),
    ('CI', 103, '2026-12-01 00:00:00', 'gen/two', 9, 'CI-1', now64(3)),
    ('CI', 104, '2026-12-01 00:00:00', 'gen/one', 10, 'CI-2', now64(3));
