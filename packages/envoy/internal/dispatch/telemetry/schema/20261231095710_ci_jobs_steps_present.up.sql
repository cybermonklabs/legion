-- Each job records whether its workflow_job delivery held a list of steps (INFRA-3663).
--
-- events.ci_jobs stores a job's steps as the delivery gave them. Since 20261222110830_repository_ci
-- it reads them with JSONExtractArrayRaw, which answers [] both for "steps": [] and for a delivery
-- with no key steps, so no reader could tell a job that GitHub says ran no step from a delivery that
-- did not say. steps_present is 1 where the delivery held the key steps, so that an empty list there
-- is GitHub's word that the job ran no step; 0 where the delivery held no such key; and NULL in each
-- row written before this migration, which tells neither.
--
-- The column is added before the view's query changes, so a delivery stored between the two
-- statements reads NULL, as a row written before does. The view's query is changed in place (MODIFY
-- QUERY), as 20261222110830_repository_ci changed it, so the view stays attached to events.bus and
-- no delivery that arrives during the migration is lost. A view's column list is fixed when it is
-- made, so events.ci_jobs_public is made again, with its rule in PREWHERE as
-- 20261227173000_public_views_prewhere made it, to carry the column; its other columns and its rows
-- do not change.
--
-- Every statement can run again over what it made: ADD COLUMN IF NOT EXISTS, a MODIFY QUERY to the
-- query the view already has and CREATE OR REPLACE VIEW. The view keeps its grants, by name.

ALTER TABLE events.ci_jobs
    ADD COLUMN IF NOT EXISTS steps_present Nullable(UInt8);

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
    toUInt8(1) AS steps_read,
    toNullable(JSONHas(github, 'workflow_job', 'steps')) AS steps_present
FROM events.bus
WHERE stream = 'ENVOY_CI_EVENTS'
    AND endsWith(subject, '.workflow_job')
    AND NOT JSONHas(github, 'body_omitted')
    AND job_id > 0;

CREATE OR REPLACE VIEW events.ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_jobs
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);
