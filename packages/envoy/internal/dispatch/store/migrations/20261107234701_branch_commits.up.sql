-- 20261107234701_branch_commits.up.sql
-- replaces: 20261107234701_branch_commits.up.sql sha256:b31cfdac0d970572bc105bd70a746955ff474c9b6edee109e4fbb031a598ab6f
--
-- What Dispatch's GitHub App answered about one commit of one branch of one repository: is that
-- branch's history carrying it? A result for an after-merge check can be current only at a commit
-- on the branch the check's issue's pull request merged into or on the repository's default
-- branch, and one for a default-branch check only at a commit on the repository's default branch;
-- where a branch requires a merge, the commit must also hold that merge. The answer is read when
-- the results are read, never written by a push, so this is the cache that keeps those reads off
-- GitHub.
--   repo         the repository, lowercased ("acme/widgets"). The table keeps this one spelling,
--                because two spellings of a repository meet here: a merge's seed carries
--                GitHub's own spelling, and the results read asks under the lowercased name an
--                issue's own repository and a project's default repository are stored under
--                (refs.ExternalRepo). Every writer and reader lowercases (delivery/branch.go,
--                readBranchCommit and writeBranchCommit).
--   sha          the commit asked about: 40 lowercase hex digits, or 64 for a commit of a
--                SHA-256 repository.
--   branch       the branch it was asked about, as GitHub names it ("main", "infra-138"), not
--                lowercased: a git branch name is case-sensitive.
--   on_branch    GitHub's answer. A yes is kept for good: a rewrite of a branch does not undo
--                that the work reached it. A no is re-read after five minutes, since a commit
--                merges later. A merge writes one yes of its own, for its own merge commit on
--                its base branch, which GitHub's merge proves and nothing can prove later
--                (delivery.UpsertPullRequestHead).
--   checked_at   when it was read, which is what the five minutes are measured from.
--
-- A new table rather than a branch column on default_branch_commits, whose primary key was (repo,
-- sha). The release before this one writes `insert ... on conflict (repo, sha) do update` and
-- reads `where repo = $1 and sha = $2`, and a Dispatch release rolls, so both builds run against
-- one schema (`internal/dispatch/store/README.md`). Widening that key
-- would leave the old build's `on conflict` targeting no unique constraint, so every write of it
-- would fail, and its single-row read could answer a non-default branch's yes as the default
-- branch's. Nothing in this release reads or writes default_branch_commits, which is left exactly
-- as it is; its drop is a contracting migration of a later release (dispatch://INFRA-1700).
--
-- This table started empty, with no backfill: the rows default_branch_commits held carried no
-- branch name, and the default branch they were asked about might since have been renamed, so no
-- backfill could be faithful. Every answer was earned again with one GitHub read.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`). Rolling back past it is an image rollback alone.
-- replaces: 20261107234701_branch_commits.up.sql sha256:544e5f82281b023a0e83a098416fdb9d3792761eb6752868ef1c6a0ee4934440
-- replaces: 20261107234701_branch_commits.up.sql sha256:5358f3b7d63ed3472227290e393d54fdd3992ed60cd6515620686153af4d78b2
-- replaces: 20261107234701_branch_commits.up.sql sha256:bf4d90e688e88295ca9eb38dd7a95895ff8595c43b680c86ef62ad1c0f87b407
-- replaces: 20261107234701_branch_commits.up.sql sha256:31c0a9045a9c5731e8d5dbad8df396cc904365ba329643bacdd45addc9266d2a
--
-- The primary key is `(repo, branch, sha)`. If an integration base is deleted after a squash
-- merge to the default branch, a later
-- compare cannot prove the issue's original merge commit was on the base branch: the default
-- branch carries only a squash of it.
--
-- The migration did not backfill seeds for merges recorded before this release, and an older
-- build recording a merge during the roll did not write this cache. A later head refresh can
-- learn and store a merge commit from GitHub. No issue that merged into another
-- base held an `after_merge` result, so that set was empty.
create table branch_commits (
    repo text not null,
    branch text not null,
    sha text not null,
    on_branch boolean not null,
    checked_at timestamptz not null default now(),
    primary key (repo, branch, sha)
);
