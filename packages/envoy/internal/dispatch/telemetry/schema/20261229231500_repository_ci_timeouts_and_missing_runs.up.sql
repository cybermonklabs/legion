-- Repository CI: how a job ended, jobs whose run has no row yet, and run attempts with no job.
--
-- A job that GitHub ended timed_out timed out, and that needs no record of its workflow. A job that got
-- a runner and ended cancelled was ended by its time limit or by something else, and only the workflow
-- file at its run's head says which limit it ran under. No record in the store holds that file, so the
-- views read such a job not read, and no fixed limit stands in for it.
--
-- A job is kept when its own delivery names the repository, whether or not its run's row is there: the
-- run's columns are then null. A missing run is no evidence of what a reader may see, so a job whose own
-- delivery names no repository is in no repository's views and in no public view of jobs, and the
-- completeness view counts it.
--
-- A run attempt with no job counts as a run of its head's wait. It has no end, so it gives no wait, and a
-- head with no job that ran in a run with a required check of its own reads open or not measured, never 0.
-- A head does not read so for every job that the store lacks: the comment on events.repository_ci_heads
-- says which missing rows withhold its wait, and which can leave it measured and too short. A run whose
-- file posts a required check is one of its head's before that check has a job, since GitHub queues a job
-- only once the jobs it needs have ended.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW, which keeps the grants.

-- Each job of the run attempts of events.repository_ci_runs, with its run's columns, and each job queued in
-- the window whose run attempt has no row in the store (run_held 0), with every column of the run null.
-- The two are joined by repository, run and attempt. A job belongs to the repository that its own row
-- names. A job of a held attempt is in the window of its attempt, and any other in the window of its own
-- queued time.
--
-- timeout_reading says whether the job's time limit ended it:
--   timed out      GitHub gave the conclusion timed_out.
--   not timed out  It ended any other way, or was cancelled before a runner took it, when no run time
--                  had started.
--   not read       It got a runner and ended cancelled, and no record of the workflow file at its run's
--                  head has been read.
--   missing        The same, and that file does not exist. No source gives this yet.
--   not ended      It has not completed.
-- The rule for a job now not read goes in the last branch of timeout_reading, once the store holds a
-- record of the workflow file at the exact head of the job's run: a read that found the file (200) gives
-- the job's timeout-minutes, or GitHub's default of 360 minutes where the job sets none, and the job timed
-- out where its time reached that; a read that found no file (404) gives missing; any other answer, or no
-- record, stays not read. A file of another commit, or a fixed limit, is no substitute.
--
-- timed_out is 1, 0 or, for the last three, null. counted, R3's rule, is 1 for a job that ran and did not
-- end cancelled or that ran and timed out, 0 for a job that did not run, one that GitHub ended timed_out
-- before a runner took it included, and null for a job that ran and ended cancelled, not read or missing.
--
-- runner_wait_seconds ends at the start of a job that ran, and at the end of one that no runner took, whose
-- start GitHub gives as its creation. A start after the end, or a runner that had a job which did not run
-- (ran 0), as one whose start is not held, does not show that the job never started, so it is null there.
CREATE OR REPLACE VIEW events.repository_ci_jobs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT j.repository AS repository, j.run_id AS run_id, j.run_attempt AS run_attempt, j.job_id AS job_id,
    if(run_held, toNullable(r.workflow), NULL) AS workflow, if(run_held, toNullable(r.path), NULL) AS path, j.name AS name,
    if(run_held, toNullable(r.event), NULL) AS event, if(run_held, toNullable(r.kind), NULL) AS kind,
    if(run_held, toNullable(r.pull_request), NULL) AS pull_request, j.head_sha AS head_sha,
    if(run_held, r.created_at, NULL) AS run_created_at, if(run_held, toNullable(r.status), NULL) AS run_status,
    if(run_held, r.completed_at, NULL) AS run_completed_at, if(run_held, toNullable(r.edit_triggered), NULL) AS edit_triggered,
    j.status AS status, j.conclusion AS conclusion,
    j.created_at AS queued_at, j.started_at AS started_at, j.completed_at AS completed_at,
    j.labels AS labels, j.runner_name AS runner_name, j.runner_group_name AS runner_group_name,
    multiIf(j.runner_name = '', 'none', j.steps_read = 0, 'not collected', j.runner_group_name = 'GitHub Actions', 'GitHub-hosted standard',
        j.runner_group_name = 'proofs', 'GitHub-hosted larger', 'self-hosted') AS runner_kind,
    toUInt8(ifNull(j.runner_name != '' AND j.status = 'completed' AND j.completed_at >= j.started_at, false)) AS ran,
    if(j.created_at IS NULL OR (if(ran, j.started_at, j.completed_at)) IS NULL OR if(ran, j.started_at, j.completed_at) < j.created_at
            OR ifNull(j.started_at > j.completed_at, false) OR (j.runner_name != '' AND ran = 0), NULL,
        dateDiff('millisecond', j.created_at, if(ran, j.started_at, j.completed_at)) / 1000) AS runner_wait_seconds,
    if(ran, dateDiff('millisecond', j.started_at, j.completed_at) / 1000, NULL) AS job_seconds,
    toUInt64(if(ran, ceil(dateDiff('millisecond', j.started_at, j.completed_at) / 60000), 0)) AS runner_minutes,
    multiIf(timeout_reading = 'timed out', toNullable(toUInt8(1)), timeout_reading = 'not timed out', toUInt8(0), NULL) AS timed_out,
    multiIf(ran = 0, toNullable(toUInt8(0)), j.conclusion != 'cancelled', toUInt8(1), timed_out) AS counted,
    j.steps_read AS steps_read,
    CAST(j.steps AS Array(Tuple(UInt32, String, String, String, Nullable(DateTime64(3, 'UTC')), Nullable(DateTime64(3, 'UTC'))))) AS steps,
    multiIf(j.conclusion = 'timed_out', 'timed out', j.status != 'completed', 'not ended',
        j.conclusion != 'cancelled' OR j.runner_name = '', 'not timed out', 'not read') AS timeout_reading,
    r.held AS run_held
