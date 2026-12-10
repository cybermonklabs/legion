-- 20261205172053_comparison_reads_owed.up.sql
--
-- The GitHub reads the results read owes: one row for each answer about GitHub that a results read
-- found no stored row for, or found older than its span, whichever reads and issues missed it. The
-- read sends GitHub no request of its own for it; the delivery reconcile reads each row from GitHub
-- once, stores the answer where the results read reads it, and wakes the issues the row names: one
-- whose read found the answer missing once an answer stands stored, and one whose read found it
-- stale where the stored answer changed (delivery.OweComparisonReads,
-- Reconcile.readOwedComparisonReads).
--
--   kind        what the row reads: the pull requests of a commit (commit_pulls), the default
--               branch of a repository (default_branch), whether a branch carries a commit
--               (commit_on_branch), whether a commit's history holds a merge commit
--               (commit_holds), or a merged pull request (merged_pull_request).
--   repo        the repository, under its canonical name in lower case (refs.Renames), as
--               branch_commits keys its rows.
--   ref         the branch (commit_on_branch) or the merge commit (commit_holds), else ''.
--   sha         the commit (commit_pulls, commit_on_branch, commit_holds), else ''.
--   number      the pull request (merged_pull_request), else 0.
--   issue_keys  the issues that owe the read, each once, at most 1,000 of them: an owe adds no
--               key to a row that holds 1,000.
--   missing_issue_keys
--               the keys of issue_keys whose read found the answer missing: no stored row, or a
--               merged pull request's row without its merge time or its merge commit. Every
--               other key of issue_keys found it stale, past its span. An owe that found it
--               missing holds its key here whatever another owe of that key found, and the
--               settlement takes out each key it woke from a row it keeps because the row was
--               owed again while its read was under way.
--   reads       how many times the reconcile read the row and GitHub failed the read.
--   owed_at     when the row was first owed.
--   revision    moves at each owe, so the reconcile deletes a row only at the revision it read:
--               a row owed again while its read was under way stays for the next pass.
--
--   comparison_reads_owed_order  the reconcile's order: the default-branch rows first, then the
--                                rows read the fewest times, then the rows owed longest.
--
-- The boot's repository-rename pass (store.RewriteRenamedRepositories, its line
-- comparison_reads_owed.repo) names the table: in one transaction it deletes each row under a
-- repository's old name whose kind, ref, sha and number a row under the new name, or under an old
-- name that sorts first, already holds (collisions), and writes the new name in repo of the rows
-- left (nameWrite); its count of the rows that still name an old name reads the table too.
--
-- A new table the release before this migration neither reads nor writes, so the two roll side by
-- side (cmd/dispatch/README.md, "Database migrations"), and the census answers 0 because the table
-- holds no row at this schema. Rolling back past this migration is an image rollback alone.
create table comparison_reads_owed (
    kind text not null check (kind in ('commit_pulls', 'default_branch', 'commit_on_branch', 'commit_holds', 'merged_pull_request')),
    repo text not null,
    ref text not null default '',
    sha text not null default '',
    number integer not null default 0,
    issue_keys text[] not null default '{}',
    missing_issue_keys text[] not null default '{}',
    reads integer not null default 0,
    owed_at timestamptz not null default now(),
    revision bigserial,
    primary key (kind, repo, ref, sha, number)
);

create index comparison_reads_owed_order on comparison_reads_owed ((kind <> 'default_branch'), reads, owed_at);
