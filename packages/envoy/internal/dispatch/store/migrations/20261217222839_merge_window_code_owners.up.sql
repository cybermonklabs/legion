-- 20261217222839_merge_window_code_owners.up.sql
--
-- What the merge window reads of the reviews a pull request's base requires.
--
-- merge_window_repositories gains what the pull_request rules on each repository's default branch
-- require of reviews, as the reconcile's last complete read of the branch's rules found them:
--   required_approving_review_count    the most approvals any rule requires.
--   require_code_owner_review          whether any rule requires a code owner's review.
--   require_last_push_approval         whether any rule requires an approval of the last push.
--   required_review_thread_resolution  whether any rule requires every review thread resolved.
-- The defaults are no rule's: the one approval the window requires of every pull request, which is
-- all it required before this release, until a complete read of this release writes the columns.
--
-- merge_window_code_owners is, for a repository whose rules require a code owner's review, the
-- reconcile's last read of its CODEOWNERS file (delivery.WindowReconcile.readCodeOwners):
--   repo       the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   base_sha   the default branch's head the file was read at.
--   path       the first of .github/CODEOWNERS, CODEOWNERS and docs/CODEOWNERS that held a file
--              there, '' where none did.
--   content    that file, '' where none was found.
--   teams      the members of each team the file names, as {"org/team": ["login", ...]}.
--   unread     why the read is no read of them, '' where it is one.
--   read_at    when the read was recorded.
--
-- pull_request_window_files is each open pull request's changed files as the reconcile last read
-- them, for a pull request the window reads in such a repository:
--   repo       the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   number     the pull request.
--   head_sha   the head the files were read at, and base_ref its base branch then: the window
--   base_ref   takes them only while the pull request's head row holds both.
--   files      each changed file's path, a renamed file's earlier path too, sorted.
--   unread     why the read is no read of them, '' where it is one.
--   read_at    when the read was recorded.
--
-- Four columns with constant defaults and two new tables: no row is rewritten and nothing existing
-- is locked past the catalog change. The release before this one neither reads nor writes any of
-- them, and its reconcile's upsert of merge_window_repositories leaves the four columns as they
-- are, so it rolls beside this one (cmd/dispatch/README.md, "Database migrations").
alter table merge_window_repositories
    add column required_approving_review_count bigint not null default 0,
    add column require_code_owner_review boolean not null default false,
    add column require_last_push_approval boolean not null default false,
    add column required_review_thread_resolution boolean not null default false;

create table merge_window_code_owners (
    repo text primary key,
    base_sha text not null,
    path text not null,
    content text not null,
    teams jsonb not null,
    unread text not null,
    read_at timestamptz not null
);

create table pull_request_window_files (
    repo text not null,
    number bigint not null,
    head_sha text not null,
    base_ref text not null,
    files text[] not null,
    unread text not null,
    read_at timestamptz not null,
    primary key (repo, number)
);
