-- The reconcile records each repository's attempt, and the first turn of each pass, before it
-- reads GitHub. Replicas sharing its lease give the first turn to the repository whose last first
-- turn is oldest, so a repository that a slow one before it leaves no time still gets a full turn.
-- An attempt begun near the deadline does not count as that repository's first turn. An attempt
-- is not a complete read: it changes neither read_at, reviews_read nor the evaluator's watched_at.
create table merge_window_reconcile_attempts (
    repo text primary key,
    attempted_at timestamptz not null,
    first_at timestamptz
);

-- A refused mergeability read does not advance the fact's freshness. Keep its last attempt apart
-- so a repeatedly omitted alias cannot consume every batch ahead of another stale head. An attempt
-- belongs to a facts row at one commit, so every head row of the pull request, whatever its
-- repository spelling or base branch, ranks by the same attempt.
create table merge_window_mergeable_attempts (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head_sha text not null,
    attempted_at timestamptz not null,
    primary key (repo, number)
);

-- Two new tables, created empty; no existing row is read or rewritten. The release before this
-- one neither reads nor writes them, so it rolls beside this one (internal/dispatch/store/README.md,
-- "Rolling releases"): an old pod that takes the lease reads in configuration order and records no
-- attempt, which leaves the new pods' rotation where it was. Rolling back needs only the image.
