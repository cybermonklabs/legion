-- replaces: 20261216202029_delivery_runs_jobs_complete_attempt.up.sql sha256:f65913a1c546374a568e37ce8316d1e5a999349a9a67860c24ca59a73bfcadb5
-- replaces: 20261216202029_delivery_runs_jobs_complete_attempt.up.sql sha256:4a31d2773c78fba9ede7cedf116fef506e8e41c688660eba5c0335b6025487ee
-- GitHub's run_attempt is a small API counter, stored as delivery_runs.run_attempt is (integer).
-- squawk-ignore prefer-bigint-over-int
alter table delivery_runs add column jobs_complete_attempt integer;