FROM (
    SELECT * FROM events.ci_jobs FINAL
    WHERE repository = lower({repository:String}) AND repository != '' AND run_id IN (
        SELECT run_id FROM events.ci_runs
        WHERE repository = lower({repository:String})
            AND if(run_attempt > 1, ifNull(run_started_at, created_at), created_at) >= {since:DateTime64(3, 'UTC')}
            AND if(run_attempt > 1, ifNull(run_started_at, created_at), created_at) < {until:DateTime64(3, 'UTC')}
        UNION ALL
        SELECT run_id FROM events.ci_jobs
        WHERE repository = lower({repository:String}) AND created_at >= {since:DateTime64(3, 'UTC')} AND created_at < {until:DateTime64(3, 'UTC')}
    )
) AS j
LEFT JOIN (
    SELECT *, toUInt8(1) AS held
    FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
) AS r ON r.run_id = j.run_id AND r.run_attempt = j.run_attempt
WHERE r.held = 1 OR (j.created_at >= {since:DateTime64(3, 'UTC')} AND j.created_at < {until:DateTime64(3, 'UTC')}
    AND (j.run_id, j.run_attempt) NOT IN (
        SELECT run_id, run_attempt FROM events.ci_runs
        WHERE repository = lower({repository:String}) AND run_id IN (
            SELECT run_id FROM events.ci_jobs
            WHERE repository = lower({repository:String}) AND created_at >= {since:DateTime64(3, 'UTC')} AND created_at < {until:DateTime64(3, 'UTC')}
        )
    ));

-- INFRA-4858's R3 job times: for each workflow file, job name and run kind, the counted jobs (their
-- count, and the median, 90th percentile and longest of their times, each median and percentile by
-- nearest rank), and whether the 90th percentile reaches R3's bar of 45 minutes. A job whose run has no
-- row has no workflow file to count under, and is left out.
CREATE OR REPLACE VIEW events.repository_ci_job_times
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, path, name, kind, length(times) AS jobs,
    times[toUInt64(ceil(0.5 * length(times)))] AS median_seconds,
    times[toUInt64(ceil(0.9 * length(times)))] AS p90_seconds,
    times[length(times)] AS max_seconds,
    toUInt8(p90_seconds >= 2700) AS reaches_bar
FROM (
    SELECT repository, assumeNotNull(path) AS path, name, assumeNotNull(kind) AS kind, arraySort(groupArray(assumeNotNull(job_seconds))) AS times
    FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE counted = 1 AND run_held = 1
    GROUP BY repository, path, name, kind
);

