-- 20261205172055_branch_compare_refusals.up.sql
--
-- The branches of a repository that GitHub last refused a compare read of as unseen (a 403 or a
-- 404, delivery.RepositoryUnreadable, no App key, or GitHub's 422 "No commit found" for the
-- compared pair, githubapp.ErrCompareNotFound), shared by every process. The results read
-- answers a commit of such a branch that branch_commits holds no row of as delivery.BranchUnseen
-- for delivery.BranchCommitStaleAfter after refused_at, and owes a read of an older refusal
-- (comparison_reads_owed). The delivery reconcile writes a row when GitHub refuses its read of a
-- commit on the branch, but for the repository's stored default branch, and deletes it when GitHub
-- answers a read of the branch.
--
--   repo        the repository, under its canonical name in lower case (refs.Renames).
--   branch      the branch, as GitHub names it: a branch name is case-sensitive.
--   refused_at  when GitHub last refused a compare read of the branch.
--
-- The boot's repository-rename pass (store.RewriteRenamedRepositories, its line
-- branch_compare_refusals.repo) names the table: in one transaction it deletes each row under a
-- repository's old name whose branch a row under the new name, or under an old name that sorts
-- first, already holds (collisions), and writes the new name in repo of the rows left (nameWrite);
-- its count of the rows that still name an old name reads the table too.
--
-- A new table the release before this migration neither reads nor writes, so the two roll side by
-- side (cmd/dispatch/README.md, "Database migrations"). Rolling back past this migration is an
-- image rollback alone.
create table branch_compare_refusals (
    repo text not null,
    branch text not null,
    refused_at timestamptz not null,
    primary key (repo, branch)
);
