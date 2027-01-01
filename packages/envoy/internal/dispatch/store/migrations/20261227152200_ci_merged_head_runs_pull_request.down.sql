-- pgmigrate:non-transactional
-- Without this index the propagation reads every stored check run for each changed pull request.
drop index concurrently if exists public.ci_merged_head_runs_pull_request;
