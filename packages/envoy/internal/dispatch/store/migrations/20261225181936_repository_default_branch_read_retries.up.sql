-- Delays repeated GitHub repository reads after a refusal or a failed request.
-- A retry row carries no default-branch answer and cannot make a merge protected.
-- The preceding release can serve alongside this additive table.
create table repository_default_branch_read_retries (
    repo text primary key,
    retry_at timestamptz not null
);
