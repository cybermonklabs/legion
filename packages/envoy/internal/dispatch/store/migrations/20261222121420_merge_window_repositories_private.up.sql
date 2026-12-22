-- 20261222121420_merge_window_repositories_private.up.sql
--
-- Whether the reconcile's last complete read of each merge window repository found it private
-- (GitHub's repository isPrivate):
--   private  true for a private repository, false for a public one.
-- The merge-window check shows a public repository's readers the same rank text for a pull
-- request whose issue is of a private project as for one with no Dispatch issue, and a private
-- repository's readers the text that says which it is.
--
-- One nullable column, added with no default and no check: no row is read or rewritten. Null is
-- a row no read of this release recorded, which the check reads as a public repository. The
-- release before this one neither reads nor writes it, and its reconcile's upsert leaves it as it
-- is, so it rolls beside this one (internal/dispatch/store/README.md, "Rolling releases").
alter table merge_window_repositories
    add column private boolean;
