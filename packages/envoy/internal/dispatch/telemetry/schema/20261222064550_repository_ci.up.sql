-- Repository CI (R17): each job's steps, runner group and its repository's default branch, typed
-- in events.ci_jobs from the workflow_job delivery it already reads; and the views that give R17's
-- figures for one repository over a window [since, until): its runs and jobs, the wait of each
-- pull-request head and merge group with the critical path of that wait in parts, the merge queue's
-- times and removals, the work done again, the runner-minutes and the merges, each with a public
-- view that keeps a private repository out as events.ci_jobs_public does. REFERENCE.md says what
-- each column holds and which of R17's figures no source in the store gives yet.

-- A row written before this migration holds no steps, no runner group and no default branch:
-- steps_read is 0 there, and the views read its steps and runner kind as not collected.
ALTER TABLE events.ci_jobs
    ADD COLUMN IF NOT EXISTS runner_group_name String,
    ADD COLUMN IF NOT EXISTS default_branch String,
    ADD COLUMN IF NOT EXISTS steps Array(Tuple(number UInt32, name String, status String, conclusion String,
        started_at Nullable(DateTime64(3, 'UTC')), completed_at Nullable(DateTime64(3, 'UTC')))),
    ADD COLUMN IF NOT EXISTS steps_read UInt8;

ALTER TABLE events.ci_jobs_mv MODIFY QUERY
WITH
    JSONExtractString(body, 'payload') AS github,
    JSONExtractString(github, 'action') AS job_action
SELECT
    lower(JSONExtractString(github, 'repository', 'full_name')) AS repository,
    JSONExtractUInt(github, 'workflow_job', 'run_id') AS run_id,
    toUInt32(JSONExtractUInt(github, 'workflow_job', 'run_attempt')) AS run_attempt,
    JSONExtractUInt(github, 'workflow_job', 'id') AS job_id,
    job_action AS action,
    toUInt8(multiIf(job_action = 'queued', 1, job_action = 'waiting', 2, job_action = 'in_progress', 3, job_action = 'completed', 4, 0)) AS action_rank,
    JSONExtractString(github, 'workflow_job', 'status') AS status,
    JSONExtractString(github, 'workflow_job', 'conclusion') AS conclusion,
    JSONExtractString(github, 'workflow_job', 'name') AS name,
    JSONExtractString(github, 'workflow_job', 'workflow_name') AS workflow_name,
    JSONExtractString(github, 'workflow_job', 'head_branch') AS head_branch,
    JSONExtractString(github, 'workflow_job', 'head_sha') AS head_sha,
    JSONExtract(github, 'workflow_job', 'labels', 'Array(String)') AS labels,
    JSONExtractString(github, 'workflow_job', 'runner_name') AS runner_name,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_job', 'created_at'), 3, 'UTC') AS created_at,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_job', 'started_at'), 3, 'UTC') AS started_at,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_job', 'completed_at'), 3, 'UTC') AS completed_at,
    JSONExtractString(body, 'source_event_id') AS delivery_id,
    fromUnixTimestamp64Milli(JSONExtractInt(body, 'issued_at'), 'UTC') AS received_at,
    '' AS project_key,
    written_at,
    JSONExtractString(github, 'workflow_job', 'runner_group_name') AS runner_group_name,
    JSONExtractString(github, 'repository', 'default_branch') AS default_branch,
    arrayMap(step -> CAST((toUInt32(JSONExtractUInt(step, 'number')), JSONExtractString(step, 'name'),
            JSONExtractString(step, 'status'), JSONExtractString(step, 'conclusion'),
            parseDateTime64BestEffortOrNull(JSONExtractString(step, 'started_at'), 3, 'UTC'),
            parseDateTime64BestEffortOrNull(JSONExtractString(step, 'completed_at'), 3, 'UTC'))
        AS Tuple(number UInt32, name String, status String, conclusion String,
            started_at Nullable(DateTime64(3, 'UTC')), completed_at Nullable(DateTime64(3, 'UTC')))),
        JSONExtractArrayRaw(github, 'workflow_job', 'steps')) AS steps,
    toUInt8(1) AS steps_read
FROM events.bus
WHERE stream = 'ENVOY_CI_EVENTS'
    AND endsWith(subject, '.workflow_job')
    AND NOT JSONHas(github, 'body_omitted')
    AND job_id > 0;

-- GitHub's time of each run attempt's request: the updated_at of its requested delivery, which
-- GitHub sets when the attempt is requested. events.ci_runs keeps one row for each run attempt, the
-- newest action's, so once a merge folds the requested row into a later one the request's time is
-- gone from it; this table keeps the earliest through every merge, as its engine adds rows of one
-- key by min. Its view reads each row inserted into events.ci_runs, before any merge. An attempt
-- requested before this migration has no row.
CREATE TABLE IF NOT EXISTS events.ci_run_requests (
    repository String,
    run_id UInt64,
    run_attempt UInt32,
    requested_at SimpleAggregateFunction(min, DateTime64(3, 'UTC'))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (repository, run_id, run_attempt)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_run_requests_mv TO events.ci_run_requests
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, run_id, run_attempt, assumeNotNull(ifNull(updated_at, received_at)) AS requested_at
FROM events.ci_runs
WHERE action = 'requested';

-- The request times legion_reader reads: those of a repository that no project not marked public
-- names, as events.ci_runs_public keeps a row.
CREATE OR REPLACE VIEW events.ci_run_requests_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, run_id, run_attempt, min(requested_at) AS requested_at
FROM events.ci_run_requests
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories)
GROUP BY repository, run_id, run_attempt;

-- A view's column list is fixed when it is made, so the public view is made again to carry the
-- columns above.
CREATE OR REPLACE VIEW events.ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_jobs
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

-- Each step of each job whose delivery was read for its steps, one row per step, from the newest
-- action of the job.
CREATE OR REPLACE VIEW events.ci_job_steps
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, run_id, run_attempt, job_id, name AS job, workflow_name, head_sha,
    step.number AS number, step.name AS step, step.status AS status, step.conclusion AS conclusion,
    step.started_at AS started_at, step.completed_at AS completed_at,
    if(step.started_at IS NOT NULL AND step.completed_at IS NOT NULL AND step.completed_at >= step.started_at,
        dateDiff('millisecond', step.started_at, step.completed_at) / 1000, NULL) AS seconds
