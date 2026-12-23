-- The numbers Dispatch shows: its board's, read for each issue of the board (each issue's segments
-- and stage visits, from its stored timeline), and its Delivery and Pipeline pages', read for one
-- project and a window (the project's workflow runs, their jobs, and the lead times of the pull
-- requests credited to its issues). Dispatch computes no flow number of its own: each number it
-- shows is a column of one of these views, or of the timeline's window views (events.stage_stats,
-- events.issue_type_summaries). REFERENCE.md says what each view answers and what each column holds.
--
-- Each view reads one project, by the sort key of the table under it. The two per-issue views are
-- plain views over the stored timelines (events.issue_timeline_rows, keyed by project and issue):
-- a reader names the project and its issues in its WHERE (`WHERE project = 'ACME' AND issue_key IN
-- ('ACME-1', 'ACME-2')`), and ClickHouse moves that filter into the stored rows' read. The three
-- project views take the project and the window as parameters: the CI views read
-- events.ci_runs and events.ci_jobs by repository, the first column of their sort keys, for the
-- repositories the project's newest snapshot row of events.project_visibility lists (the
-- repositories Dispatch counts as the project's own, as events.private_repositories reads them);
-- the lead times read the project's credited pull requests (events.issue_pull_requests, whose
-- credits are read by project, the first column of events.pull_request_credit_events' key).
--
-- A CI table holds a row for each action GitHub sends of a run attempt or a job, which a merge
-- folds into the newest: the views keep the row of the greatest action_rank of each run attempt or
-- job (ORDER BY action_rank DESC LIMIT 1 BY its key), as REFERENCE.md's CI queries read them, and
-- count only those whose newest action is `completed`. A conclusion counts as success (`success`),
-- failure (`failure`, `timed_out`, `startup_failure`) or cancelled (`cancelled`); any other counts in
-- the totals alone. The percentiles are linear between the two nearest values
-- (quantileExactInclusive), as the timeline's window views take them, and NULL where no value is.
--
-- Each view runs as its definer and reads every project's rows: legion_dispatch_reader reads it, and
-- Dispatch filters each of its reads by the viewer's projects. Its twin <view>_public keeps only the
-- rows of projects marked public (events.public_projects), and legion_reader reads that twin alone.
-- The CI twins also keep a repository only when no project not marked public names it
-- (events.private_repositories), and only once Dispatch's first snapshot row exists, as the CI
-- lane's own views do; the lead times' twin reads events.issue_pull_requests_public, which keeps out
-- a pull request of such a repository.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW and GRANT.

-- Each issue's segments, by kind (stage or wait) and segment, from its stored timeline
-- (events.issue_timeline): how many, their minutes (an open one to now at the read), whether one
-- runs now, and when the refresh computed them.
CREATE OR REPLACE VIEW events.issue_segment_figures
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, issue_type, kind, segment,
    count() AS segments,
    sum(minutes) AS minutes,
    max(open) AS open,
    max(computed_at) AS computed_at
FROM events.issue_timeline
GROUP BY project, issue_key, issue_type, kind, segment;

-- Each issue's visits of each stage, from its stored row (events.issue_timeline_rows): how many, how
-- many are open, the minutes of the ended ones (an open visit, or one whose start is missing, has
-- none), the visits a return sent back, the repeat visits (a stage's second visit and later) and
-- their ended minutes, and the start of the earliest open one.
CREATE OR REPLACE VIEW events.issue_stage_figures
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, v.issue_type AS issue_type, v.stage AS stage,
    count() AS visits,
    countIf(v.open = 1) AS open_visits,
    sum(ifNull(v.minutes, 0)) AS minutes,
    countIf(v.return_row != '') AS send_backs,
    countIf(v.visit > 1) AS repeat_visits,
    sumIf(ifNull(v.minutes, 0), v.visit > 1) AS repeat_minutes,
    minIf(v.started_at, v.open = 1) AS open_since,
    max(r.computed_at) AS computed_at
FROM events.issue_timeline_rows AS r FINAL
ARRAY JOIN r.visits AS v
GROUP BY project, issue_key, issue_type, stage;

-- The workflow runs of one project's repositories that started in a window, each run attempt's
-- newest row, counted when it completed: for each repository, workflow and event that started it,
-- one row for each UTC day of the runs' starts (period `day`) and one for the whole window (period
-- `window`, period_start the window's first day). success_rate is success over success and failure;
-- the minutes run from the attempt's start to its end (updated_at once it completes), of the runs
-- that succeeded or failed.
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
        ORDER BY action_rank DESC
        LIMIT 1 BY repository, run_id, run_attempt
    )
    WHERE action = 'completed'
)
ARRAY JOIN ['day', 'window'] AS period
GROUP BY repository, workflow, event, period, period_start;