-- Each pull-request head and merge group whose first run of a required workflow was made in
-- [since, until), with the jobs of those runs. required is the checks the default branch requires,
-- as the caller reads them from the repository's ruleset: the store holds no ruleset. The runs are the
-- first attempts on the head, each read by its own run, and a run is of a required workflow
--   where a job of it, or of another of the head's runs of its workflow file, is named one of them;
--   where a run of its workflow file, on any head, made before it on its UTC day, in the same second or in
--   the 7 days before that day, holds a job so named, whatever jobs it holds itself: the check's own job
--   can be the last that GitHub queues; or
--   where its row names no workflow file: it can be a run of any, and matches no other run, one with no
--   file either included.
-- It is held to each check that makes it one. Of a run whose row names no file nothing says which checks it
-- posts, so its own jobs have to show each required check. Runs are in the order of their creation, which
-- GitHub gives in whole seconds, so of two made in the same second neither is the later one.
-- A run with no job counts in runs, and jobless_runs says how many do. Each head's runs are read from its
-- first run to its last, whenever they were made, so its first run, and so its start and whether it is
-- in the window, do not depend on the window a query names. A repository with no name has no head.
--
-- A run has a check of its own where the job so named ran, which says when it ended and not that it
-- passed: a job that a runner had and that was cancelled ends at its own completed_at. It has one too where
-- GitHub skipped the job in a run that completed and was not cancelled: such a skip accounts for that check
-- of that run alone and gives no time. A job that no runner took in a cancelled run did not run, and a job
-- with no end of its own has none: the end of its run is not its end.
--
-- state says what the wait is. It is open while one of those runs has not completed. It is not measured
-- where the store holds no end of the wait:
--   no job of the runs with a check of their own ran;
--   a run that completed, cancelled or not, lacks a required check that it is held to, unless a job of that
--   check, of the same workflow file, ran on the head in a run made later, and ended no earlier than the run
--   that lacks it completed. That completion bounds a job the store does not hold, whatever became of it,
--   and says nothing of whether there was one. A check of one workflow file or of one name stands for no
--   other: the store does not hold which checks the file posts at the run's commit, so a check that moved
--   to another file reads as one that was lost;
--   a run that completed lacks no check, and the end or the queued time of another job of it is not held, or
--   a runner had that job and its start is not held or is after its end, so its times do not say when it ran;
--   a job on the head, whatever its name and attempt, or a later attempt of a run on it, is of a run whose
--   first attempt has no row. A job names its run and not the run's workflow file, event or times, and a
--   later attempt, which a row with no attempt number is read as, says only that there was a first, so that
--   attempt can be one of the head's, made before the others. The run is left out where the row of a later
--   attempt of it, which has its file and event, shows that it is not: by its event, or since no run of the
--   file posted a required check before it in those days or on the head. A first attempt's job named as a
--   required check is never left out, and no time of a later attempt is part of a wait. The jobs are read
--   from events.ci_jobs_by_head, which holds no job stored before that table was made until its one-time
--   fill;
--   a marker on the head (events.ci_markers), a delivery too large to store whole, names a job that has no
--   row, or a run whose first attempt has no row and that no later attempt's row leaves out. A marker is no
--   job, start, end or attempt: its row gives a commit and the id of the job or the run, and not its name,
--   attempt, start or end, nor a job's run. So what it names can be a first attempt that the head waits for,
--   a job that is no required check included. Once the row is there, the head is read from it and the marker
--   adds nothing. A marker of another commit or repository, or one with no id, changes nothing.
-- A run with no row, job or marker of this repository leaves no sign in state. Neither does a job of a held
-- run that has neither a row nor a marker of its own, unless it is a required check that the run's file is
-- known to post: a run is not held to a check that its file is not known to post, and is not counted where
-- its file is not known to post any. The head can then read measured with a wait that is too short. checks
-- reads not measured for a required check so lost, unless another job of that name ran. Such a job can still
-- be counted in withheld_jobs of events.repository_ci_completeness, by the hour and not by the head, where
-- its delivery names no repository.
-- It is measured otherwise. The wait is null unless it is measured. checks gives the same reading for each
-- required check: measured where a job of that name ran in those runs, open where none has and the head is
-- open, and not measured otherwise, as for a check that GitHub skipped or that no Actions job posts.
--
-- A run an edit of the pull request started (edit_triggered) leaves the head's code as it was, so it is
-- no part of the wait: edit_runs counts such runs of a required workflow on the head, and
-- edit_run_seconds adds their times, each from its creation to its end. jobs holds each completed job of
-- the other runs that have a required check of their own: (run_id, job_id, path, name, queued_at,
-- started_at, completed_at, ran, steps_read, steps), with ran as events.repository_ci_jobs gives it. The
-- wait ends with the last of them that ran, so a run cancelled before its check ran can start a head's wait
-- and never ends it. run_times holds each of the other runs' (run_id, created_at).
CREATE OR REPLACE VIEW events.repository_ci_heads
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    head_commits AS (
        SELECT head_sha
        FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
        WHERE {repository:String} != '' AND run_attempt = 1 AND kind IN ('pull_request', 'merge_group') AND edit_triggered = 0
    ),
    (SELECT (min(created_at), max(created_at)) FROM events.ci_runs
        WHERE repository = lower({repository:String}) AND head_sha IN (
            SELECT head_sha FROM events.ci_runs
            WHERE repository = lower({repository:String}) AND run_attempt = 1 AND event IN ('pull_request', 'pull_request_target', 'merge_group')
                AND created_at >= {since:DateTime64(3, 'UTC')} AND created_at < {until:DateTime64(3, 'UTC')}
        )) AS made_at,
    assumeNotNull(least({since:DateTime64(3, 'UTC')}, ifNull(made_at.1, {since:DateTime64(3, 'UTC')}))) AS from_at,
    assumeNotNull(greatest({until:DateTime64(3, 'UTC')}, ifNull(made_at.2, {until:DateTime64(3, 'UTC')}) + INTERVAL 1 SECOND)) AS to_at,
    required_paths AS (
        SELECT path, groupArray((made_on, name, first_at)) AS posted
        FROM (
            SELECT r.path AS path, toDate(assumeNotNull(r.created_at)) AS made_on, j.name AS name, min(assumeNotNull(r.created_at)) AS first_at
            FROM (
                SELECT run_id, name FROM events.ci_jobs
                WHERE repository = lower({repository:String}) AND has({required:Array(String)}, name) AND run_id IN (
                    SELECT run_id FROM events.ci_runs
                    WHERE repository = lower({repository:String}) AND created_at >= from_at - INTERVAL 8 DAY AND created_at < to_at
                )
            ) AS j
            INNER JOIN (
                SELECT run_id, path, created_at FROM events.ci_runs
                WHERE repository = lower({repository:String}) AND path != '' AND created_at >= from_at - INTERVAL 8 DAY AND created_at < to_at
            ) AS r ON r.run_id = j.run_id
            GROUP BY path, made_on, name
        )
        GROUP BY path
    ),
    head_files AS (
        SELECT head_sha, path FROM events.ci_runs
        WHERE repository = lower({repository:String}) AND created_at >= from_at AND created_at < to_at AND run_id IN (
            SELECT run_id FROM events.ci_jobs
            WHERE repository = lower({repository:String}) AND has({required:Array(String)}, name) AND run_id IN (
                SELECT run_id FROM events.ci_runs
                WHERE repository = lower({repository:String}) AND created_at >= from_at AND created_at < to_at
            )
        )
    ),
    outside_runs AS (
        SELECT r.run_id AS run_id
        FROM (
            SELECT run_id, path, event, head_sha, assumeNotNull(created_at) AS made FROM events.ci_runs
            WHERE repository = lower({repository:String}) AND run_attempt != 1 AND path != '' AND event != '' AND created_at >= from_at AND created_at < to_at
        ) AS r
        LEFT JOIN required_paths AS p ON p.path = r.path
        WHERE r.event NOT IN ('pull_request', 'pull_request_target', 'merge_group')
            OR (NOT arrayExists(x -> x.1 >= toDate(r.made) - 7 AND x.3 <= r.made, p.posted) AND (r.head_sha, r.path) NOT IN (SELECT head_sha, path FROM head_files))
    ),
    markers AS (
        SELECT head_sha, event, object_id FROM events.ci_markers
        WHERE repository = lower({repository:String}) AND object_id != 0
    ),
    unheld_heads AS (
        SELECT head_sha
        FROM (
            SELECT head_sha, run_id, toUInt8(run_attempt = 1 AND has({required:Array(String)}, name)) AS of_check FROM events.ci_jobs_by_head
            WHERE repository = lower({repository:String}) AND head_sha IN (SELECT head_sha FROM head_commits)
            UNION ALL
            SELECT head_sha, run_id, toUInt8(0) AS of_check FROM events.ci_runs
            WHERE repository = lower({repository:String}) AND run_attempt != 1 AND head_sha IN (SELECT head_sha FROM head_commits)
            UNION ALL
            SELECT head_sha, object_id AS run_id, toUInt8(0) AS of_check FROM markers WHERE event = 'workflow_run'
        )
        WHERE (of_check = 1 OR run_id NOT IN (SELECT run_id FROM outside_runs))
            AND run_id NOT IN (
                SELECT run_id FROM events.ci_runs
                WHERE repository = lower({repository:String}) AND run_attempt = 1 AND created_at >= from_at AND created_at < to_at
            )
        UNION ALL
        SELECT head_sha FROM markers
        WHERE event = 'workflow_job' AND object_id NOT IN (
            SELECT job_id FROM events.ci_jobs
            WHERE repository = lower({repository:String}) AND job_id IN (SELECT object_id FROM markers WHERE event = 'workflow_job')
        )
    )
