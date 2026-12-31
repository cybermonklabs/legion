-- pgmigrate:non-transactional
-- replaces: 20261211100639_delivery_run_jobs_failing.up.sql sha256:829f2128974d423760edfe0fce014809090b45963b217f2a7f0b82a899cd1a01
-- replaces: 20261211100639_delivery_run_jobs_failing.up.sql sha256:7cf3fe1d582565b8bff474aadbf19c3d123a4937dcd34b0b81b9ef3b89193cf4
-- The timeline reads the stored job conclusions in cievidence.ClassFail: failure and timed_out.
-- Keep this predicate aligned with delivery.runJobsFailedForRunsQuery's class-derived literal set
-- so a generic plan can prove the partial index and read only a run's failing jobs.
create index concurrently if not exists delivery_run_jobs_failing on delivery_run_jobs (repo, run_id)
    where conclusion in ('failure', 'timed_out');
