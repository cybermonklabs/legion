-- 20261102122400_default_branch_commits.up.sql
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:24a3bb0ff485363e05491598f79e3c695965cc08f80104135d082f97b3c7b72c
--
-- What Dispatch's GitHub App answered about one commit of one repository: is it on the
-- repository's default branch? A result for an after-merge or default-branch check is current
-- only at such a commit, and the answer is read when the results are read, never written by a
-- push, so this is the cache that keeps those reads off GitHub.
--   repo, sha    the repository ("owner/repo") and the 40-hex commit asked about.
--   on_default   GitHub's answer. A yes is kept for good: a commit on the default branch never
--                leaves it. A no is re-read after five minutes, since a commit merges later.
--   checked_at   when it was read, which is what the five minutes are measured from.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`). Rolling back past it is an image rollback alone.
-- replaces: 20261102122400_default_branch_commits.up.sql sha256:5ce4ec9706d09a42f3e123b08f14e3542fbae4a7108173de7954f8c4b0e2c8ca
--
-- `20261107234701_branch_commits` took over the answer, keyed by branch as well and seeded by a
-- merge with its merge commit on the base branch. `20261110004829_drop_default_branch_commits`
-- drops this table. A build from before the branch-cache release can still serve after the drop,
-- but for each uncached comparison of an `after_merge` or `default_branch` result it falls back
-- to GitHub if it can read the repository. It logs `dispatch: read a commit's default-branch
-- answer` at WARN on the failed cache read and `dispatch: record a commit's default-branch
-- answer` at WARN if the GitHub read succeeds and the cache write fails.
create table default_branch_commits (
    repo text not null,
    sha text not null,
    on_default boolean not null,
    checked_at timestamptz not null default now(),
    primary key (repo, sha)
);