FROM events.ci_jobs FINAL
ARRAY JOIN steps AS step
WHERE steps_read = 1;

CREATE OR REPLACE VIEW events.ci_job_steps_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_job_steps
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

-- Each run attempt of the repository whose time is in [since, until): a first attempt's creation,
-- or a later attempt's run_started_at, since GitHub gives every attempt the first one's created_at.
-- workflow is the run's name, which a workflow's run-name can make differ from run to run, and
-- path its workflow file. kind is pull_request for a run on a pull request (event pull_request or
-- pull_request_target), merge_group for a merge-queue run, and the event otherwise. A merge group's
-- pull request is the one its branch names (gh-readonly-queue/<base>/pr-<N>-<sha>); a pull-request
-- run's is the first its payload lists, 0 where it lists none (a fork's run).
--
-- trigger is, for a pull-request run, the action of the pull request's delivery that started it.
-- GitHub's run names its event and not the event's action, so the trigger is read from the pull
-- request's deliveries received at most 120 s before the run's creation and 0.5 s after it
-- (created_at counts whole seconds): the delivery received last, unless a delivery that moved the
-- head to the run's commit (opened, synchronize or reopened) was received within 5 s before it,
-- which then wins, since a push and an edit sent together start runs that cannot be told apart by
-- time. It is empty where no delivery is held, and for every other run. edit_triggered is 1 where
-- the trigger is edited: an edit of the pull request's title or body, which leaves the head's code
-- as it was. On cybermonklabs/legion's runs of 2026-12-20 and 2026-12-21 the rule typed 4,467 of the
-- 4,692 runs of pr-title.yaml, which runs on edited alone, as edit-triggered, and 13 of the 6,264
-- runs of ci.yaml, which never runs on it.
CREATE OR REPLACE VIEW events.repository_ci_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (near, last) FROM (
SELECT r.repository AS repository, r.run_id AS run_id, r.run_attempt AS run_attempt, r.workflow AS workflow, r.path AS path,
    r.event AS event, r.kind AS kind, r.pull_request AS pull_request, r.head_branch AS head_branch, r.head_sha AS head_sha,
    r.status AS status, r.conclusion AS conclusion, r.created_at AS created_at, r.attempt_at AS attempt_at, r.completed_at AS completed_at,
    arrayFilter(x -> x.2 >= r.created_at - INTERVAL 120 SECOND AND x.2 <= r.created_at + INTERVAL 500 MILLISECOND, d.moves) AS near,
    arrayReverseSort(x -> x.2, near)[1] AS last,
    multiIf(r.kind != 'pull_request' OR r.pull_request = 0, '',
        arrayExists(x -> x.1 IN ('opened', 'synchronize', 'reopened') AND x.3 = r.head_sha AND x.2 >= last.2 - INTERVAL 5 SECOND, near),
            arrayFirst(x -> x.1 IN ('opened', 'synchronize', 'reopened') AND x.3 = r.head_sha AND x.2 >= last.2 - INTERVAL 5 SECOND, near).1,
        last.1) AS trigger,
    toUInt8(trigger = 'edited') AS edit_triggered
FROM (
    SELECT repository, run_id, run_attempt, name AS workflow, path, event,
        multiIf(event IN ('pull_request', 'pull_request_target'), 'pull_request', event) AS kind,
        multiIf(event = 'merge_group', toUInt64OrZero(extract(head_branch, '^gh-readonly-queue/.+/pr-([0-9]+)-[0-9a-f]+$')),
            empty(pull_requests), toUInt64(0), pull_requests[1]) AS pull_request,
        head_branch, head_sha, status, conclusion, created_at, attempt_at, if(status = 'completed', updated_at, NULL) AS completed_at
    FROM (
        SELECT *, if(run_attempt > 1, ifNull(run_started_at, created_at), created_at) AS attempt_at
        FROM events.ci_runs FINAL
        WHERE repository = lower({repository:String})
            AND attempt_at >= {since:DateTime64(3, 'UTC')} AND attempt_at < {until:DateTime64(3, 'UTC')}
    )
) AS r
LEFT JOIN (
    SELECT number, groupArray((action, received_at, JSONExtractString(payload, 'head_sha'))) AS moves
    FROM events.github_deliveries
    WHERE repository = lower({repository:String}) AND kind = 'pr' AND action NOT IN ('enqueued', 'dequeued')
        AND received_at >= {since:DateTime64(3, 'UTC')} - INTERVAL 7 DAY AND received_at < {until:DateTime64(3, 'UTC')} + INTERVAL 1 DAY
    GROUP BY number
) AS d ON d.number = r.pull_request
);

