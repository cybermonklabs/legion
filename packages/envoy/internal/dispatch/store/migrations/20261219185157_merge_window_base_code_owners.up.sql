-- 20261219185157_merge_window_base_code_owners.up.sql
--
-- What the merge window reads of each base branch's CODEOWNERS file.
--
-- GitHub takes a pull request's code owners from the CODEOWNERS file of the pull request's own
-- base branch, so a pull request stacked on another's branch has that branch's owners, not the
-- default branch's. merge_window_base_code_owners is, for a repository whose rules require a code
-- owner's review, the reconcile's last read of that file on each base branch that a pull request
-- the window reads targets, and on the default branch always
-- (delivery.WindowReconcile.readBaseCodeOwners):
--   repo       the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   base_ref   the base branch.
--   base_sha   the branch's head the file was read at: for the default branch the head the
--              complete read's queue read answered, for another the head GitHub answered for the
--              branch; '' where GitHub answered none.
--   path       the first of .github/CODEOWNERS, CODEOWNERS and docs/CODEOWNERS that held a file
--              there, '' where none did.
--   content    that file, '' where none was found.
--   unread     why the read is no read of them, '' where it is one.
--   read_at    when the read was recorded.
--
-- It replaces merge_window_code_owners (20261219115016), which held the default branch's file
-- alone, keyed by the repository; this release neither reads nor writes that table. Each of its
-- rows is copied here as its default branch's row, so the window keeps the read it holds until
-- this release's first complete pass reads the branch again.
--
-- One new table, and an insert into it: nothing existing is locked past the catalog change and
-- the copy's read. The release before this one neither reads nor writes the new table, and goes on
-- reading and writing merge_window_code_owners, which stays as it is, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). Dropping merge_window_code_owners is
-- the contraction of a later release, once no running build reads it.
create table merge_window_base_code_owners (
    repo text not null,
    base_ref text not null,
    base_sha text not null,
    path text not null,
    content text not null,
    unread text not null,
    read_at timestamptz not null,
    primary key (repo, base_ref)
);

insert into merge_window_base_code_owners (repo, base_ref, base_sha, path, content, unread, read_at)
select o.repo, w.default_branch, o.base_sha, o.path, o.content, o.unread, o.read_at
from merge_window_code_owners o
join merge_window_repositories w on w.repo = o.repo;
