-- 20261217231404_sha256_spec_check_results.up.sql
-- spec_check_results' commit check takes a SHA-256 repository's 64-digit commit beside a SHA-1
-- one's 40, as 20261217231403_sha256_commits says, in the same catalogue-only form: dropped without
-- `cascade`, added back `not valid`, reading no row. It narrows nothing.
alter table spec_check_results
  -- Added back wider in this statement, as 20261217231403 says.
  -- squawk-ignore ban-drop-constraint
  drop constraint spec_check_results_commit_sha_check,
  add constraint spec_check_results_commit_sha_check
    check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