-- Each job of those run attempts, with its run's workflow, path, event, kind, pull request,
-- creation, status, end and edit_triggered, and INFRA-4858's R3 time. A job ran when a runner took
-- it (runner_name set) and it completed with both times; a job that got no runner did not run, and
-- GitHub gives it a start equal to its creation. Its runner wait is its creation to its start, or
-- to its end where it did not run. Its runner-minutes are its time rounded up to a whole minute, 0
-- where it did not run. The store holds no job's ceiling (timeout-minutes), so a cancelled job timed
-- out when it ran 360 minutes, GitHub's default ceiling. counted is R3's rule: a job that ran and
-- did not end cancelled, or that timed out. runner_kind is GitHub-hosted standard for runner group
-- "GitHub Actions", GitHub-hosted larger for runner group "proofs", self-hosted for any other
-- group, none for a job no runner took, and not collected for a row written before its runner
-- group was read.
CREATE OR REPLACE VIEW events.repository_ci_jobs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT j.repository AS repository, j.run_id AS run_id, j.run_attempt AS run_attempt, j.job_id AS job_id,
    r.workflow AS workflow, r.path AS path, j.name AS name, r.event AS event, r.kind AS kind, r.pull_request AS pull_request,
    j.head_sha AS head_sha, r.created_at AS run_created_at, r.status AS run_status, r.completed_at AS run_completed_at,
    r.edit_triggered AS edit_triggered, j.status AS status, j.conclusion AS conclusion,
    j.created_at AS queued_at, j.started_at AS started_at, j.completed_at AS completed_at,
    j.labels AS labels, j.runner_name AS runner_name, j.runner_group_name AS runner_group_name,
    multiIf(j.runner_name = '', 'none', j.steps_read = 0, 'not collected', j.runner_group_name = 'GitHub Actions', 'GitHub-hosted standard',
        j.runner_group_name = 'proofs', 'GitHub-hosted larger', 'self-hosted') AS runner_kind,
    toUInt8(ifNull(j.runner_name != '' AND j.status = 'completed' AND j.completed_at >= j.started_at, false)) AS ran,
    if(j.created_at IS NULL OR (if(ran, j.started_at, j.completed_at)) IS NULL OR if(ran, j.started_at, j.completed_at) < j.created_at, NULL,
        dateDiff('millisecond', j.created_at, if(ran, j.started_at, j.completed_at)) / 1000) AS runner_wait_seconds,
    if(ran, dateDiff('millisecond', j.started_at, j.completed_at) / 1000, NULL) AS job_seconds,
    toUInt64(if(ran, ceil(dateDiff('millisecond', j.started_at, j.completed_at) / 60000), 0)) AS runner_minutes,
    toUInt8(ran AND j.conclusion = 'cancelled' AND job_seconds >= 21600) AS timed_out,
    toUInt8(ran AND (j.conclusion != 'cancelled' OR timed_out)) AS counted,
    j.steps_read AS steps_read,
    CAST(j.steps AS Array(Tuple(UInt32, String, String, String, Nullable(DateTime64(3, 'UTC')), Nullable(DateTime64(3, 'UTC'))))) AS steps
FROM (
    SELECT * FROM events.ci_jobs FINAL
    WHERE repository = lower({repository:String}) AND run_id IN (
        SELECT run_id FROM events.ci_runs
        WHERE repository = lower({repository:String})
            AND if(run_attempt > 1, ifNull(run_started_at, created_at), created_at) >= {since:DateTime64(3, 'UTC')}
            AND if(run_attempt > 1, ifNull(run_started_at, created_at), created_at) < {until:DateTime64(3, 'UTC')}
    )
) AS j
INNER JOIN events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}) AS r
    ON r.run_id = j.run_id AND r.run_attempt = j.run_attempt;

-- INFRA-4858's R3 job times: for each workflow file, job name and run kind, the counted jobs (their
-- count, and the median, 90th percentile and longest of their times, each median and percentile by
-- nearest rank), and whether the 90th percentile reaches R3's bar of 45 minutes.
CREATE OR REPLACE VIEW events.repository_ci_job_times
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, path, name, kind, length(times) AS jobs,
    times[toUInt64(ceil(0.5 * length(times)))] AS median_seconds,
    times[toUInt64(ceil(0.9 * length(times)))] AS p90_seconds,
    times[length(times)] AS max_seconds,
    toUInt8(p90_seconds >= 2700) AS reaches_bar
FROM (
    SELECT repository, path, name, kind, arraySort(groupArray(assumeNotNull(job_seconds))) AS times
    FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE counted = 1
    GROUP BY repository, path, name, kind
);

-- Each pull-request head and merge group whose first run of a required workflow was made in
-- [since, until), with the jobs of those runs. required is the checks the default branch requires,
-- as the caller reads them from the repository's ruleset: the store holds no ruleset. A required
-- workflow's run is a first attempt on the head with a job whose name is one of them. The heads
-- are those with a first attempt made in the window, and each head's runs are read from its first
-- run to its last, whenever they were made, so its first run, and so its start and whether it is
-- in the window, do not depend on the window a query names. A head is open while one of those runs or jobs has not completed, and its wait
-- is then null. A run an edit of the pull request started (edit_triggered) leaves the head's code
-- as it was, so it is no part of the wait: edit_runs counts such runs of a required workflow on the
-- head, and edit_run_seconds adds their times, each from its creation to its end. jobs holds each
-- completed job of the other runs: (run_id, job_id, path, name,
-- queued_at, started_at, completed_at, ran, steps_read, steps), and run_times each run's (run_id,
-- created_at).
CREATE OR REPLACE VIEW events.repository_ci_heads
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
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
            since = least({since:DateTime64(3, 'UTC')}, assumeNotNull(ifNull((
                SELECT min(created_at) FROM events.ci_runs
                WHERE repository = lower({repository:String}) AND run_attempt = 1 AND head_sha IN (
                    SELECT head_sha
                    FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
                    WHERE run_attempt = 1 AND kind IN ('pull_request', 'merge_group') AND edit_triggered = 0
                )), {since:DateTime64(3, 'UTC')}))),
            until = greatest({until:DateTime64(3, 'UTC')}, assumeNotNull(ifNull((
                SELECT max(created_at) FROM events.ci_runs
                WHERE repository = lower({repository:String}) AND run_attempt = 1 AND head_sha IN (
                    SELECT head_sha
                    FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
                    WHERE run_attempt = 1 AND kind IN ('pull_request', 'merge_group') AND edit_triggered = 0
                )), {until:DateTime64(3, 'UTC')})) + INTERVAL 1 SECOND))
        WHERE run_attempt = 1 AND kind IN ('pull_request', 'merge_group') AND run_created_at IS NOT NULL AND head_sha IN (
            SELECT head_sha
            FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
            WHERE run_attempt = 1 AND kind IN ('pull_request', 'merge_group') AND edit_triggered = 0
        )
    )
    WHERE required_run
    GROUP BY repository, kind, head_sha
    HAVING runs > 0 AND first_run_at >= {since:DateTime64(3, 'UTC')} AND first_run_at < {until:DateTime64(3, 'UTC')}
);