SELECT repository, kind, head_sha, pull_request, first_run_at, runs, length(jobs) AS job_count, toUInt8(state = 'open') AS is_open,
    if(state = 'measured', arrayMax(x -> x.7, arrayFilter(x -> x.8 = 1, jobs)), NULL) AS last_job_at,
    if(state = 'measured', dateDiff('millisecond', first_run_at, assumeNotNull(last_job_at)) / 1000, NULL) AS wait_seconds,
    edit_runs, edit_run_seconds, run_times, jobs,
    multiIf(open_runs > 0, 'open',
        NOT arrayExists(job -> job.8 = 1, jobs) OR unheld_job = 1 OR unended_jobs > 0 OR arrayExists(run -> arrayExists(check -> NOT arrayExists(job ->
            run.path != '' AND job.3 = run.path AND job.4 = check AND job.8 = 1 AND ifNull(job.7 >= run.ended, false)
                AND arrayExists(x -> x.1 = job.1 AND x.2 > run.made, run_times), jobs), run.checks), lacking_runs), 'not measured', 'measured') AS state,
    jobless_runs,
    mapFromArrays(arrayDistinct({required:Array(String)}), arrayMap(check -> multiIf(arrayExists(x -> x.4 = check AND x.8 = 1, jobs), 'measured', state = 'open', 'open', 'not measured'),
        arrayDistinct({required:Array(String)}))) AS checks
