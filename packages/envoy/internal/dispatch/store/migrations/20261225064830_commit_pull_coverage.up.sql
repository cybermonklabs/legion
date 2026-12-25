-- 20261225064830_commit_pull_coverage.up.sql
--
-- The third of the seven migrations that store the facts the results reads rest on
-- (20261225064828 says which): which commits' pull requests Dispatch has learned. It adds:
--
--   commit_pull_coverage one row per commit of a repository: a read of GitHub's pull requests of
--                        the commit, or a commit that a stored pull request head names, with the
--                        time of the read (read_at) and which of the two it was (source); or a
--                        read a writer could not make (read_at null, unread_reason), with the
--                        read's failure where it failed (read_failed), none where the fact was
--                        past the writer's bound of reads (read_bound), the id of the writer's read
--                        (failed_by) and its time (failed_at).
--   commit_pull_coverage_unread
--                        the unread rows by time, which the delivery reconcile reads oldest first.
--
-- The table is new and starts empty, so the statements take no lock on an existing relation. No
-- earlier build reads or writes it: an image rollback leaves it in place, unread. The .down.sql
-- drops it.
create table commit_pull_coverage (
    repo text not null check (repo = lower(repo)),
    sha text not null,
    read_at timestamptz,
    source text check (source in ('read', 'stored_head')),
    unread_reason text check (unread_reason in ('read_failed', 'read_bound')),
    failure text,
    failed_by text,
    failed_at timestamptz,
    primary key (repo, sha),
    check ((read_at is null) = (unread_reason is not null))
);

create index commit_pull_coverage_unread on commit_pull_coverage (failed_at) where unread_reason is not null;
