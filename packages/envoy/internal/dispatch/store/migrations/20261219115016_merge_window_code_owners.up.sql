-- 20261219115016_merge_window_code_owners.up.sql
-- replaces: 20261219115016_merge_window_code_owners.up.sql sha256:d0ce0397595f156ff154f9ffc8510bc129f40ef494df7dfe1612f87bba839f84
-- replaces: 20261219115016_merge_window_code_owners.up.sql sha256:7a8fd89307f2ca1f1d1d1fd68ab43a7a31d4be43b193f6aceae7b9a74e1b9e6b
--
-- What the merge window reads of the reviews a pull request's base requires.
--
-- merge_window_repositories gains what the pull_request rules on each repository's default branch
-- require of reviews, as the reconcile's last complete read of the branch's rules found them:
--   required_approving_review_count    the most approvals any rule requires.
--   require_code_owner_review          whether any rule requires a code owner's review.
--   require_last_push_approval         whether any rule requires an approval of the last push.
--   required_review_thread_resolution  whether any rule requires every review thread resolved.
--   required_reviewers                 whether any rule's required_reviewers entry asks at least
--                                      one approval.
--   reviews_read                       whether a complete read of this release wrote these
--                                      columns: false on each row that existed before this
--                                      migration, whose review columns hold only their defaults,
--                                      which the window takes as not read
--                                      (mergewindow.UnreadReviewRules). The
--                                      column is added false for the rows that exist, and its
--                                      default is then true, so a row written later by a write
--                                      that does not name it, a test's or an older release's
--                                      insert of a new repository, counts as read.
-- The other defaults are no rule's: the one approval the window requires of every pull request.
--
-- merge_window_code_owners is, for a repository whose rules require a code owner's review in
-- review mode (approval is a standing approving review, not the approval check:
-- mergewindow.ApprovalCheck.CheckMode), the reconcile's last read of its CODEOWNERS file
-- (delivery.WindowReconcile.readCodeOwners), which check mode skips:
--   repo       the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   base_sha   the default branch's head the file was read at.
--   path       the first of .github/CODEOWNERS, CODEOWNERS and docs/CODEOWNERS that held a file
--              there, '' where none did.
--   content    that file, '' where none was found.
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
--   read_at    when the file listing started, so a move during the read makes it stale.
--
-- pull_request_window_facts gains GitHub's review decision of the pull request, as the reconcile's
-- last read of the open pull request answered it (reviewDecision): review_decision is APPROVED,
-- CHANGES_REQUESTED, REVIEW_REQUIRED, or NONE where GitHub answered none, and
-- review_decision_head the head that read answered it at; both null until a read of this release.
-- The window takes it for a set of code owners that names a team, whose members it does not read.
--
-- Eight nullable or constant-default columns and two new tables: no row is rewritten and nothing
-- existing is locked past the catalog change. The release before this one neither reads nor
-- writes any of them, and its writes of merge_window_repositories and pull_request_window_facts
-- name their columns and leave the new ones as they are, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
-- replaces: 20261219115016_merge_window_code_owners.up.sql sha256:786b76b9fe19926a39f72913b819585e9ea9a2f0098a53a77ee0ffd268bb92a4
alter table merge_window_repositories
    add column required_approving_review_count bigint not null default 0,
    add column require_code_owner_review boolean not null default false,
    add column require_last_push_approval boolean not null default false,
    add column required_review_thread_resolution boolean not null default false,
    add column required_reviewers boolean not null default false,
    add column reviews_read boolean not null default false;

alter table merge_window_repositories alter column reviews_read set default true;

alter table pull_request_window_facts
    add column review_decision text,
    add column review_decision_head text;

create table merge_window_code_owners (
    repo text primary key,
    base_sha text not null,
    path text not null,
    content text not null,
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
