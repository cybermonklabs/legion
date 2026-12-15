-- 20261205172054_repository_default_branches.up.sql
--
-- The default branch of each repository as the delivery reconcile last read it from GitHub, which
-- the results read reads in place of a read of its own (delivery.ReadStoredDefaultBranch), shared
-- by every process. The results read believes a row for delivery.BranchCommitStaleAfter after
-- read_at, and owes a read of a row older than that (comparison_reads_owed).
--
--   repo      the repository in lower case.
--   branch    the default branch GitHub named, '' where no read named one.
--   readable  whether the App could read the repository at read_at: false where GitHub refused the
--             read (delivery.RepositoryUnreadable, githubapp.ErrNoAppKey), and the branch a read
--             before named stays.
--   read_at   when the reconcile read it.
--
-- A new table the release before this migration neither reads nor writes, so the two roll side by
-- side (cmd/dispatch/README.md, "Database migrations"). Rolling back past this migration is an
-- image rollback alone.
create table repository_default_branches (
    repo text primary key,
    branch text not null,
    readable boolean not null,
    read_at timestamptz not null
);
