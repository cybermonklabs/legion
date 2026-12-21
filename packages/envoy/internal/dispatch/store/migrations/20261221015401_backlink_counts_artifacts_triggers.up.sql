-- 20261221015401_backlink_counts_artifacts_triggers.up.sql: the marking triggers of artifacts, one
-- of the twelve relations the ask's kept inbound count reads (20261221015400_backlink_counts gives
-- the design).
--
-- Each of the twelve has its triggers in a migration of its own, 20261221015401 to 20261221015412
-- in the alphabetical order of the relations, so no migration transaction holds one of those
-- tables' locks while it waits for another's. Every statement here is a `set`, a `create trigger`
-- or an `alter table ... enable always trigger`, each of which locks artifacts alone and reads no
-- row, under a 500 ms `lock_timeout`, shorter than deadlock_timeout, so the migration gives up
-- first, applying nothing, and the runner applies it again. A `create trigger` or an `enable always
-- trigger` takes SHARE ROW EXCLUSIVE, which waits for writers only, never for readers.
--
-- The triggers fire in every session, session_replication_role = replica included (ENABLE ALWAYS):
-- a write that passed them would leave an ask's kept count stale with no mark, so the count's
-- storage identity (refs' keptCountStorage) is empty while any of them is in another mode.
set local lock_timeout = '500ms';

create trigger backlink_mark_artifacts_insert after insert on public.artifacts
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_artifacts();
create trigger backlink_mark_artifacts_update after update on public.artifacts
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_artifacts();
create trigger backlink_mark_artifacts_delete after delete on public.artifacts
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_artifacts();
create trigger backlink_mark_artifacts_truncate before truncate on public.artifacts
  for each statement execute function public.backlink_mark_truncate();
alter table public.artifacts enable always trigger backlink_mark_artifacts_insert;
alter table public.artifacts enable always trigger backlink_mark_artifacts_update;
alter table public.artifacts enable always trigger backlink_mark_artifacts_delete;
alter table public.artifacts enable always trigger backlink_mark_artifacts_truncate;