-- The wait of each pull-request head and merge group (INFRA-4858's R3): from the creation of the
-- first run on it of a required workflow to the end of the last job of those runs, first attempts
-- only, leaving out each run an edit of the pull request started, which edit_runs and
-- edit_run_seconds give apart.
CREATE OR REPLACE VIEW events.repository_ci_waits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, head_sha, pull_request, first_run_at, last_job_at, wait_seconds, is_open, runs, job_count, edit_runs, edit_run_seconds
FROM events.repository_ci_heads(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
    required = {required:Array(String)});

-- For pull-request heads and for merge groups: how many waits ended and how many are open, and the
-- median, 90th percentile and longest of the ended waits by nearest rank, and whether the 90th
-- percentile reaches R3's bar of 45 minutes. For merge groups, r7_ceiling_minutes is the highest
-- status check timeout INFRA-4858's R7 allows the merge queue: the larger of 45 minutes and the
-- longest ended wait, rounded up to the next 5 minutes. With no required check, each row reads "no
-- required check" and gives no figure.
CREATE OR REPLACE VIEW events.repository_ci_wait_summary
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, k.kind AS kind,
    if(empty({required:Array(String)}), 'no required check', 'measured') AS state,
    if(empty({required:Array(String)}), NULL, toNullable(length(w.waits))) AS waits,
    if(empty({required:Array(String)}), NULL, toNullable(w.open)) AS open,
    if(empty(w.waits), NULL, toNullable(w.waits[toUInt64(ceil(0.5 * length(w.waits)))])) AS median_seconds,
    if(empty(w.waits), NULL, toNullable(w.waits[toUInt64(ceil(0.9 * length(w.waits)))])) AS p90_seconds,
    if(empty(w.waits), NULL, toNullable(w.waits[length(w.waits)])) AS max_seconds,
    if(empty(w.waits), NULL, toNullable(toUInt8(p90_seconds >= 2700))) AS reaches_bar,
    if(k.kind != 'merge_group' OR empty(w.waits), NULL, toNullable(toUInt32(greatest(45, ceil(w.waits[length(w.waits)] / 300) * 5)))) AS r7_ceiling_minutes
FROM (SELECT arrayJoin(['pull_request', 'merge_group']) AS kind) AS k
LEFT JOIN (
    SELECT kind, arraySort(groupArrayIf(assumeNotNull(wait_seconds), is_open = 0)) AS waits, countIf(is_open = 1) AS open
    FROM events.repository_ci_heads(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
        required = {required:Array(String)})
    GROUP BY kind
) AS w ON w.kind = k.kind;

-- The critical path of each ended wait, in parts that add up to it. The path ends with the job
-- that ended last; the job before each job on it is the job of the same run that ended last at or
-- before that job's queued time. The parts: "later run", from the head's first run's creation to
-- the creation of the run on the path, where that run was made later; "run queue", from that run's
-- creation to its first job's queued time on the path; for each job on the path its "runner wait",
-- then each "step" (its start to its end) and "outside steps" (the rest of the job's time), or
-- "job" where the job's steps were not collected; and "between jobs", from one job's end to the
-- next job's queued time. A part is the difference of GitHub's own times as they stand, so the
-- parts add up to the wait; where GitHub's times put a part's end before its start (a skipped job
-- completed a second before it was queued), the part is negative and inconsistent is 1, which the
-- part ranks count. No source in the store gives a build-cluster Job's parts (ci-route's records),
-- so a step that submits one is one part.
CREATE OR REPLACE VIEW events.repository_ci_wait_parts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, head_sha, pull_request, wait_seconds, part_index, item.1 AS part, item.2 AS path, item.3 AS job,
    item.4 AS step, item.5 AS seconds, toUInt8(item.5 < 0) AS inconsistent
FROM (
    SELECT repository, kind, head_sha, pull_request, wait_seconds, first_run_at,
        arrayReverseSort(x -> (x.7, x.2), jobs) AS by_end,
        by_end[1] AS last,
        arrayFilter(x -> x.1 = last.1 AND x.2 != last.2, by_end) AS earlier,
        arrayReverse(arrayFold((acc, x) -> if(x.7 <= acc.1, (x.5, arrayPushBack(acc.2, x)), acc), earlier, (last.5, [last])).2) AS path_jobs,
        arrayFirst(x -> x.1 = last.1, run_times).2 AS run_at,
        arrayConcat(
            if(run_at > first_run_at, [('later run', '', '', '', dateDiff('millisecond', first_run_at, run_at) / 1000)], []),
            arrayFlatten(arrayMap(i -> arrayConcat(
                [if(i = 1, ('run queue', path_jobs[i].3, '', '', dateDiff('millisecond', run_at, path_jobs[i].5) / 1000),
                    ('between jobs', path_jobs[i].3, path_jobs[i].4, '', dateDiff('millisecond', path_jobs[i - 1].7, path_jobs[i].5) / 1000))],
                [('runner wait', path_jobs[i].3, path_jobs[i].4, '',
                    dateDiff('millisecond', path_jobs[i].5, if(path_jobs[i].8 = 1, path_jobs[i].6, path_jobs[i].7)) / 1000)],
                if(path_jobs[i].8 = 0, [],
                    if(path_jobs[i].9 = 0, [('job', path_jobs[i].3, path_jobs[i].4, '', dateDiff('millisecond', path_jobs[i].6, path_jobs[i].7) / 1000)],
                        arrayConcat(
                            arrayMap(s -> ('step', path_jobs[i].3, path_jobs[i].4, s.2,
                                    dateDiff('millisecond', assumeNotNull(s.5), assumeNotNull(s.6)) / 1000),
                                arrayFilter(s -> s.5 IS NOT NULL AND s.6 IS NOT NULL AND s.6 >= s.5, path_jobs[i].10)),
                            [('outside steps', path_jobs[i].3, path_jobs[i].4, '', dateDiff('millisecond', path_jobs[i].6, path_jobs[i].7) / 1000
                                - arraySum(arrayMap(s -> dateDiff('millisecond', assumeNotNull(s.5), assumeNotNull(s.6)) / 1000,
                                    arrayFilter(s -> s.5 IS NOT NULL AND s.6 IS NOT NULL AND s.6 >= s.5,
                                        path_jobs[i].10))))])))),
                arrayEnumerate(path_jobs)))) AS parts
    FROM events.repository_ci_heads(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
        required = {required:Array(String)})
    WHERE is_open = 0
)
ARRAY JOIN parts AS item, arrayEnumerate(parts) AS part_index;

-- The parts of the critical paths ranked, for pull-request heads and for merge groups apart: by
-- their mean minutes over the heads whose wait is at or above the 90th percentile of the kind's
-- ended waits, a head without the part counting 0. heads is how many such heads there are, and
-- heads_with_part how many of them hold the part, and inconsistent_parts how many of its parts are
-- negative.
CREATE OR REPLACE VIEW events.repository_ci_wait_part_ranks
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, row_number() OVER (PARTITION BY kind ORDER BY mean_minutes DESC, part, path, job, step) AS rank,
    part, path, job, step, mean_minutes, heads, heads_with_part, inconsistent_parts
FROM (
    SELECT p.repository AS repository, p.kind AS kind, p.part AS part, p.path AS path, p.job AS job, p.step AS step,
        sum(p.seconds) / 60 / any(t.heads) AS mean_minutes, any(t.heads) AS heads, uniqExact(p.head_sha) AS heads_with_part,
        countIf(p.inconsistent = 1) AS inconsistent_parts
    FROM events.repository_ci_wait_parts(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
        required = {required:Array(String)}) AS p
    INNER JOIN (
        SELECT kind, waits[toUInt64(ceil(0.9 * length(waits)))] AS p90, arrayCount(x -> x >= p90, waits) AS heads
        FROM (
            SELECT kind, arraySort(groupArray(assumeNotNull(wait_seconds))) AS waits
            FROM events.repository_ci_waits(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
                required = {required:Array(String)})
            WHERE is_open = 0
            GROUP BY kind
        )
    ) AS t ON t.kind = p.kind
    WHERE p.wait_seconds >= t.p90
    GROUP BY p.repository, p.kind, p.part, p.path, p.job, p.step
);

-- The merge queue's moves of the repository's pull requests, from GitHub's pull_request deliveries:
-- each entry (enqueued) and removal (dequeued) at the time the listener received it, and each
-- merge at its merged_at. The pull request's updated_at, which these deliveries also carry, does
-- not move when the queue takes or drops it, so it does not time them. A removal with reason MERGE,
-- or one a merge of the same pull request follows within 1 s, is the merge.
CREATE OR REPLACE VIEW events.repository_ci_queue_moves
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT d.number AS pull_request, d.action AS action, d.at AS at, d.reason AS reason, m.merged_at AS merged_at,
    toUInt8(ifNull(d.action = 'dequeued' AND (d.reason = 'MERGE' OR (m.merged_at >= d.at AND m.merged_at <= d.at + INTERVAL 1 SECOND)), false)) AS is_merge
FROM (
    SELECT number, action, received_at AS at, JSONExtractString(payload, 'reason') AS reason
    FROM events.github_deliveries FINAL
    WHERE repository = lower({repository:String}) AND kind = 'pr' AND action IN ('enqueued', 'dequeued')
) AS d
LEFT JOIN (
    SELECT number, toNullable(min(parseDateTime64BestEffort(JSONExtractString(payload, 'merged_at'), 3, 'UTC'))) AS merged_at
    FROM events.github_deliveries FINAL
    WHERE repository = lower({repository:String}) AND kind = 'pr' AND action = 'closed' AND JSONExtractString(payload, 'merged_at') != ''
    GROUP BY number
) AS m ON m.number = d.number;

-- For each pull request merged in [since, until) after an entry into the merge queue: its first
-- entry, its merge, the time between them, and how many times the queue took it and dropped it
-- before the merge.
CREATE OR REPLACE VIEW events.repository_ci_queue_times
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, pull_request, min(at) AS first_entered_at, assumeNotNull(any(merge_at)) AS merged_at,
    dateDiff('millisecond', first_entered_at, merged_at) / 1000 AS queue_seconds,
    countIf(action = 'enqueued') AS entries, countIf(action = 'dequeued' AND is_merge = 0) AS removals
FROM (
    SELECT pull_request, action, at, is_merge, merged_at AS merge_at
    FROM events.repository_ci_queue_moves(repository = {repository:String})
    WHERE merged_at >= {since:DateTime64(3, 'UTC')} AND merged_at < {until:DateTime64(3, 'UTC')} AND at <= merged_at
)
GROUP BY pull_request
HAVING entries > 0;

-- Each removal from the merge queue in [since, until) that is no merge, with GitHub's reason.
CREATE OR REPLACE VIEW events.repository_ci_queue_removals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, pull_request, at AS removed_at, reason, toUInt8(merged_at IS NOT NULL) AS merged_later
FROM events.repository_ci_queue_moves(repository = {repository:String})
WHERE action = 'dequeued' AND is_merge = 0 AND at >= {since:DateTime64(3, 'UTC')} AND at < {until:DateTime64(3, 'UTC')};

-- Each job that ran in a pull request's merge group after a job of the same workflow file and name
-- ran on that pull request, with over_ten where that job's 90th percentile on pull requests in the
-- window is over 10 minutes, which INFRA-4858's R5 forbids. That percentile is over every
-- pull-request run of the job, a fork's run that names no pull request among them; only the match of
-- a merge group's job to its pull request's needs the number. events.repository_ci_rework and
-- events.repository_ci_r5_counts read it.
CREATE OR REPLACE VIEW events.repository_ci_double_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH jobs AS (
    SELECT * FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE ran = 1 AND kind IN ('pull_request', 'merge_group')
)
SELECT g.run_id AS run_id, g.run_attempt AS run_attempt, g.job_id AS job_id, g.workflow AS workflow, g.path AS path, g.name AS name,
    g.head_sha AS head_sha, g.pull_request AS pull_request, g.runner_minutes AS runner_minutes, toUInt8(ifNull(t.p90 > 600, false)) AS over_ten
FROM (SELECT * FROM jobs WHERE kind = 'merge_group' AND pull_request > 0) AS g
INNER JOIN (
    SELECT pull_request, path, name FROM jobs WHERE kind = 'pull_request' AND pull_request > 0 GROUP BY pull_request, path, name
) AS p ON p.pull_request = g.pull_request AND p.path = g.path AND p.name = g.name
LEFT JOIN (
    SELECT path, name, toNullable(times[toUInt64(ceil(0.9 * length(times)))]) AS p90
    FROM (
        SELECT path, name, arraySort(groupArray(assumeNotNull(job_seconds))) AS times
        FROM jobs WHERE kind = 'pull_request' AND counted = 1 GROUP BY path, name
    )
) AS t ON t.path = g.path AND t.name = g.name;

-- The work done again, one row for each item with its runner-minutes and its jobs: each re-run
-- attempt (an attempt after the first at the same head), each run attempt that ended cancelled, a
-- run with no job included (its jobs 0), each job that ran in a pull request's merge group after a
-- job of the same workflow file and name ran on that pull request (over_ten where that job's 90th
-- percentile on pull requests in the window is over 10 minutes, which INFRA-4858's R5 forbids), and
-- each job that ran and ended cancelled, with whether it timed out.
CREATE OR REPLACE VIEW events.repository_ci_rework
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    jobs AS (
        SELECT * FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    ),
    attempts AS (
        SELECT r.run_id AS run_id, r.run_attempt AS run_attempt, r.workflow AS workflow, r.path AS path, r.head_sha AS head_sha,
            r.pull_request AS pull_request, r.status AS status, r.conclusion AS conclusion,
            toUInt64(ifNull(j.jobs, 0)) AS jobs, toUInt64(ifNull(j.minutes, 0)) AS minutes
        FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}) AS r
        LEFT JOIN (SELECT run_id, run_attempt, count() AS jobs, sum(runner_minutes) AS minutes FROM jobs GROUP BY run_id, run_attempt) AS j
            ON j.run_id = r.run_id AND j.run_attempt = r.run_attempt
    )
