-- The repository CI views that Dispatch's reader reads cost ClickHouse less to plan (INFRA-9347). Their
-- names, parameters, columns, types and rows do not change, and no grant changes.
--
-- A parameterized view that reads another one has ClickHouse analyse the inner view once more at each
-- level above it, so a view's planning cost grows with each read of an inner view and with its depth.
-- Before this migration events.repository_ci_heads read events.repository_ci_runs three times beside
-- events.repository_ci_jobs; events.repository_ci_wait_part_ranks read the heads twice (through
-- events.repository_ci_wait_parts and events.repository_ci_waits); events.repository_ci_double_runs read
-- events.repository_ci_jobs three times; and events.repository_ci_rework and events.repository_ci_r5_counts
-- each read events.repository_ci_jobs six times and events.repository_ci_runs two or three times, through
-- their WITH tables, which ClickHouse expands at each use. Now:
-- - events.repository_ci_heads reads the window's heads once, as an array (window_heads), and takes the
--   first and last creation of their first attempts from it (head_times);
-- - events.repository_ci_wait_part_ranks reads events.repository_ci_wait_parts alone, and takes the 90th
--   percentile of each kind's ended waits from the heads those parts name (an ended wait has at least two
--   parts: its first job's run queue and runner wait);
-- - events.repository_ci_double_runs, events.repository_ci_rework and events.repository_ci_r5_counts read
--   events.repository_ci_jobs once for their job rows, with window functions in place of the joins of a
--   merge group's job to its pull request's jobs and to their 90th percentile; events.repository_ci_rework
--   and events.repository_ci_r5_counts read events.repository_ci_runs once, with the jobs counted by run;
-- - events.issue_ci_totals and events.issue_ci_waits read events.issue_ci_summary_of directly, one level
--   less than through events.issue_ci_summary.
--
-- Every statement is a CREATE OR REPLACE VIEW, which can run again and keeps the view's grants.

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
        SELECT *, waits[toUInt64(ceil(0.9 * length(waits)))] AS p90, arrayCount(x -> x >= p90, waits) AS kind_heads
        FROM (
            SELECT *, arraySort(arrayMap(x -> x.2, groupUniqArray((head_sha, assumeNotNull(wait_seconds))) OVER (PARTITION BY kind))) AS waits
            FROM events.repository_ci_wait_parts(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
                required = {required:Array(String)})
        )
    )
    WHERE wait_seconds >= p90
    GROUP BY repository, kind, part, path, job, step
);

CREATE OR REPLACE VIEW events.repository_ci_double_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request, runner_minutes, toUInt8(p90 > 600) AS over_ten
FROM (
    SELECT *,
        max(kind = 'pull_request' AND pull_request > 0) OVER (PARTITION BY pull_request, path, name) AS on_pull_request,
        arraySort(groupArrayIf(assumeNotNull(job_seconds), kind = 'pull_request' AND counted = 1) OVER (PARTITION BY path, name)) AS times,
        times[toUInt64(greatest(1, ceil(0.9 * length(times))))] AS p90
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
        if(item = 'cancelled job', timed_out, toUInt8(0)), if(item = 'double run', toUInt8(p90 > 600), toUInt8(0))
    FROM (
        SELECT *,
            max(ran = 1 AND kind = 'pull_request' AND pull_request > 0) OVER (PARTITION BY pull_request, path, name) AS on_pull_request,
            arraySort(groupArrayIf(assumeNotNull(job_seconds), ran = 1 AND kind = 'pull_request' AND counted = 1) OVER (PARTITION BY path, name)) AS times,
            times[toUInt64(greatest(1, ceil(0.9 * length(times))))] AS p90
        FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    )
    ARRAY JOIN arrayFilter(x -> x != '', [if(ran = 1 AND kind = 'merge_group' AND pull_request > 0 AND on_pull_request, 'double run', ''),
        if(ran = 1 AND conclusion = 'cancelled', 'cancelled job', '')]) AS item
);

CREATE OR REPLACE VIEW events.repository_ci_r5_counts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT argMax(default_branch, received_at) FROM events.ci_jobs WHERE repository = lower({repository:String}) AND steps_read = 1) AS branch
SELECT lower({repository:String}) AS repository, f.1 AS figure, f.2 AS items, f.3 AS runner_minutes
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
                arraySort(groupArrayIf(assumeNotNull(job_seconds), ran = 1 AND kind = 'pull_request' AND counted = 1) OVER (PARTITION BY path, name)) AS times,
                ran = 1 AND kind = 'merge_group' AND pull_request > 0 AND on_pull_request AS double_run,
                times[toUInt64(greatest(1, ceil(0.9 * length(times))))] > 600 AS over_ten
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
