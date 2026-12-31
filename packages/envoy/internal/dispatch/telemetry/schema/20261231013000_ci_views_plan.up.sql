-- ClickHouse expands each reference to a WITH subquery and replans a parameterized view at each
-- layer that calls it. The repository CI reads below share those inputs within each query.
-- Replacing a view keeps the grants on its name and can be retried after an interrupted migration.

CREATE OR REPLACE VIEW events.repository_ci_heads
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT groupUniqArray(head_sha)
     FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
     WHERE run_attempt = 1 AND kind IN ('pull_request', 'merge_group') AND edit_triggered = 0) AS window_heads,
    (SELECT (min(created_at), max(created_at)) FROM events.ci_runs
     WHERE repository = lower({repository:String}) AND run_attempt = 1 AND head_sha IN (SELECT arrayJoin(window_heads))) AS head_times
SELECT repository, kind, head_sha, pull_request, first_run_at, runs, length(jobs) AS job_count,
    toUInt8(open_runs > 0 OR open_jobs > 0 OR empty(jobs)) AS is_open,
    if(is_open, NULL, arrayMax(x -> x.7, jobs)) AS last_job_at,
    if(is_open, NULL, dateDiff('millisecond', first_run_at, assumeNotNull(last_job_at)) / 1000) AS wait_seconds,
    edit_runs, edit_run_seconds, run_times, jobs
FROM (
    SELECT repository, kind, head_sha, max(pull_request) AS pull_request, minIf(assumeNotNull(run_created_at), edit_triggered = 0) AS first_run_at,
        uniqExactIf(run_id, edit_triggered = 0) AS runs, uniqExactIf(run_id, run_status != 'completed' AND edit_triggered = 0) AS open_runs,
        countIf((status != 'completed' OR completed_at IS NULL OR queued_at IS NULL) AND edit_triggered = 0) AS open_jobs,
        groupArrayIf((run_id, job_id, path, name, assumeNotNull(queued_at), assumeNotNull(ifNull(started_at, queued_at)),
            assumeNotNull(completed_at), ran, steps_read, steps),
            status = 'completed' AND completed_at IS NOT NULL AND queued_at IS NOT NULL AND edit_triggered = 0) AS jobs,
        groupUniqArrayIf((run_id, assumeNotNull(run_created_at)), edit_triggered = 0) AS run_times,
        uniqExactIf(run_id, edit_triggered = 1) AS edit_runs,
        arraySum(arrayMap(x -> x.2, groupUniqArrayIf((run_id, dateDiff('millisecond', assumeNotNull(run_created_at), assumeNotNull(run_completed_at)) / 1000),
            edit_triggered = 1 AND run_completed_at IS NOT NULL))) AS edit_run_seconds
    FROM (
        SELECT *, max(has({required:Array(String)}, name)) OVER (PARTITION BY run_id) AS required_run
        FROM events.repository_ci_jobs(repository = {repository:String},
            since = least({since:DateTime64(3, 'UTC')}, assumeNotNull(ifNull(head_times.1, {since:DateTime64(3, 'UTC')}))),
            until = greatest({until:DateTime64(3, 'UTC')}, assumeNotNull(ifNull(head_times.2, {until:DateTime64(3, 'UTC')})) + INTERVAL 1 SECOND))
        WHERE run_attempt = 1 AND kind IN ('pull_request', 'merge_group') AND run_created_at IS NOT NULL AND head_sha IN (SELECT arrayJoin(window_heads))
    )
    WHERE required_run
    GROUP BY repository, kind, head_sha
    HAVING runs > 0 AND first_run_at >= {since:DateTime64(3, 'UTC')} AND first_run_at < {until:DateTime64(3, 'UTC')}
);

CREATE OR REPLACE VIEW events.repository_ci_wait_part_ranks
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, row_number() OVER (PARTITION BY kind ORDER BY mean_minutes DESC, part, path, job, step) AS rank,
    part, path, job, step, mean_minutes, heads, heads_with_part, inconsistent_parts
FROM (
    SELECT repository, kind, part, path, job, step,
        sum(seconds) / 60 / any(kind_heads) AS mean_minutes, any(kind_heads) AS heads, uniqExact(head_sha) AS heads_with_part,
        countIf(inconsistent = 1) AS inconsistent_parts
    FROM (
        SELECT *, toUInt32(sum(part_index = 1) OVER (PARTITION BY kind)) AS kind_heads
        FROM (
            -- The first part counts its head once. RANGE includes every head tied at the current
            -- wait, so every part at the 90th percentile stays in the ranking.
            SELECT *, sum(part_index = 1) OVER (PARTITION BY kind) AS ended_heads,
                sum(part_index = 1) OVER (PARTITION BY kind ORDER BY wait_seconds
                    RANGE BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW) AS heads_at_or_below
            FROM events.repository_ci_wait_parts(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
                required = {required:Array(String)})
        )
        WHERE heads_at_or_below >= ceil(0.9 * ended_heads)
    )
    GROUP BY repository, kind, part, path, job, step
);

CREATE OR REPLACE VIEW events.repository_ci_double_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request, runner_minutes, toUInt8(over_ten) AS over_ten
FROM (
    SELECT *,
        max(kind = 'pull_request' AND pull_request > 0) OVER (PARTITION BY pull_request, path, name) AS on_pull_request,
        -- The nearest-rank 90th percentile exceeds 600 seconds if fewer than 90% of the
        -- counted jobs finished within 600 seconds. An empty partition gives false.
        kind = 'pull_request' AND counted = 1 AS counted_on_pull_request,
        10 * countIf(counted_on_pull_request AND job_seconds <= 600) OVER (PARTITION BY path, name)
            < 9 * countIf(counted_on_pull_request) OVER (PARTITION BY path, name) AS over_ten
    FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE ran = 1 AND kind IN ('pull_request', 'merge_group')
)
WHERE kind = 'merge_group' AND pull_request > 0 AND on_pull_request;