SELECT lower({repository:String}) AS repository, item, run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request,
    jobs, runner_minutes, timed_out, over_ten
FROM (
    SELECT 're-run' AS item, run_id, run_attempt, toUInt64(0) AS job_id, workflow, path, '' AS name, head_sha, pull_request, jobs,
        minutes AS runner_minutes, toUInt8(0) AS timed_out, toUInt8(0) AS over_ten
    FROM attempts
    WHERE run_attempt > 1
    UNION ALL
    SELECT 'cancelled run', run_id, run_attempt, toUInt64(0), workflow, path, '', head_sha, pull_request, jobs, minutes, toUInt8(0), toUInt8(0)
    FROM attempts
    WHERE status = 'completed' AND conclusion = 'cancelled'
    UNION ALL
    SELECT 'double run', run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request, toUInt64(1), runner_minutes,
        toUInt8(0), over_ten
    FROM events.repository_ci_double_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    UNION ALL
    SELECT 'cancelled job', run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request, toUInt64(1), runner_minutes, timed_out, toUInt8(0)
    FROM jobs
    WHERE ran = 1 AND conclusion = 'cancelled'
);

-- The work done again by item: how many, their runner-minutes, the runs among them with no job,
-- the cancelled jobs that timed out, and the double runs that R5 forbids.
CREATE OR REPLACE VIEW events.repository_ci_rework_summary
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, item, count() AS items, sum(runner_minutes) AS runner_minutes,
    countIf(item IN ('re-run', 'cancelled run') AND jobs = 0) AS jobless, sum(timed_out) AS timed_out, sum(over_ten) AS over_ten
