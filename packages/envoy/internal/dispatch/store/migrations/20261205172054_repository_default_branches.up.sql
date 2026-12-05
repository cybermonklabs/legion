-- 20261205172054_repository_default_branches.up.sql
--
-- The default branch of each repository as the delivery reconcile last read it from GitHub, which
-- the results read reads in place of a read of its own (delivery.ReadStoredDefaultBranch), shared
-- by every process. The results read believes a row for delivery.BranchCommitStaleAfter after
-- read_at, and owes a read of a row older than that (comparison_reads_owed).
--
--   repo      the repository, under its canonical name in lower case (refs.Renames).
--   branch    the default branch GitHub named, '' where no read named one.
--   readable  whether the App could read the repository at read_at: false where GitHub refused the
--             read (delivery.RepositoryUnreadable, githubapp.ErrNoAppKey), and the branch a read
--             before named stays.
--   read_at   when the reconcile read it.
--
-- The boot's repository-rename pass (store.RewriteRenamedRepositories, its line
-- repository_default_branches.repo) names the table: in one transaction it deletes each row under
-- a repository's old name where a row under the new name, or under an old name that sorts first,
-- already holds the repository (collisions), and writes the new name in repo of the rows left
-- (nameWrite); its count of the rows that still name an old name reads the table too.
--
-- A new table the release before this migration neither reads nor writes, so the two roll side by
-- side (cmd/dispatch/README.md, "Database migrations"), and the census answers 0 because the table
-- holds no row at this schema. Rolling back past this migration is an image rollback alone.
create table repository_default_branches (
    repo text primary key,
    branch text not null,
    readable boolean not null,
    read_at timestamptz not null
);
