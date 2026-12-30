-- 20261225064829_branch_tips_and_commit_reads.up.sql
-- replaces: 20261225064829_branch_tips_and_commit_reads.up.sql sha256:5134d4888facc67f69435ab5401fc724c4d3b0aa20bab0442342aa65fc994693
-- replaces: 20261225064829_branch_tips_and_commit_reads.up.sql sha256:bce024cf2e924e15e8bf16f0e2962b0731dd9f6a1cfb08883736c595bec61972
--
-- Stores the tip of each branch and whether a branch's history holds a commit. It adds:
--
--   branch_tips          the newest tip a push, a merge group or a read of GitHub named for a
--                        branch (tip), with the time it was observed (observed_at), which only
--                        moves forward.
--   branch_commit_reads  whether a branch's history holds a commit: a yes (on_branch true), which
--                        holds for good; a no (on_branch false), which holds only at the tip it
--                        was compared at (compared_tip); or a read a writer could not make
--                        (on_branch null, unread_reason), with the read's failure where it failed
--                        (read_failed), none where the fact was past the writer's bound of reads
--                        (read_bound), the id of the writer's read (failed_by) and the tip it
--                        was to be read at where one was known.
--
-- The answers live in a table of their own, not in new columns of branch_commits: the release
-- before this one keeps writing branch_commits during the roll with an upsert that sets only
-- on_branch and checked_at, so it would replace an answer and leave this build's tip or unread
-- reason on it. No earlier build reads or writes either table, so an answer and its evidence stay
-- together whatever that release writes. A yes in branch_commit_reads stands. A branch_commits
-- yes supplies the answer when branch_commit_reads has no row or its read_at is no later than
-- the yes's checked_at. A branch_commits no carries no tip and is ignored.
--
-- Both tables are new and start empty, so the statements take no lock on an existing relation.
-- An image rollback leaves them in place, unread. The .down.sql drops them.
create table branch_tips (
    repo text not null check (repo = lower(repo)),
    branch text not null,
    tip text not null,
    observed_at timestamptz not null,
    primary key (repo, branch)
);

create table branch_commit_reads (
    repo text not null check (repo = lower(repo)),
    branch text not null,
    sha text not null,
    on_branch boolean,
    compared_tip text,
    unread_reason text check (unread_reason in ('read_failed', 'read_bound')),
    failure text,
    failed_by text,
    read_at timestamptz not null,
    primary key (repo, branch, sha),
    check ((on_branch is null) = (unread_reason is not null)),
    check (on_branch is distinct from false or compared_tip is not null),
    check ((unread_reason = 'read_failed') = (failure is not null))
);

create index branch_commit_reads_unread on branch_commit_reads (read_at) where unread_reason is not null;