FROM events.repository_ci_rework(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
GROUP BY item;

-- The runner-minutes and their price, by runner kind and price class: the jobs that ran and their
-- minutes, each job's rounded up to a whole minute, and their dollars at the price of the class.
-- The class is read from the job's first label as theorem-labs/agent-infra's
-- spend/github-actions/load.sh (price_jq, at 9c136260ae77) reads it: a label that names its cores
-- (ubuntu-24.04-4core) is that larger runner, ubuntu-slim the 1-core runner, another ubuntu label
-- the standard 2-core runner, with arm, windows, gpu and macos apart. A self-hosted pool's minute
-- costs as a GitHub-hosted Linux runner with as many cores as the pool declares, or the next larger
-- size (INFRA-4858's R3); the pool's cores are read from its label's <N>cpu (linux-16cpu-ephemeral),
-- and a label that names none is the class unpriced:<label>, whose dollars are null: its pool's
-- cores are in agent-infra's cluster-grants, which the store does not hold. The prices, in
-- thousandths of a dollar a minute, are spend/github-actions/runner_prices.json at the same commit,
-- which GitHub's runner pricing page gave on 2026-10-28. GitHub's bill, which the store does not
-- hold, gives the dollars theorem-labs paid for its GitHub-hosted minutes.
CREATE OR REPLACE VIEW events.repository_ci_runner_minutes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH map('linux-1core', 2, 'linux-2core', 6, 'linux-2core-arm', 5, 'windows-2core', 10, 'windows-2core-arm', 10, 'macos', 62,
    'linux-2core-advanced', 6, 'linux-4core', 12, 'linux-8core', 22, 'linux-16core', 42, 'linux-32core', 82, 'linux-64core', 162,
    'linux-96core', 252, 'windows-4core', 22, 'windows-8core', 42, 'windows-16core', 82, 'windows-32core', 162, 'windows-64core', 322,
    'windows-96core', 552, 'macos-12core', 77, 'linux-2core-arm-larger', 5, 'linux-4core-arm', 8, 'linux-8core-arm', 14,
    'linux-16core-arm', 26, 'linux-32core-arm', 50, 'linux-64core-arm', 98, 'windows-2core-arm-larger', 8, 'windows-4core-arm', 14,
    'windows-8core-arm', 26, 'windows-16core-arm', 50, 'windows-32core-arm', 98, 'windows-64core-arm', 194, 'macos-m2pro', 102,
    'linux-4core-gpu', 52, 'windows-4core-gpu', 102) AS thousandths
SELECT lower({repository:String}) AS repository, runner_kind, price_class, count() AS jobs, sum(minutes) AS runner_minutes,
    if(mapContains(thousandths, price_class), toNullable(thousandths[price_class] / 1000), NULL) AS dollars_per_minute,
    if(mapContains(thousandths, price_class), toNullable(sum(minutes) * thousandths[price_class] / 1000), NULL) AS dollars
FROM (
    SELECT runner_kind, runner_minutes AS minutes,
        lower(if(empty(labels), '', labels[1])) AS label,
        extract(label, '([0-9]+)[-_]?core') AS cores, extract(label, '([0-9]+)cpu') AS cpus,
        position(label, 'arm') > 0 AS arm, position(label, 'windows') > 0 AS windows, position(label, 'gpu') > 0 AS gpu,
        multiIf(cores != '', multiIf(gpu AND windows, concat('windows-', cores, 'core-gpu'), gpu, concat('linux-', cores, 'core-gpu'),
                windows AND arm, concat('windows-', cores, 'core-arm'), windows, concat('windows-', cores, 'core'),
                arm, concat('linux-', cores, 'core-arm'), concat('linux-', cores, 'core')),
            '') AS sized,
        multiIf(sized = 'linux-2core', 'linux-2core-advanced', sized != '' AND cores IN ('1', '2'), concat(sized, '-larger'), sized != '', sized,
            startsWith(label, 'macos') AND endsWith(label, '-xlarge'), 'macos-m2pro',
            startsWith(label, 'macos') AND endsWith(label, '-large'), 'macos-12core',
            startsWith(label, 'macos'), 'macos',
            windows AND arm, 'windows-2core-arm', windows, 'windows-2core',
            label = 'ubuntu-slim', 'linux-1core',
            startsWith(label, 'ubuntu') AND arm, 'linux-2core-arm', startsWith(label, 'ubuntu'), 'linux-2core',
            cpus != '', concat('linux-', toString(arrayFirst(size -> size >= toUInt32(cpus), [2, 4, 8, 16, 32, 64, 96])), 'core'),
            concat('unpriced:', label)) AS price_class
    FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE ran = 1
)
GROUP BY runner_kind, price_class;

-- The pull requests merged in [since, until), by their base branch, and the run attempts made in the
-- window for each one merged into the default branch. default_branch is the newest that the
-- repository's workflow_job deliveries named; where the store read none, it is empty and the
-- figures of the default branch are null.
CREATE OR REPLACE VIEW events.repository_ci_merges
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT argMax(default_branch, received_at) FROM events.ci_jobs WHERE repository = lower({repository:String}) AND steps_read = 1) AS branch,
    (SELECT count() FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})) AS run_count