-- The jobs of one project's repositories that completed in a window, each job's newest row: for
-- each repository, workflow and job name, how many completed and with which conclusion, the minutes
-- from a runner's start to the completion of those that succeeded or failed, and the newest failure
-- with its run.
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
        ORDER BY action_rank DESC
        LIMIT 1 BY repository, run_id, run_attempt, job_id
    )
    WHERE action = 'completed'
)
GROUP BY repository, workflow, job;

-- The pull requests credited to one project's issues that merged in a window, with their opening
-- and merge as events.issue_pull_requests dates them (each delivery once, at its earliest copy; the
-- first opening and the first merge): one row for each UTC day of the merges (period `day`) and one
-- for the whole window (period `window`, period_start the window's first day). merged counts them;
-- the minutes run from the opening to the merge, of those whose opening the store holds.
CREATE OR REPLACE VIEW events.project_lead_times
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until
SELECT project, period, if(period = 'day', toDate(merge), toDate(since)) AS period_start,
    count() AS merged,
    if(count(lead_minutes) = 0, NULL, quantileExactInclusive(0.5)(lead_minutes)) AS p50_minutes,
    if(count(lead_minutes) = 0, NULL, quantileExactInclusive(0.9)(lead_minutes)) AS p90_minutes,
    max(lead_minutes) AS max_minutes
FROM (
    SELECT project, assumeNotNull(merged_at) AS merge, dateDiff('millisecond', opened_at, merge) / 60000 AS lead_minutes
    FROM events.issue_pull_requests
    WHERE project = {project:String} AND merged_at >= since AND merged_at < until
)
ARRAY JOIN ['day', 'window'] AS period
GROUP BY project, period, period_start;

-- The views legion_reader reads: each view above, keeping the rows of projects marked public
-- (events.public_projects). A repository can be a private project's even where a public project
-- names it too, so the CI twins keep out a repository a project not marked public names
-- (events.private_repositories), and every repository until Dispatch's first snapshot of the
-- projects' visibility, as events.ci_runs_public does; the lead times' twin reads the public
-- view of the credited pull requests, which keeps out such a repository's pull requests, and is
-- otherwise events.project_lead_times, so a change of one changes the other.
CREATE OR REPLACE VIEW events.issue_segment_figures_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_segment_figures
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_stage_figures_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_stage_figures
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.project_ci_runs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.project_ci_runs(project = {project:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.project_ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.project_ci_jobs(project = {project:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.project_lead_times_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until
SELECT project, period, if(period = 'day', toDate(merge), toDate(since)) AS period_start,
    count() AS merged,
    if(count(lead_minutes) = 0, NULL, quantileExactInclusive(0.5)(lead_minutes)) AS p50_minutes,
    if(count(lead_minutes) = 0, NULL, quantileExactInclusive(0.9)(lead_minutes)) AS p90_minutes,
    max(lead_minutes) AS max_minutes
FROM (
    SELECT project, assumeNotNull(merged_at) AS merge, dateDiff('millisecond', opened_at, merge) / 60000 AS lead_minutes
    FROM events.issue_pull_requests_public
    WHERE project = {project:String} AND merged_at >= since AND merged_at < until
)
ARRAY JOIN ['day', 'window'] AS period
GROUP BY project, period, period_start;

-- legion_dispatch_reader reads every view of this file, legion_reader the public views alone
-- (20261217065554_events_store says why each statement runs ON CLUSTER events).
GRANT ON CLUSTER events SELECT ON events.issue_segment_figures, SELECT ON events.issue_stage_figures,
    SELECT ON events.project_ci_runs, SELECT ON events.project_ci_jobs, SELECT ON events.project_lead_times
    TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.issue_segment_figures_public, SELECT ON events.issue_stage_figures_public,
    SELECT ON events.project_ci_runs_public, SELECT ON events.project_ci_jobs_public, SELECT ON events.project_lead_times_public
    TO legion_reader, legion_dispatch_reader;
