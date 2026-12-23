-- 20261221081300_text_trees_legacy_check.up.sql
--
-- The first of three migrations that partition text_trees by display-tree version
-- (dispatch://INFRA-9244), so that retention retires a version by dropping its partition, which
-- reads none of its rows, instead of deleting them row by row: on 2026-12-17 the delete of version 9
-- read 8.3M blocks, and the autovacuums of its dead TOAST chunks read about 11M and wrote 63-75 GB of
-- WAL, slowing search for about 80 minutes. The table as it stands becomes the partition
-- text_trees_legacy, for every version below H, H being one above the highest version the table can
-- hold when this runs: the highest of its rows and of text_tree_builds, whose rows include the
-- build serving during the roll, which recorded itself at its boot (texttreefill.RecordBuild),
-- while this release records itself only after its migrations. On production H is 11.
--
-- This one adds `check (version < H)` NOT VALID, which reads no row: from here every insert must
-- satisfy it, and the serving build's version is below H, so its inserts pass. The next migration
-- validates it, and the one after attaches the table under that bound, which the validated
-- constraint lets ATTACH prove without a scan.
--
-- Locks: ACCESS EXCLUSIVE on text_trees, taken by the explicit `lock table` below and held until
-- the migration's transaction commits with its version record. The file's lock_timeout is
-- 1 s, so a read or store that queues behind the lock request waits at most that long per attempt;
-- the runner tries again within its three-minute budget. max(version) reads one entry of
-- text_trees_version, and text_tree_builds holds one row per build.
--
-- The explicit `lock table` is there for the runner's first lock. The runner finds the tables a
-- migration locks by matching pgmigrate's touchedTablePatterns against the migration's text, with
-- each comment and literal blanked and a DO block's body read as statements (readMigration), so
-- the ALTER inside the EXECUTE's literal is blanked. The DO block's select of max(version) names
-- text_trees outside a literal, but it is a read, which no pattern matches. So without the
-- `lock table` the runner would take no first lock, and
-- pgmigratetest.CheckFirstLocksAgainstLocks would refuse the file.
--
-- The release before this one keeps serving: it names only text_trees and its columns, and stores
-- at its own version, below H. Rollback: an image rollback alone; the constraint costs a build
-- below H nothing, and this file's .down.sql drops it, last of the three partitioning migrations'
-- down files (20261221081302_text_trees_partitioned.down.sql gives their order).
-- replaces: 20261221081300_text_trees_legacy_check.up.sql sha256:5556645387051469f6e7b59ba7133920343fcbb8d7463723bdb4f778c5e7f88f
set local lock_timeout = '1s';
lock table public.text_trees in access exclusive mode;
do $$
declare h integer;
begin
  select coalesce(greatest(
           (select max(version) from public.text_trees),
           (select max(version) from public.text_tree_builds)), 0) + 1
    into h;
  execute format('alter table public.text_trees add constraint text_trees_legacy_versions check (version < %s) not valid', h);
end $$;
