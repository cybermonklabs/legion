-- pgmigrate:non-transactional
-- replaces: 20261211125128_drop_delivery_run_jobs_failed.up.sql sha256:edcd37de50ef8ae114065f2c858f9f0ede84bcec62fc3bbbc2e5858f2443a99e
-- replaces: 20261211125128_drop_delivery_run_jobs_failed.up.sql sha256:a4becaed8987aa66445c57f38f4b6fab6dd313e100febce047634ae27fc6d97c
-- delivery_run_jobs_failing (20261211100639) holds both failure and timed_out jobs. The earlier
-- release's literal conclusion = 'failure' implies that wider predicate, so its unchanged read
-- can use the replacement in this release and still answer only failure jobs.
drop index concurrently if exists delivery_run_jobs_failed;
