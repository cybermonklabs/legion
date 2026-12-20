-- The merge window's file reads record each pull request's read that failed on its own, its
-- one-minute bound among the reasons, at a head and base. A complete pass reads the pull requests
-- whose own read never failed at their head and base first, then the least recently failed, so a
-- list GitHub never answers within a read's bound cannot keep its place ahead of every other pull
-- request's list in every pass. An attempt is not a read: only pull_request_window_files records a
-- list.
create table merge_window_file_attempts (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head_sha text not null,
    base_ref text not null,
    attempted_at timestamptz not null,
    primary key (repo, number)
);

-- A new table, created empty; no existing row is read or rewritten. The release before this one
-- neither reads nor writes it, so it rolls beside this one (internal/dispatch/store/README.md,
-- "Rolling releases"): an old pod that takes the lease reads file lists as it did and records no
-- attempt. Rolling back needs only the image.
