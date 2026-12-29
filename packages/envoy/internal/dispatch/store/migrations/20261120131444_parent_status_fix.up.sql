-- 20261120131444_parent_status_fix.up.sql
-- replaces: 20261120131444_parent_status_fix.up.sql sha256:65090cf35e00002da55263ccda48b26f628838b854dcce1b4cb063ea23e26a7a
--
-- The record of the one-time parent status fix, which earlier releases ran once per database: it
-- unlinked each open issue from its done parent, moved each not-started ancestor of an issue in
-- work to in_progress, and wrote this row once its last change had committed. No process of this
-- release reads or writes the table.
--
--   id         always true, which the primary key and the check hold the table to: one row at
--              most.
--   ran_at     when the fix wrote the record, by the database's clock.
--   unlinked   how many issues the fix unlinked from their done parent.
--   moved      how many issues the fix moved to in_progress.
--
-- A new table nothing before this release names: the release before this one neither reads nor
-- writes it, so the two roll side by side
-- (`internal/dispatch/store/README.md`). The table starts empty; rolling back past it is an image rollback alone.
-- The identifier is the UTC moment this file was created, as every migration past the numbered
-- series is named.
-- replaces: 20261120131444_parent_status_fix.up.sql sha256:406798f9293429d21c3e3a6417345e1a4ad5a5ebae88ec99904272af359cc5ab
-- replaces: 20261120131444_parent_status_fix.up.sql sha256:3def7d6019ee8cdcb1cc9e1a051c1c0276450a92d948880c7935a0029d01ed41
--
-- Creating `parent_status_fix` reads, locks and rewrites no existing table.
create table parent_status_fix (
    id boolean primary key default true check (id),
    ran_at timestamptz not null default now(),
    unlinked integer not null check (unlinked >= 0),
    moved integer not null check (moved >= 0)
);
