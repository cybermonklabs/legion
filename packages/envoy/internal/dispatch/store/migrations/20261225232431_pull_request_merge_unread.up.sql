-- 20261225232431_pull_request_merge_unread.up.sql
--
-- The home of a merged pull request's merge state that a writer of the facts the results reads
-- rest on could not read (20261225064828 names the other homes). It adds:
--
--   pull_request_merge_unread
--                        one row per pull request whose merge state a writer could not read: the
--                        read's failure where it failed (read_failed), none where the fact was
--                        past the writer's bound of reads (read_bound), the id of the writer's
--                        read (failed_by) and its time (failed_at). The delivery reconcile reads
--                        these rows again under the results_repair share, and deletes the row
--                        once the read answers.
--   pull_request_merge_unread_failed_at
--                        the rows by time, which the delivery reconcile reads oldest first.
--
-- The merge state lives in a table of its own because pull_request_heads holds no reason for a
-- read a writer could not make, and the reconcile's stale heads pass, which reads a row no read
-- has stamped, draws on no share. The table is new and starts empty, so the statements take no
-- lock on an existing relation. No earlier build reads or writes it: an image rollback leaves it
-- in place, unread. The .down.sql drops it.
create table pull_request_merge_unread (
    repo text not null check (repo = lower(repo)),
    -- number is a pull request's number, which int holds.
    -- squawk-ignore prefer-bigint-over-int
    number int not null,
    unread_reason text not null check (unread_reason in ('read_failed', 'read_bound')),
    failure text,
    failed_by text not null,
    failed_at timestamptz not null,
    primary key (repo, number),
    check ((unread_reason = 'read_failed') = (failure is not null))
);

create index pull_request_merge_unread_failed_at on pull_request_merge_unread (failed_at);