SELECT lower({repository:String}) AS repository, branch AS default_branch, count() AS merged,
    if(branch = '', NULL, toNullable(countIf(base_ref = branch))) AS merged_into_default, run_count AS runs,
    if(ifNull(merged_into_default, 0) = 0, NULL, toNullable(run_count / assumeNotNull(merged_into_default))) AS runs_per_merged
FROM (
    SELECT number, any(JSONExtractString(payload, 'base_ref')) AS base_ref,
        min(parseDateTime64BestEffort(JSONExtractString(payload, 'merged_at'), 3, 'UTC')) AS merged_at
    FROM events.github_deliveries FINAL
    WHERE repository = lower({repository:String}) AND kind = 'pr' AND action = 'closed' AND JSONExtractString(payload, 'merged_at') != ''
    GROUP BY number
)
WHERE merged_at >= {since:DateTime64(3, 'UTC')} AND merged_at < {until:DateTime64(3, 'UTC')};

-- INFRA-4858's R5 counts that the store's records give: each double run of a job whose 90th
-- percentile on pull requests is over 10 minutes; each run started by hand (workflow_dispatch) in
-- the window of a workflow file that the store holds a pull-request run of, whenever it ran; each
-- pull-request run that a label
-- started (trigger labeled or unlabeled); and each job of a run on a push to the default branch.
-- With each, its runner-minutes. R5 holds the last two to lists the store does not hold: the label
-- count to the repositories of cilists.py's LABEL_REPOS, and the push count to the jobs off its
-- DEPLOY_LIST, so here the push count holds every job; a run by hand of a workflow that only a
-- pull-request workflow calls is counted only when the called file itself ran on a pull request.
CREATE OR REPLACE VIEW events.repository_ci_r5_counts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT argMax(default_branch, received_at) FROM events.ci_jobs WHERE repository = lower({repository:String}) AND steps_read = 1) AS branch,
    jobs AS (SELECT * FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})),
    runs AS (SELECT * FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})),
    run_minutes AS (SELECT run_id, run_attempt, sum(runner_minutes) AS minutes FROM jobs GROUP BY run_id, run_attempt)
SELECT lower({repository:String}) AS repository, figure, items, runner_minutes
FROM (
    SELECT 'double run over 10 minutes' AS figure, count() AS items, toUInt64(ifNull(sum(runner_minutes), 0)) AS runner_minutes
    FROM events.repository_ci_double_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE over_ten = 1
    UNION ALL
    SELECT 'run by hand of a pull-request workflow', count(), toUInt64(ifNull(sum(m.minutes), 0))
    FROM runs AS r LEFT JOIN run_minutes AS m ON m.run_id = r.run_id AND m.run_attempt = r.run_attempt
    WHERE r.event = 'workflow_dispatch' AND r.path IN (
        SELECT path FROM events.ci_runs WHERE repository = lower({repository:String}) AND event IN ('pull_request', 'pull_request_target'))
    UNION ALL
    SELECT 'run a label started', count(), toUInt64(ifNull(sum(m.minutes), 0))
    FROM runs AS r LEFT JOIN run_minutes AS m ON m.run_id = r.run_id AND m.run_attempt = r.run_attempt
    WHERE r.trigger IN ('labeled', 'unlabeled')
    UNION ALL
    SELECT 'job on a push to the default branch', count(), toUInt64(ifNull(sum(runner_minutes), 0))
    FROM jobs
    WHERE event = 'push' AND (run_id, run_attempt) IN (SELECT run_id, run_attempt FROM runs WHERE head_branch = branch AND branch != '')
);

-- INFRA-4858's R7 ceilings that the store's records give: for each workflow file and job name of
-- the jobs R3 holds (runs on a pull request, a merge group or a push), the longest time among its
-- runs that reached their end (ran and did not end cancelled), the run and job that set it, and the
-- highest timeout-minutes R7 allows the job: the larger of 45 minutes and that time rounded up to
-- the next 5 minutes. The merge queue's is r7_ceiling_minutes of events.repository_ci_wait_summary.
-- The ceiling each job runs under, its timeout-minutes, is in the workflow files of the daily
-- repository read, which the store does not hold, so whether a ceiling is missing, higher than R7
-- gives or higher than on the day before is not given.
CREATE OR REPLACE VIEW events.repository_ci_ceilings
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, path, name, jobs, longest_seconds, longest.1 AS run_id, longest.2 AS run_attempt, longest.3 AS job_id,
    toUInt32(greatest(45, ceil(longest_seconds / 300) * 5)) AS r7_ceiling_minutes
