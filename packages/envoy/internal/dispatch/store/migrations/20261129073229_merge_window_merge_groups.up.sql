-- 20261129073229_merge_window_merge_groups.up.sql
-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:d2e78c6430c709004a5e51e15da634f7cfb774121f8a85dfc981e113d481cac4
--
-- The merge window's merge groups: each merge-group commit GitHub's merge queue asked checks of,
-- which the window lets land until GitHub destroys it.
--   repo          the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   head_sha      the merge group's commit.
--   head_ref      its gh-readonly-queue branch; empty where the reconcile read the group from a
--                 queue entry, which names no branch.
--   base_sha      the default branch's commit the group was made on, as its checks_requested
--                 event names it; a group the reconcile recorded from a queue entry holds the
--                 default branch's head at that read instead, since the read does not ask for
--                 the entry's own base. `mergebotstore.Store.TestedBases` reads only GitHub's
--                 event metadata, identified by a nonempty head_ref, never this queue fallback.
--                 An event replaces a queue fallback, but neither a later queue read nor a
--                 second event replaces already recorded GitHub metadata
--                 (`delivery.recordWindowMergeGroup`).
--   received_at   when Dispatch first recorded it.
--   destroyed_at  when GitHub's destroyed event reached Dispatch, or when the reconcile found no
--                 queue entry heading the group an hour after it was recorded; null while the
--                 group is open. The row stays 72 hours after that, as long as Dispatch's webhook
--                 redelivery can bring the group's checks_requested back, so neither a late
--                 delivery nor a queue read older than the event records the group open again.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`).
-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:d6dc0691d204c7262d3168ad16c0a4d9492d4295abdb30d13bb38d6b998edd72
-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:06816dedcd68a43b86fceee13bc5e2180186a5a90b7a2f22b89e20bd63f0184c
-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:12d110551cb3b0b1c85b4f4c02797e2a5bc51706289162486685f2cb68493637
create table merge_window_merge_groups (
    repo text not null,
    head_sha text not null,
    head_ref text not null,
    base_sha text not null,
    received_at timestamptz not null default now(),
    destroyed_at timestamptz,
    primary key (repo, head_sha)
);

create trigger merge_window_notify_insert after insert on merge_window_merge_groups
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on merge_window_merge_groups
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on merge_window_merge_groups
    referencing old table as changed for each statement execute function merge_window_notify();
