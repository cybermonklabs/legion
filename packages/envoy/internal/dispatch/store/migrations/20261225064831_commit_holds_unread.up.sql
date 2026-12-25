-- 20261225064831_commit_holds_unread.up.sql
--
-- The fourth of the seven migrations that store the facts the results reads rest on
-- (20261225064828 says which): the merge-hold pairs a writer could not read. It adds:
--
--   commit_holds_unread  one row per pair of a commit and a merge commit whose read a writer could
--                        not make: the read's failure where it failed (read_failed), none where
--                        the pair was past the writer's bound of reads (read_bound), the id of the
--                        writer's read (failed_by) and its time (failed_at). A read that answers
--                        stores the answer in commit_holds and deletes the pair's row here in one
--                        transaction.
--   commit_holds_unread_failed_at
--                        the rows by time, which the delivery reconcile reads oldest first.
--
-- The pairs live in a table of their own because commit_holds.holds is not null and the release
-- before this one trusts every commit_holds row as an answer. The table is new and starts empty,
-- so the statements take no lock on an existing relation. No earlier build reads or writes it: an
-- image rollback leaves it in place, unread. The .down.sql drops it.
create table commit_holds_unread (
    repo text not null check (repo = lower(repo)),
    commit_sha text not null,
    merge_sha text not null,
    unread_reason text not null check (unread_reason in ('read_failed', 'read_bound')),
    failure text,
    failed_by text not null,
    failed_at timestamptz not null,
    primary key (repo, commit_sha, merge_sha),
    check ((unread_reason = 'read_failed') = (failure is not null))
);

create index commit_holds_unread_failed_at on commit_holds_unread (failed_at);