FROM (
    SELECT lower({repository:String}) AS repository, kind, head_sha, max(pull_request) AS pull_request, minIf(run_created_at, edit_triggered = 0) AS first_run_at,
        uniqExactIf(run_id, edit_triggered = 0) AS runs, uniqExactIf(run_id, run_status != 'completed' AND edit_triggered = 0) AS open_runs,
        countIf(has_job = 1 AND empty(lacking) AND (status != 'completed' OR completed_at IS NULL OR queued_at IS NULL OR (runner_name != '' AND ran = 0))
            AND edit_triggered = 0) AS unended_jobs,
        groupArrayIf((run_id, job_id, path, name, assumeNotNull(queued_at), assumeNotNull(ifNull(started_at, queued_at)),
            assumeNotNull(completed_at), ran, steps_read, steps),
            has_check = 1 AND status = 'completed' AND completed_at IS NOT NULL AND queued_at IS NOT NULL AND edit_triggered = 0) AS jobs,
        groupUniqArrayIf((run_id, run_created_at), edit_triggered = 0) AS run_times,
        uniqExactIf(run_id, edit_triggered = 1) AS edit_runs,
        arraySum(arrayMap(x -> x.2, groupUniqArrayIf((run_id, dateDiff('millisecond', run_created_at, assumeNotNull(run_completed_at)) / 1000),
            edit_triggered = 1 AND run_completed_at IS NOT NULL))) AS edit_run_seconds,
        uniqExactIf(run_id, has_job = 0 AND edit_triggered = 0) AS jobless_runs,
        groupUniqArrayIf(CAST((path, run_created_at, run_completed_at, lacking),
            'Tuple(path String, made DateTime64(3, \'UTC\'), ended Nullable(DateTime64(3, \'UTC\')), checks Array(String))'),
            notEmpty(lacking) AND edit_triggered = 0) AS lacking_runs,
        toUInt8(head_sha IN (SELECT head_sha FROM unheld_heads)) AS unheld_job
    FROM (
        SELECT r.kind AS kind, r.head_sha AS head_sha, r.pull_request AS pull_request, r.run_id AS run_id, r.path AS path,
            assumeNotNull(r.created_at) AS run_created_at, r.status AS run_status, r.completed_at AS run_completed_at,
            r.edit_triggered AS edit_triggered, j.has_job AS has_job, j.job_id AS job_id, j.name AS name, j.status AS status, j.created_at AS queued_at,
            j.started_at AS started_at, j.completed_at AS completed_at, j.runner_name AS runner_name, j.ran AS ran, j.steps_read AS steps_read, j.steps AS steps,
            toUInt8(j.has_job = 1 AND has({required:Array(String)}, j.name)) AS named_check,
            groupUniqArrayIf(j.name, named_check = 1 AND (j.ran = 1 OR (j.status != 'completed' AND r.status != 'completed')
                OR (j.conclusion = 'skipped' AND r.status = 'completed' AND r.conclusion NOT IN ('', 'cancelled')))) OVER (PARTITION BY r.run_id) AS own_checks,
            groupUniqArrayIf(j.name, named_check = 1) OVER (PARTITION BY r.kind, r.head_sha, r.path) AS head_checks,
            notEmpty(own_checks) AS has_check,
            arrayFilter(x -> NOT has(own_checks, x), arrayDistinct(if(r.path = '', {required:Array(String)}, arrayConcat(head_checks,
                arrayMap(x -> x.2, arrayFilter(x -> x.1 >= toDate(run_created_at) - 7 AND x.3 <= run_created_at, p.posted)))))) AS lacking,
            has_check = 1 OR notEmpty(lacking) AS required_run
        FROM (
            SELECT run_id, job_id, name, status, conclusion, created_at, started_at, completed_at, runner_name, steps_read, toUInt8(1) AS has_job,
                toUInt8(ifNull(runner_name != '' AND status = 'completed' AND completed_at >= started_at, false)) AS ran,
                CAST(steps AS Array(Tuple(UInt32, String, String, String, Nullable(DateTime64(3, 'UTC')), Nullable(DateTime64(3, 'UTC'))))) AS steps
            FROM events.ci_jobs FINAL
            WHERE repository = lower({repository:String}) AND run_attempt = 1 AND run_id IN (
                SELECT run_id FROM events.ci_runs
                WHERE repository = lower({repository:String}) AND run_attempt = 1 AND head_sha IN (SELECT head_sha FROM head_commits)
            )
        ) AS j
        RIGHT JOIN (
            SELECT * FROM events.repository_ci_runs(repository = {repository:String}, since = from_at, until = to_at)
            WHERE run_attempt = 1 AND kind IN ('pull_request', 'merge_group') AND created_at IS NOT NULL AND head_sha IN (SELECT head_sha FROM head_commits)
        ) AS r ON r.run_id = j.run_id
        LEFT JOIN required_paths AS p ON p.path = r.path
    )
    WHERE required_run = 1
    GROUP BY kind, head_sha
    HAVING runs > 0 AND first_run_at >= {since:DateTime64(3, 'UTC')} AND first_run_at < {until:DateTime64(3, 'UTC')}
);

