-- 20261225064828_repository_default_branches.up.sql
--
-- The first of seven migrations that store the facts the results reads rest on, so that both
-- results routes answer from the store: this one each repository's default branch. It adds:
--
--   repository_default_branches
--                        one row per repository, keyed by its lowercased name. Exactly one of
--                        three holds: the default branch an event, a result write or a read of
--                        GitHub named (branch); GitHub's refusal to let the App read the
--                        repository (refused_cause); or a read a writer could not make
--                        (unread_reason), with the read's failure where it failed (read_failed)
--                        and none where the fact was past the writer's bound of reads
--                        (read_bound), and the id of the writer's read (failed_by).
--
-- The table is new and starts empty, so the statement takes no lock on an existing relation. No
-- earlier build reads or writes it: an image rollback leaves it in place, unread. The .down.sql
-- drops it.
create table repository_default_branches (
    repo text primary key check (repo = lower(repo)),
    branch text,
    refused_cause text,
    unread_reason text check (unread_reason in ('read_failed', 'read_bound')),
    failure text,
    failed_by text,
    observed_at timestamptz not null,
    source text not null check (source in ('pull_request', 'push', 'repository_read', 'result_write')),
    check (num_nonnulls(branch, refused_cause, unread_reason) = 1),
    check ((unread_reason = 'read_failed') = (failure is not null))
);
