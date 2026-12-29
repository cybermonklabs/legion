CREATE OR REPLACE VIEW events.project_ci_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until
SELECT toLowCardinality({project:String}) AS project, repository, workflow, event, period,
    if(period = 'day', toDate(started), toDate(since)) AS period_start,
    count() AS runs,
    countIf(class = 'success') AS success,
    countIf(class = 'failure') AS failure,
    countIf(class = 'cancelled') AS cancelled,
    if(success + failure = 0, NULL, success / (success + failure)) AS success_rate,
    if(success + failure = 0, NULL, quantileExactInclusiveIf(0.5)(run_minutes, class IN ('success', 'failure'))) AS p50_minutes,
    if(success + failure = 0, NULL, quantileExactInclusiveIf(0.9)(run_minutes, class IN ('success', 'failure'))) AS p90_minutes
FROM (
    SELECT repository, name AS workflow, CAST(event AS String) AS event, assumeNotNull(run_started_at) AS started,
        multiIf(conclusion = 'success', 'success', conclusion IN ('failure', 'timed_out', 'startup_failure'), 'failure',
            conclusion = 'cancelled', 'cancelled', 'other') AS class,
        dateDiff('millisecond', started, updated_at) / 60000 AS run_minutes
    FROM (
        SELECT repository, run_id, run_attempt, action, action_rank, conclusion, name, event, run_started_at, updated_at
        FROM events.ci_runs
        WHERE repository IN (SELECT arrayJoin(repositories) FROM (
                SELECT argMax(repositories, (event_id, written_at)) AS repositories
                FROM events.project_visibility
                WHERE project_key = {project:String} AND is_snapshot = 1))
            AND run_started_at >= since AND run_started_at < until
        ORDER BY action_rank DESC, received_at DESC
        LIMIT 1 BY repository, run_id, run_attempt
    )
    WHERE action = 'completed'
)
ARRAY JOIN ['day', 'window'] AS period
GROUP BY repository, workflow, event, period, period_start;

CREATE OR REPLACE VIEW events.project_ci_jobs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until
SELECT toLowCardinality({project:String}) AS project, repository, workflow, job,
    count() AS results,
    countIf(class = 'success') AS success,
    countIf(class = 'failure') AS failure,
    countIf(class = 'cancelled') AS cancelled,
    if(success + failure = 0, NULL, quantileExactInclusiveIf(0.5)(job_minutes, class IN ('success', 'failure'))) AS p50_minutes,
    if(success + failure = 0, NULL, quantileExactInclusiveIf(0.9)(job_minutes, class IN ('success', 'failure'))) AS p90_minutes,
    if(failure = 0, NULL, maxIf(completed, class = 'failure')) AS last_failed_at,
    if(failure = 0, NULL, argMaxIf(run_id, completed, class = 'failure')) AS last_failed_run_id
FROM (
    SELECT repository, run_id, workflow_name AS workflow, name AS job, assumeNotNull(completed_at) AS completed,
        multiIf(conclusion = 'success', 'success', conclusion IN ('failure', 'timed_out', 'startup_failure'), 'failure',
            conclusion = 'cancelled', 'cancelled', 'other') AS class,
        dateDiff('millisecond', started_at, completed) / 60000 AS job_minutes
    FROM (
        SELECT repository, run_id, run_attempt, job_id, action, action_rank, conclusion, name, workflow_name, started_at, completed_at
        FROM events.ci_jobs
        WHERE repository IN (SELECT arrayJoin(repositories) FROM (
                SELECT argMax(repositories, (event_id, written_at)) AS repositories
                FROM events.project_visibility
                WHERE project_key = {project:String} AND is_snapshot = 1))
            AND completed_at >= since AND completed_at < until
        ORDER BY action_rank DESC, received_at DESC
        LIMIT 1 BY repository, run_id, run_attempt, job_id
    )
    WHERE action = 'completed'
)
GROUP BY repository, workflow, job;