-- The wait of each pull-request head and merge group (INFRA-4858's R3): from the creation of the first
-- run on it of a required workflow to the end of the last job that ran of those of its runs that have a
-- required check of their own, first attempts only, leaving out each run an edit of the pull request
-- started, which edit_runs and edit_run_seconds give apart. state, jobless_runs and checks are those of
-- events.repository_ci_heads.
CREATE OR REPLACE VIEW events.repository_ci_waits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, head_sha, pull_request, first_run_at, last_job_at, wait_seconds, is_open, runs, job_count, edit_runs, edit_run_seconds,
    state, jobless_runs, checks
FROM events.repository_ci_heads(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
    required = {required:Array(String)});

-- For pull-request heads and for merge groups: how many waits were measured, how many are open and how
-- many are not measured, the runs with no job that they count, and the median, 90th percentile and longest
-- of the measured waits by nearest rank, and whether the 90th percentile reaches R3's bar of 45 minutes.
-- For merge groups, r7_ceiling_minutes is the highest status check timeout INFRA-4858's R7 allows the merge
-- queue: the larger of 45 minutes and the longest measured wait, rounded up to the next 5 minutes. state
-- reads not measured where no wait was measured, and then every figure of the waits' times is null. With no
-- required check, each row reads "no required check" and gives no figure. checks reads each required check
-- over the kind's heads: measured where one head measured it, else open where one is open, else not
-- measured.
CREATE OR REPLACE VIEW events.repository_ci_wait_summary
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, k.kind AS kind,
    multiIf(empty({required:Array(String)}), 'no required check', empty(w.waits), 'not measured', 'measured') AS state,
    if(empty({required:Array(String)}), NULL, toNullable(length(w.waits))) AS waits,
    if(empty({required:Array(String)}), NULL, toNullable(w.open)) AS open,
    if(empty(w.waits), NULL, toNullable(w.waits[toUInt64(ceil(0.5 * length(w.waits)))])) AS median_seconds,
    if(empty(w.waits), NULL, toNullable(w.waits[toUInt64(ceil(0.9 * length(w.waits)))])) AS p90_seconds,
    if(empty(w.waits), NULL, toNullable(w.waits[length(w.waits)])) AS max_seconds,
    if(empty(w.waits), NULL, toNullable(toUInt8(p90_seconds >= 2700))) AS reaches_bar,
    if(k.kind != 'merge_group' OR empty(w.waits), NULL, toNullable(toUInt32(greatest(45, ceil(w.waits[length(w.waits)] / 300) * 5)))) AS r7_ceiling_minutes,
    if(empty({required:Array(String)}), NULL, toNullable(w.not_measured)) AS not_measured,
    if(empty({required:Array(String)}), NULL, toNullable(w.jobless_runs)) AS jobless_runs,
    mapFromArrays(arrayDistinct({required:Array(String)}), arrayMap(check -> multiIf(has(w.readings, (check, 'measured')), 'measured',
        has(w.readings, (check, 'open')), 'open', 'not measured'), arrayDistinct({required:Array(String)}))) AS checks
FROM (SELECT arrayJoin(['pull_request', 'merge_group']) AS kind) AS k
LEFT JOIN (
    SELECT kind, arraySort(groupArrayIf(assumeNotNull(wait_seconds), state = 'measured')) AS waits, countIf(is_open = 1) AS open,
        countIf(state = 'not measured') AS not_measured, sum(jobless_runs) AS jobless_runs,
        groupUniqArrayArray(arrayZip(mapKeys(checks), mapValues(checks))) AS readings
    FROM events.repository_ci_heads(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')},
        required = {required:Array(String)})
    GROUP BY kind
) AS w ON w.kind = k.kind;

-- The critical path of each measured wait, in parts that add up to it. The path ends with the job that
-- ended last of those that ran; the job before each job on it is the job of the
-- same run that ended last at or before that job's queued time. The parts: "later run", from the head's
-- first run's creation to the creation of the run on the path, where that run was made later; "run queue",
-- from that run's creation to its first job's queued time on the path; for each job on the path its
-- "runner wait", then each "step" (its start to its end) and "outside steps" (the rest of the job's time),
-- or "job" where the job's steps were not collected; and "between jobs", from one job's end to the next
-- job's queued time. A part is the difference of GitHub's own times as they stand, so the parts add up to
-- the wait; where GitHub's times put a part's end before its start (a skipped job completed a second
-- before it was queued), the part is negative and inconsistent is 1, which the part ranks count. No source
-- in the store gives a build-cluster Job's parts (ci-route's records), so a step that submits one is one
-- part.
CREATE OR REPLACE VIEW events.repository_ci_wait_parts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, head_sha, pull_request, wait_seconds, part_index, item.1 AS part, item.2 AS path, item.3 AS job,
    item.4 AS step, item.5 AS seconds, toUInt8(item.5 < 0) AS inconsistent
FROM (
    SELECT repository, kind, head_sha, pull_request, wait_seconds, first_run_at,
        arrayReverseSort(x -> (x.7, x.2), jobs) AS by_end,
        arrayFirst(x -> x.8 = 1, by_end) AS last,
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
    WHERE state = 'measured'
)
ARRAY JOIN parts AS item, arrayEnumerate(parts) AS part_index;

-- The parts of the critical paths ranked, for pull-request heads and for merge groups apart: by
-- their mean minutes over the heads whose wait is at or above the 90th percentile of the kind's
-- measured waits, a head without the part counting 0. heads is how many such heads there are, and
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
            WHERE state = 'measured'
            GROUP BY kind
        )
    ) AS t ON t.kind = p.kind
    WHERE p.wait_seconds >= t.p90
    GROUP BY p.repository, p.kind, p.part, p.path, p.job, p.step
);

-- Each job that ran in a pull request's merge group after a job of the same workflow file and name
-- ran on that pull request, with over_ten where that job's 90th percentile on pull requests in the
-- window is over 10 minutes, which INFRA-4858's R5 forbids. That percentile is over every
-- pull-request run of the job, a fork's run that names no pull request among them; only the match of
-- a merge group's job to its pull request's needs the number. events.repository_ci_rework and
-- events.repository_ci_r5_counts read it. A job whose run has no row has no kind or pull request, and is
-- not one of them.
CREATE OR REPLACE VIEW events.repository_ci_double_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH jobs AS (
    SELECT * REPLACE (assumeNotNull(workflow) AS workflow, assumeNotNull(path) AS path, assumeNotNull(pull_request) AS pull_request)
    FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE ran = 1 AND kind IN ('pull_request', 'merge_group')
)
SELECT g.run_id AS run_id, g.run_attempt AS run_attempt, g.job_id AS job_id, g.workflow AS workflow, g.path AS path, g.name AS name,
    g.head_sha AS head_sha, g.pull_request AS pull_request, g.runner_minutes AS runner_minutes, toUInt8(ifNull(t.p90 > 600, false)) AS over_ten,
    g.timed_out AS timed_out, g.timeout_reading AS timeout_reading, g.conclusion AS conclusion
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