FROM (
    SELECT path, name, count() AS jobs, max(assumeNotNull(job_seconds)) AS longest_seconds,
        argMax((run_id, run_attempt, job_id), assumeNotNull(job_seconds)) AS longest
    FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE ran = 1 AND conclusion != 'cancelled' AND kind IN ('pull_request', 'merge_group', 'push')
    GROUP BY path, name
);

-- Completeness that the store's records give, for each hour that holds a run attempt, a job no held
-- run attempt names, or a marker: the run attempts held, those GitHub's delivery says completed,
-- those of them with no job held, those whose every held job completed, and that share of the
-- completed runs that hold a job; the jobs held that no held
-- run attempt names; and the CI lane's markers, the deliveries too large to store whole, received
-- in the hour. A completed run whose held job never completed lost that job's last delivery. What
-- GitHub's delivery log lists is not compared: the redelivery sweep publishes no listing, so no
-- figure says which deliveries GitHub sent that the store does not hold.
CREATE OR REPLACE VIEW events.repository_ci_completeness
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, hour, sum(run) AS runs, sum(completed) AS completed_runs,
    sum(jobless) AS jobless_runs, sum(all_jobs_ended) AS runs_all_jobs_ended,
    if(completed_runs - jobless_runs = 0, NULL, toNullable(runs_all_jobs_ended / (completed_runs - jobless_runs))) AS share_all_jobs_ended,
    sum(orphan) AS orphan_jobs, sum(marker) AS markers
FROM (
    SELECT toDateTime(toStartOfHour(r.attempt_at), 'UTC') AS hour, toUInt64(1) AS run, toUInt64(r.status = 'completed') AS completed,
        toUInt64(r.status = 'completed' AND ifNull(j.jobs, 0) = 0) AS jobless,
        toUInt64(r.status = 'completed' AND ifNull(j.jobs, 0) > 0 AND j.open_jobs = 0) AS all_jobs_ended,
        toUInt64(0) AS orphan, toUInt64(0) AS marker
    FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}) AS r
    LEFT JOIN (
        SELECT run_id, run_attempt, count() AS jobs, countIf(status != 'completed') AS open_jobs
        FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
        GROUP BY run_id, run_attempt
    ) AS j ON j.run_id = r.run_id AND j.run_attempt = r.run_attempt
    UNION ALL
    SELECT toDateTime(toStartOfHour(assumeNotNull(created_at)), 'UTC'), 0, 0, 0, 0, 1, 0
    FROM events.ci_jobs FINAL
    WHERE repository = lower({repository:String}) AND created_at >= {since:DateTime64(3, 'UTC')} AND created_at < {until:DateTime64(3, 'UTC')}
        AND (run_id, run_attempt) NOT IN (SELECT run_id, run_attempt FROM events.ci_runs WHERE repository = lower({repository:String}))
    UNION ALL
    SELECT toDateTime(toStartOfHour(received_at), 'UTC'), 0, 0, 0, 0, 0, 1
    FROM events.ci_markers FINAL
    WHERE repository = lower({repository:String}) AND received_at >= {since:DateTime64(3, 'UTC')} AND received_at < {until:DateTime64(3, 'UTC')}
)
GROUP BY hour;

-- The rows legion_reader reads of the views above: none before Dispatch's first snapshot, and none
-- of a repository a project not marked public names, as events.ci_jobs_public keeps them.

CREATE OR REPLACE VIEW events.repository_ci_runs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_job_times_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_job_times(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_waits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_waits(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_wait_summary_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_wait_summary(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_wait_parts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_wait_parts(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_wait_part_ranks_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_wait_part_ranks(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_queue_times_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_queue_times(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_queue_removals_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_queue_removals(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_rework_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_rework(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_rework_summary_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_rework_summary(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_runner_minutes_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_runner_minutes(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_merges_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_merges(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_r5_counts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_r5_counts(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_ceilings_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_ceilings(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.repository_ci_completeness_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_completeness(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories);

GRANT ON CLUSTER events SELECT ON events.ci_run_requests, SELECT ON events.ci_job_steps, SELECT ON events.repository_ci_heads, SELECT ON events.repository_ci_double_runs, SELECT ON events.repository_ci_r5_counts, SELECT ON events.repository_ci_ceilings, SELECT ON events.repository_ci_completeness, SELECT ON events.repository_ci_job_times, SELECT ON events.repository_ci_jobs, SELECT ON events.repository_ci_merges, SELECT ON events.repository_ci_queue_moves, SELECT ON events.repository_ci_queue_removals, SELECT ON events.repository_ci_queue_times, SELECT ON events.repository_ci_rework, SELECT ON events.repository_ci_rework_summary, SELECT ON events.repository_ci_runner_minutes, SELECT ON events.repository_ci_runs, SELECT ON events.repository_ci_wait_part_ranks, SELECT ON events.repository_ci_wait_parts, SELECT ON events.repository_ci_wait_summary, SELECT ON events.repository_ci_waits TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_job_steps_public, SELECT ON events.repository_ci_runs_public, SELECT ON events.repository_ci_jobs_public, SELECT ON events.repository_ci_job_times_public, SELECT ON events.repository_ci_waits_public, SELECT ON events.repository_ci_wait_summary_public, SELECT ON events.repository_ci_wait_parts_public, SELECT ON events.repository_ci_wait_part_ranks_public, SELECT ON events.repository_ci_queue_times_public, SELECT ON events.repository_ci_queue_removals_public, SELECT ON events.repository_ci_rework_public, SELECT ON events.repository_ci_rework_summary_public, SELECT ON events.repository_ci_runner_minutes_public, SELECT ON events.repository_ci_merges_public, SELECT ON events.ci_run_requests_public, SELECT ON events.repository_ci_r5_counts_public, SELECT ON events.repository_ci_ceilings_public, SELECT ON events.repository_ci_completeness_public TO legion_reader, legion_dispatch_reader;
