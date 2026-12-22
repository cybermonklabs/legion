SELECT repository, run_id, run_attempt, job_id, action, status, conclusion, created_at, started_at, completed_at, delivery_id
FROM events.ci_jobs FINAL
WHERE repository = 'acme/gadgets'
ORDER BY job_id