-- The work done again, one row for each item with its runner-minutes, its jobs and GitHub's conclusion of
-- it: each re-run attempt (an attempt after the first at the same head), each run attempt that ended
-- cancelled, a run with no job included (its jobs 0), each job that ran in a pull request's merge group
-- after a job of the same workflow file and name ran on that pull request (over_ten where that job's 90th
-- percentile on pull requests in the window is over 10 minutes, which INFRA-4858's R5 forbids), each job
-- that ran and ended cancelled, and each job that GitHub ended timed_out. timed_out and timeout_reading are
-- a job's, as events.repository_ci_jobs gives them; for a run's item they are 0 and empty.
--
-- A job that GitHub ended timed_out is a timed-out job and never a cancelled one, and a cancelled run's
-- minutes leave its minutes out, so no cancellation's row holds them. A re-run's and a double run's
-- minutes are whole, so items of different kinds can hold the same job's minutes.
--
-- A job whose run has no row is in the last two with its run's columns null. Its run is no item: a job is
-- no evidence of how its run started or ended.
CREATE OR REPLACE VIEW events.repository_ci_rework
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    jobs AS (
        SELECT * FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    ),
    attempts AS (
        SELECT r.run_id AS run_id, r.run_attempt AS run_attempt, r.workflow AS workflow, r.path AS path, r.head_sha AS head_sha,
            r.pull_request AS pull_request, r.status AS status, r.conclusion AS conclusion,
            toUInt64(ifNull(j.jobs, 0)) AS jobs, toUInt64(ifNull(j.minutes, 0)) AS minutes, toUInt64(ifNull(j.cancelled_minutes, 0)) AS cancelled_minutes
        FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}) AS r
        LEFT JOIN (
            SELECT run_id, run_attempt, count() AS jobs, sum(runner_minutes) AS minutes, sumIf(runner_minutes, conclusion != 'timed_out') AS cancelled_minutes
            FROM jobs GROUP BY run_id, run_attempt
        ) AS j
            ON j.run_id = r.run_id AND j.run_attempt = r.run_attempt
    )
SELECT lower({repository:String}) AS repository, item, run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request,
    jobs, runner_minutes, timed_out, over_ten, timeout_reading, conclusion
FROM (
    SELECT 're-run' AS item, run_id, run_attempt, toUInt64(0) AS job_id, workflow, path, '' AS name, head_sha, pull_request, jobs,
        minutes AS runner_minutes, toUInt8(0) AS timed_out, toUInt8(0) AS over_ten, '' AS timeout_reading, conclusion
    FROM attempts
    WHERE run_attempt > 1
    UNION ALL
    SELECT 'cancelled run', run_id, run_attempt, toUInt64(0), workflow, path, '', head_sha, pull_request, jobs, cancelled_minutes,
        toUInt8(0), toUInt8(0), '', conclusion
    FROM attempts
    WHERE status = 'completed' AND conclusion = 'cancelled'
    UNION ALL
    SELECT 'double run', run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request, toUInt64(1), runner_minutes,
        timed_out, over_ten, timeout_reading, conclusion
    FROM events.repository_ci_double_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    UNION ALL
    SELECT if(conclusion = 'cancelled', 'cancelled job', 'timed-out job'), run_id, run_attempt, job_id, workflow, path, name, head_sha, pull_request,
        toUInt64(1), runner_minutes, timed_out, toUInt8(0), timeout_reading, conclusion
    FROM jobs
    WHERE (ran = 1 AND conclusion = 'cancelled') OR conclusion = 'timed_out'
);

-- The work done again by item: how many, their runner-minutes, the runs among them with no job, the double
-- runs that R5 forbids, and its jobs by timeout_reading, each reading a count of its own: a job not read
-- is in neither timed_out nor not_timed_out nor timeout_missing.
CREATE OR REPLACE VIEW events.repository_ci_rework_summary
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, item, count() AS items, sum(runner_minutes) AS runner_minutes,
    countIf(item IN ('re-run', 'cancelled run') AND jobs = 0) AS jobless, countIf(timeout_reading = 'timed out') AS timed_out, sum(over_ten) AS over_ten,
    countIf(timeout_reading = 'not timed out') AS not_timed_out, countIf(timeout_reading = 'missing') AS timeout_missing,
    countIf(timeout_reading = 'not read') AS timeout_not_read
FROM events.repository_ci_rework(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
GROUP BY item;

-- INFRA-4858's R7 ceilings that the store's records give: for each workflow file and job name of
-- the jobs R3 holds (runs on a pull request, a merge group or a push), the longest time among its
-- runs that reached their end (ran, and ended neither cancelled nor timed_out), the run and job that set it, and the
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
    SELECT assumeNotNull(path) AS path, name, count() AS jobs, max(assumeNotNull(job_seconds)) AS longest_seconds,
        argMax((run_id, run_attempt, job_id), assumeNotNull(job_seconds)) AS longest
    FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
    WHERE ran = 1 AND conclusion NOT IN ('cancelled', 'timed_out') AND kind IN ('pull_request', 'merge_group', 'push')
    GROUP BY path, name
);

-- Completeness that the store's records give, for each hour that holds a run attempt, a job no held
-- run attempt names, or a marker: the run attempts held, those GitHub's delivery says completed,
-- those of them with no job held, those whose every held job completed, and that share of the
-- completed runs that hold a job; the jobs held that no held run attempt names; the CI lane's markers,
-- the deliveries too large to store whole, received in the hour; and the jobs withheld. A completed run
-- whose held job never completed lost that job's last delivery. What GitHub's delivery log lists is not
-- compared: the redelivery sweep publishes no listing, so no figure says which deliveries GitHub sent
-- that the store does not hold.
--
-- A withheld job is one whose own delivery names no repository. Only its run could say whose it is, so no
-- view of a repository shows it. withheld_jobs counts it, with nothing else of it: in the hour of its run
-- attempt where this repository holds that run, and in its own queued hour, for every repository, where no
-- repository holds it or only a private one does: that a private repository holds a run changes no count
-- of another. The hour's coverage is incomplete where orphan_jobs or withheld_jobs is above 0.
CREATE OR REPLACE VIEW events.repository_ci_completeness
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, hour, sum(run) AS runs, sum(completed) AS completed_runs,
    sum(jobless) AS jobless_runs, sum(all_jobs_ended) AS runs_all_jobs_ended,
    if(completed_runs - jobless_runs = 0, NULL, toNullable(runs_all_jobs_ended / (completed_runs - jobless_runs))) AS share_all_jobs_ended,
    sum(orphan) AS orphan_jobs, sum(marker) AS markers, sum(withheld) AS withheld_jobs
