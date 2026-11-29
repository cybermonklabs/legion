-- 20261129073229_merge_window_merge_groups.up.sql
--
-- The merge window's merge groups: each merge-group commit GitHub's merge queue asked checks of,
-- which the window lets land until GitHub destroys it.
--   repo          the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   head_sha      the merge group's commit.
--   head_ref      its gh-readonly-queue branch; empty where the reconcile read the group from a
--                 queue entry, which names no branch.
--   base_sha      the default branch's commit the group was made on.
--   received_at   when Dispatch first recorded it; the reconcile deletes a group no queue entry
--                 heads once it is an hour old.
--   destroyed_at  when GitHub's destroyed event reached Dispatch, null while the group is open:
--                 the row stays, so a queue read older than the event cannot record it again.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). The census answers 0.
create table merge_window_merge_groups (
    repo text not null,
    head_sha text not null,
    head_ref text not null,
    base_sha text not null,
    received_at timestamptz not null default now(),
    destroyed_at timestamptz,
    primary key (repo, head_sha)
);

create trigger merge_window_notify after insert or update or delete on merge_window_merge_groups
    for each statement execute function merge_window_notify();
