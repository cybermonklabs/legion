-- 20261217231406_sha256_spec_check_run_reads.up.sql
-- spec_check_run_reads' head check takes a SHA-256 repository's 64-digit commit beside a SHA-1
-- one's 40, as 20261217231403_sha256_commits says, in the same catalogue-only form: dropped without
-- `cascade`, added back `not valid`, reading no row. It narrows nothing.
alter table spec_check_run_reads
  -- Added back wider in this statement, as 20261217231403 says.
  -- squawk-ignore ban-drop-constraint
  drop constraint spec_check_run_reads_head_sha_check,
  add constraint spec_check_run_reads_head_sha_check
    check (head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
