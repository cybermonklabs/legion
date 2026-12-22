-- 20261102122400_default_branch_commits.up.sql
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:24a3bb0ff485363e05491598f79e3c695965cc08f80104135d082f97b3c7b72c
--
-- What Dispatch's GitHub App answered about one commit of one repository: was it on the
-- repository's default branch? A result for an after-merge or default-branch check was current
-- only at such a commit, and the answer was read when the results were read, never written by a
-- push, so this was the cache that kept those reads off GitHub until 20261110004829 dropped it.
--   repo, sha    the repository ("owner/repo") and the 40-hex commit asked about.
--   on_default   GitHub's answer. A yes was kept for good: a commit on the default branch never
--                leaves it. A no was re-read after five minutes, since a commit merges later.
--   checked_at   when it was read, which is what the five minutes were measured from.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`). Rolling back past it is an image rollback alone.
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:5ce4ec9706d09a42f3e123b08f14e3542fbae4a7108173de7954f8c4b0e2c8ca
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:ae8174ecbdbef167636ad88f60c8c4bf6fcc34dde375e0efae1248c60c26d7a1
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:d357bfaf4fb06e2d5be3ea94792782c4850305ab1df9b3c1affc267f9050d0df
--
-- A later release's `20261107234701_branch_commits` took over the answer, keyed by branch as well
-- and seeded by a merge with its merge commit on the base branch, and a later release,
-- `20261110004829_drop_default_branch_commits`, dropped this table. A build from before the
-- branch-cache release could still serve after the drop, but for each uncached comparison of an
-- `after_merge` or `default_branch` result it fell back to GitHub if it could read the repository.
-- It logged `dispatch: read a commit's default-branch answer` at WARN on the failed cache read and
-- `dispatch: record a commit's default-branch answer` at WARN if the GitHub read succeeded and the
-- cache write failed.
create table default_branch_commits (
    repo text not null,
    sha text not null,
    on_default boolean not null,
    checked_at timestamptz not null default now(),
    primary key (repo, sha)
);
