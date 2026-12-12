-- pgmigrate:non-transactional
-- The timeline reads the stored job conclusions in cievidence.ClassFail: failure and timed_out.
-- Keep this predicate aligned with delivery.runJobsFailedForRunsQuery's class-derived literal set
-- so a generic plan can prove the partial index and read only a run's failing jobs.
-- Build concurrently so ordinary reads and writes continue. Migration 20261211125128 drops
-- delivery_run_jobs_failed in the same release: the earlier read's conclusion = 'failure' implies
-- this wider predicate, so it can use this index without changing its failure-only answers.
create index concurrently if not exists delivery_run_jobs_failing on delivery_run_jobs (repo, run_id)
    where conclusion in ('failure', 'timed_out');
