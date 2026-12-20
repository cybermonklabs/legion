-- 20261129073547_merge_window_repositories.up.sql
-- replaces: 20261129073547_merge_window_repositories.up.sql sha256:fcd294b5e0de717bcdb6072c042f1062e6f499879c71df7d9f0a188187b68cb0
--
-- The merge window's repositories: what the reconcile read of each one.
--   repo              the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   default_branch    its default branch.
--   base_sha          that branch's head; a push event moves it, only from the commit the push
--                     extends, between reads.
--   required_checks   the names its rulesets require: each required_status_checks context and
--                     each code_scanning rule's tools.
--   read_at           when the reconcile's last complete read of the repository began.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`).
-- replaces: 20261129073547_merge_window_repositories.up.sql sha256:25011d492ba34f770cc01dd3843690f737b54cac7b791230b87b2c891aabc809
create table merge_window_repositories (
    repo text primary key,
    default_branch text not null,
    base_sha text not null,
    required_checks text[] not null,
    read_at timestamptz not null
);

create trigger merge_window_notify_insert after insert on merge_window_repositories
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on merge_window_repositories
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on merge_window_repositories
    referencing old table as changed for each statement execute function merge_window_notify();