CREATE OR REPLACE VIEW events.repository_ci_rework
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, item, run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request,
    jobs, runner_minutes, timed_out, over_ten
FROM (
    SELECT item, r.run_id AS run_id, r.run_attempt AS run_attempt, toUInt64(0) AS job_id, r.workflow AS workflow, r.path AS path, '' AS name,
        r.head_sha AS head_sha, r.pull_request AS pull_request, toUInt64(ifNull(j.jobs, 0)) AS jobs, toUInt64(ifNull(j.minutes, 0)) AS runner_minutes,
        toUInt8(0) AS timed_out, toUInt8(0) AS over_ten
    FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}) AS r
    LEFT JOIN (
        SELECT run_id, run_attempt, count() AS jobs, sum(runner_minutes) AS minutes
        FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
        GROUP BY run_id, run_attempt
    ) AS j ON j.run_id = r.run_id AND j.run_attempt = r.run_attempt
    ARRAY JOIN arrayFilter(x -> x != '', [if(r.run_attempt > 1, 're-run', ''),
        if(r.status = 'completed' AND r.conclusion = 'cancelled', 'cancelled run', '')]) AS item
    UNION ALL
    SELECT item, run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request, toUInt64(1), runner_minutes,
        if(item = 'cancelled job', timed_out, toUInt8(0)), toUInt8(item = 'double run' AND over_ten)
    FROM (
        SELECT *,
            max(ran = 1 AND kind = 'pull_request' AND pull_request > 0) OVER (PARTITION BY pull_request, path, name) AS on_pull_request,
            kind = 'pull_request' AND counted = 1 AS counted_on_pull_request,
            10 * countIf(counted_on_pull_request AND job_seconds <= 600) OVER (PARTITION BY path, name)
                < 9 * countIf(counted_on_pull_request) OVER (PARTITION BY path, name) AS over_ten
        FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    )
    ARRAY JOIN arrayFilter(x -> x != '', [if(ran = 1 AND kind = 'merge_group' AND pull_request > 0 AND on_pull_request, 'double run', ''),
        if(ran = 1 AND conclusion = 'cancelled', 'cancelled job', '')]) AS item
);

CREATE OR REPLACE VIEW events.repository_ci_r5_counts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT argMax(default_branch, received_at) FROM events.ci_jobs WHERE repository = lower({repository:String}) AND steps_read = 1) AS branch
SELECT lower({repository:String}) AS repository, f.1 AS figure, ifNull(f.2, toUInt64(0)) AS items, ifNull(f.3, toUInt64(0)) AS runner_minutes
FROM (
    SELECT
        sum(m.doubles) AS double_items, sum(m.double_minutes) AS double_minutes,
        countIf(r.event = 'workflow_dispatch' AND r.path IN (
            SELECT path FROM events.ci_runs WHERE repository = lower({repository:String}) AND event IN ('pull_request', 'pull_request_target'))) AS hand_items,
        sumIf(m.minutes, r.event = 'workflow_dispatch' AND r.path IN (
            SELECT path FROM events.ci_runs WHERE repository = lower({repository:String}) AND event IN ('pull_request', 'pull_request_target'))) AS hand_minutes,
        countIf(r.trigger IN ('labeled', 'unlabeled')) AS label_items, sumIf(m.minutes, r.trigger IN ('labeled', 'unlabeled')) AS label_minutes,
        sumIf(m.jobs, r.event = 'push' AND r.head_branch = branch AND branch != '') AS push_items,
        sumIf(m.minutes, r.event = 'push' AND r.head_branch = branch AND branch != '') AS push_minutes
    FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}) AS r
    LEFT JOIN (
        SELECT run_id, run_attempt, count() AS jobs, sum(runner_minutes) AS minutes,
            countIf(double_run AND over_ten) AS doubles, sumIf(runner_minutes, double_run AND over_ten) AS double_minutes
        FROM (
            SELECT *,
                max(ran = 1 AND kind = 'pull_request' AND pull_request > 0) OVER (PARTITION BY pull_request, path, name) AS on_pull_request,
                ran = 1 AND kind = 'merge_group' AND pull_request > 0 AND on_pull_request AS double_run,
                kind = 'pull_request' AND counted = 1 AS counted_on_pull_request,
                10 * countIf(counted_on_pull_request AND job_seconds <= 600) OVER (PARTITION BY path, name)
                    < 9 * countIf(counted_on_pull_request) OVER (PARTITION BY path, name) AS over_ten
            FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
        )
        GROUP BY run_id, run_attempt
    ) AS m ON m.run_id = r.run_id AND m.run_attempt = r.run_attempt
)
ARRAY JOIN [('double run over 10 minutes', toUInt64(double_items), toUInt64(double_minutes)),
    ('run by hand of a pull-request workflow', toUInt64(hand_items), toUInt64(hand_minutes)),
    ('run a label started', toUInt64(label_items), toUInt64(label_minutes)),
    ('job on a push to the default branch', toUInt64(push_items), toUInt64(push_minutes))] AS f;

CREATE OR REPLACE VIEW events.issue_ci_waits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (private_repo_count, ci_due, ci_claims)
FROM events.issue_ci_summary_of(issues = [({project:String}, {issue_key:String})])
WHERE repo != '';

CREATE OR REPLACE VIEW events.issue_ci_totals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (repo, number, private_repo_count, ci_due, ci_claims)
FROM events.issue_ci_summary_of(issues = [({project:String}, {issue_key:String})])
WHERE repo = '';
