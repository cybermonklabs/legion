-- pgmigrate:non-transactional
-- The timeline reads the stored job conclusions in cievidence.ClassFail: failure and timed_out.
-- Keep this predicate aligned with delivery.runJobsFailedForRunsQuery's class-derived literal set
-- so a generic plan can prove the partial index and read only a run's failing jobs.
-- Build concurrently so ordinary reads and writes continue. Keep delivery_run_jobs_failed for
-- the earlier release's narrower read during a rolling release; drop it in a later release only.
create index concurrently if not exists delivery_run_jobs_failing on delivery_run_jobs (repo, run_id)
    where conclusion in ('failure', 'timed_out');
