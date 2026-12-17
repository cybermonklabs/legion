-- 20261217163451_merge_window_repositories_queue_settings.up.sql
--
-- The two settings of the merge_queue rule on each merge window repository's default branch, as
-- the reconcile's last complete read of the branch's rules found them:
--   max_entries_to_build   how many merge groups GitHub builds at once.
--   max_entries_to_merge   how many entries GitHub merges together.
-- Null is a setting that read did not find: no merge_queue rule, or one without the setting. The
-- merge bot builds no group while either is null, and none larger than either.
--
-- Two nullable columns, added with no default: no row is rewritten. The release before this one
-- neither reads nor writes them, and its reconcile's upsert leaves them as they are, so it rolls
-- beside this one (cmd/dispatch/README.md, "Database migrations").
alter table merge_window_repositories
    add column max_entries_to_build integer check (max_entries_to_build > 0),
    add column max_entries_to_merge integer check (max_entries_to_merge > 0);
