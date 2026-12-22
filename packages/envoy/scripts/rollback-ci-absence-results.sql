-- Run before starting a Dispatch build that does not know about ci_absent.
BEGIN;
SET LOCAL lock_timeout = '5s';

-- Keep this guard installed until all older Dispatch builds have stopped serving again.
ALTER TABLE check_results DROP CONSTRAINT IF EXISTS check_results_ci_absence_rollback;
ALTER TABLE check_results ADD CONSTRAINT check_results_ci_absence_rollback CHECK (NOT ci_absent) NOT VALID;
LOCK TABLE check_result_retractions IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS dispatch_ci_result_archive (
    id uuid PRIMARY KEY,
    result jsonb NOT NULL,
    retraction jsonb
);
INSERT INTO dispatch_ci_result_archive (id, result, retraction)
SELECT result.id, to_jsonb(result), to_jsonb(retraction)
FROM check_results result
LEFT JOIN check_result_retractions retraction ON retraction.result_id = result.id
WHERE result.ci_absent;

-- The existing foreign key removes the live retractions only after the archive holds them.
WITH removed AS (
    DELETE FROM check_results WHERE ci_absent RETURNING check_issue_key
)
SELECT check_states_owe(check_issue_key)
FROM (SELECT DISTINCT check_issue_key FROM removed) affected;
COMMIT;
