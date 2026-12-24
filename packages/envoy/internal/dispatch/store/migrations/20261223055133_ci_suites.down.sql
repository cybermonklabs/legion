-- Run by hand: drops the CI record of check suites, workflow runs and workflow jobs, with every row
-- they hold, and the listing's placement of check runs. Only a build at or after this migration reads
-- or writes them, so roll the image back first; the backfill (envoy-dispatch ci-backfill) reads the
-- open heads again.
drop table ci_workflow_runs;
drop table ci_check_suites;
drop table ci_workflow_jobs;
alter table ci_check_runs drop column listed_attempt;
