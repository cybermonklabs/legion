-- 20261217231403_sha256_commits.up.sql
-- GitHub names a repository's objects in SHA-1 or in SHA-256, and a commit of a SHA-256
-- repository is 64 lowercase hex digits where a SHA-1 one's is 40. check_results' commit check took
-- 40 alone, so a result at a commit of a SHA-256 repository was refused. This migration and the
-- five after it each widen one table's commit check to take either length
-- (contracts.CommitIDPattern), one table per migration, so no migration holds one table's lock
-- while it waits for the next's.
--
-- It widens what the schema allows and narrows nothing, which a rolling update requires
-- (packages/envoy/cmd/dispatch/README.md, "Database migrations"): the release before it writes only
-- 40-digit commits, which the check still takes, so the two builds run against it at once. The
-- check is dropped without `cascade` and added back `not valid`: the statement takes ACCESS
-- EXCLUSIVE on the table for its catalogue write and reads no row, under the runner's lock_timeout
-- and retries, and every row written after it is held to the check.
--
-- Rolling back past it is an image rollback alone while no row holds a 64-digit commit; once one
-- does, an earlier build reads it as it reads any text, and the check has to stay as this
-- migration leaves it: putting the narrower one back refuses that row.
alter table check_results
  -- The statement adds the check back wider, so every value it took is still taken and no
  -- guarantee an existing client assumes goes.
  -- squawk-ignore ban-drop-constraint
  drop constraint check_results_commit_sha_check,
  add constraint check_results_commit_sha_check
    check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