FROM (
    SELECT toDateTime(toStartOfHour(r.attempt_at), 'UTC') AS hour, toUInt64(1) AS run, toUInt64(r.status = 'completed') AS completed,
        toUInt64(r.status = 'completed' AND ifNull(j.jobs, 0) = 0) AS jobless,
        toUInt64(r.status = 'completed' AND ifNull(j.jobs, 0) > 0 AND j.open_jobs = 0) AS all_jobs_ended,
        toUInt64(0) AS orphan, toUInt64(0) AS marker, toUInt64(0) AS withheld
    FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}) AS r
    LEFT JOIN (
        SELECT run_id, run_attempt, count() AS jobs, countIf(status != 'completed') AS open_jobs
        FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
        GROUP BY run_id, run_attempt
    ) AS j ON j.run_id = r.run_id AND j.run_attempt = r.run_attempt
    UNION ALL
    SELECT toDateTime(toStartOfHour(assumeNotNull(created_at)), 'UTC'), 0, 0, 0, 0, 1, 0, 0
    FROM events.ci_jobs FINAL
    WHERE repository = lower({repository:String}) AND repository != '' AND created_at >= {since:DateTime64(3, 'UTC')} AND created_at < {until:DateTime64(3, 'UTC')}
        AND (run_id, run_attempt) NOT IN (SELECT run_id, run_attempt FROM events.ci_runs WHERE repository = lower({repository:String}))
    UNION ALL
    SELECT toDateTime(toStartOfHour(assumeNotNull(if(h.held = 1, h.attempt_at, j.created_at))), 'UTC'), 0, 0, 0, 0, 0, 0, 1
    FROM (SELECT run_id, run_attempt, created_at FROM events.ci_jobs FINAL WHERE repository = '') AS j
    LEFT JOIN (
        SELECT run_id, run_attempt, if(run_attempt > 1, ifNull(run_started_at, created_at), created_at) AS attempt_at, toUInt8(1) AS held
        FROM events.ci_runs FINAL
        WHERE repository = lower({repository:String}) AND run_id IN (SELECT run_id FROM events.ci_jobs WHERE repository = '')
    ) AS h ON h.run_id = j.run_id AND h.run_attempt = j.run_attempt
    WHERE {repository:String} != '' AND if(h.held = 1, h.attempt_at, j.created_at) >= {since:DateTime64(3, 'UTC')}
        AND if(h.held = 1, h.attempt_at, j.created_at) < {until:DateTime64(3, 'UTC')}
        AND (h.held = 1 OR (j.run_id, j.run_attempt) NOT IN (
            SELECT run_id, run_attempt FROM events.ci_runs
            WHERE repository != '' AND repository NOT IN (SELECT repository FROM events.private_repositories)
                AND run_id IN (SELECT run_id FROM events.ci_jobs WHERE repository = '')
        ))
    UNION ALL
    SELECT toDateTime(toStartOfHour(received_at), 'UTC'), 0, 0, 0, 0, 0, 1, 0
    FROM events.ci_markers FINAL
    WHERE repository = lower({repository:String}) AND received_at >= {since:DateTime64(3, 'UTC')} AND received_at < {until:DateTime64(3, 'UTC')}
)
GROUP BY hour;

-- The public views of jobs and of their steps keep no job that names no repository, as
-- events.github_deliveries_public keeps no such delivery. events.bus_freshness counts the rows of
-- events.ci_jobs_public, so it counts none of those jobs.

CREATE OR REPLACE VIEW events.ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_jobs
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository != ''
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

-- events.ci_job_steps is a view over events.ci_jobs, so its public view reads that table, in the form
-- that 20261229030000_public_views_derived gives a view that reads one table. The column list must match
-- events.ci_job_steps'. steps_read is no part of the table's key, so it stays in WHERE, which reads the
-- newest action of a job that FINAL keeps.
CREATE OR REPLACE VIEW events.ci_job_steps_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH rowNumberInAllBlocks() AS apart
SELECT repository, run_id, run_attempt, job_id, name AS job, workflow_name, head_sha,
    step.number AS number, step.name AS step, step.status AS status, step.conclusion AS conclusion,
    step.started_at AS started_at, step.completed_at AS completed_at,
    if(step.started_at IS NOT NULL AND step.completed_at IS NOT NULL AND step.completed_at >= step.started_at,
        dateDiff('millisecond', step.started_at, step.completed_at) / 1000, NULL) AS seconds
FROM events.ci_jobs FINAL
ARRAY JOIN steps AS step
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository != ''
    AND repository NOT IN (SELECT repository FROM events.private_repositories)
WHERE steps_read = 1;

-- A view's column list is fixed when it is made, so the public views of the views above whose columns
-- changed are made again, with the rule and form of 20261229030000_public_views_derived.

CREATE OR REPLACE VIEW events.repository_ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_waits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_waits(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_wait_summary_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_wait_summary(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_rework_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_rework(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_rework_summary_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_rework_summary(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_completeness_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_completeness(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;
