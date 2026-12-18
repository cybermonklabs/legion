-- 20261217231403_sha256_commits.up.sql
-- INFRA-3570: GitHub names a repository's objects in SHA-1 or in SHA-256, and a commit of a
-- SHA-256 repository is 64 lowercase hex digits where a SHA-1 one's is 40. The six checks below
-- took 40 alone, so a result, a CI-results run's read, a check state or a deploy at a commit of a
-- SHA-256 repository was refused. Each is widened to take either length (api.resultCommitSHA).
--
-- The statements widen what the schema allows and narrow nothing, which a rolling update requires
-- (packages/envoy/cmd/dispatch/README.md, "Database migrations"): the release before this one
-- writes only 40-digit commits, which these checks still take, so the two builds run against them
-- at once. Each check is dropped without `cascade` and added back `not valid`, which records it
-- for every row written from now on without reading a stored one: no stored row can fail a check
-- wider than the one it was written under.
--
-- They are the census's catalog-only forms (pgmigrate's catalogOnlyAlterTable: drop constraint
-- without cascade, add check not valid), so they are exempt from the table size limit at any
-- size, and each takes ACCESS EXCLUSIVE on its table for its catalogue write alone, under the
-- runner's lock_timeout. No row is refused or rewritten.
--
-- Rolling back past this migration is an image rollback alone while no row holds a 64-digit
-- commit; once one does, an earlier build reads it as it reads any text, and the checks have to
-- stay as this migration leaves them: putting the narrower ones back refuses those rows.
alter table check_results
  drop constraint check_results_commit_sha_check,
  add constraint check_results_commit_sha_check
    check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
alter table spec_check_results
  drop constraint spec_check_results_commit_sha_check,
  add constraint spec_check_results_commit_sha_check
    check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
alter table deploys
  drop constraint deploys_commit_sha_check,
  add constraint deploys_commit_sha_check
    check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
alter table spec_check_run_reads
  drop constraint spec_check_run_reads_head_sha_check,
  add constraint spec_check_run_reads_head_sha_check
    check (head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
alter table check_states
  drop constraint check_states_head_sha_check,
  add constraint check_states_head_sha_check
    check (head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
alter table check_state_sets
  drop constraint check_state_sets_head_sha_check,
  add constraint check_state_sets_head_sha_check
    check (head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
