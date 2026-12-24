-- 20261203071000_artifact_version_counts.up.sql — each document's kept count of versions, in a
-- table of its own, and the function of the triggers that keep it. The triggers, on
-- artifact_versions, are migration 20261203071001's.
--
-- INFRA-7290: /api/v2 document rows need each document's version count without reading every row
-- of artifact_versions. artifact_version_counts stores that count, one row per artifact, keyed by
-- its artifacts row's id. Triggers in the database keep it, so a pod of an older build keeps it
-- too while a release rolls. Deleting the document's artifacts row cascades to its row here.
--
-- An artifact with no row has a count not stored yet, and every reader counts its versions with
-- count(*) (model.KeptVersionCount). No trigger on artifacts gives a new artifact a row: its first
-- version write stores one. store.FillVersionCounts stores a row for each artifact that has none,
-- in committed batches at boot, after every migration has run and before the process listens
-- (cmd/dispatch/startup_database.go).
--
-- artifact_versions_version_count, which 20261203071001's two statement triggers call, reads each
-- artifact of the statement's inserted rows, or of its deleted rows that still exists in
-- artifacts, in artifact_id order, with the number of its rows the statement inserted or deleted,
-- its delta. Every artifact of an insert's rows exists: the foreign key of artifact_versions
-- (0001_init), which is not deferrable, checks each row before the statement's triggers run and
-- holds the artifact's row FOR KEY SHARE until the transaction ends.
-- It upserts the artifact's row:
--   - no row yet: it inserts the artifact's whole count, the count(*) of artifact_versions that
--     its own statement reads, which sees the statement's rows and every committed one, never the
--     delta: the versions written before the triggers existed are counted too;
--   - a row, including one another writer inserted and committed while this one waited on it:
--     the row's count plus the delta of an insert, or less the delta of a delete.
-- A writer whose insert meets another writer's row that is not committed yet waits for that
-- writer, and then adds its own delta to the row, so two first writes of one artifact store the
-- count of both. A delete upserts too, since an update does not see another writer's first row
-- that is not committed yet. A delete's join to artifacts leaves out an artifact already deleted,
-- so a delete of its versions writes no row and the foreign key refuses none. Inside one
-- statement, the order by artifact_id has two writers of the same artifacts take their rows in
-- one order. A transaction that writes two artifacts in two statements takes their rows in the
-- order it writes them, so it can wait in a cycle with another writer of both; the boot fill,
-- which stores many rows in one statement and holds no document's row, is one, and it runs its
-- batch again when Postgres ends it for that (store.FillVersionCounts).
--
-- No trigger runs on an update of a version: no writer moves a version to another artifact.
--
-- Rolling deploy. The release before names no artifact_version_counts table, and from
-- 20261203071001 on the triggers keep its rows for that release's writes too. An image rollback
-- leaves the table and the triggers behind, and the release before does not read the table.
--
-- Locks: every statement here is a `set`, a `create table` or a `create function`, so no row of
-- any existing table is read or rewritten.
-- The foreign key takes SHARE ROW EXCLUSIVE on artifacts, which waits for writers and for no
-- reader, under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this migration locks
-- no other existing table. The triggers are a migration of their own because a version write
-- locks artifact_versions and then artifacts, and a document write artifacts and then
-- artifact_versions: one transaction that locked both tables would hold one while it waited for
-- the other, behind a writer that waits on it.
set local lock_timeout = '500ms';

create table artifact_version_counts (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    version_count bigint not null check (version_count >= 0)
);

create or replace function public.artifact_versions_version_count() returns trigger
language plpgsql as $$
declare
  changes refcursor;
  changed_artifact uuid;
  delta bigint;
begin
  -- Each artifact of the statement's rows, in artifact_id order, with its delta: the number of
  -- its rows an insert added, or less the number a delete took away. An insert's rows name only
  -- artifacts that exist, which their foreign key holds until the transaction ends. A delete's
  -- join to artifacts leaves out an artifact already deleted.
  if tg_op = 'INSERT' then
    open changes for
      select n.artifact_id, pg_catalog.count(*)
        from new_rows n
       group by n.artifact_id
       order by n.artifact_id;
  else
    open changes for
      select o.artifact_id, -pg_catalog.count(*)
        from old_rows o
        join public.artifacts a on a.id = o.artifact_id
       group by o.artifact_id
       order by o.artifact_id;
  end if;
  loop
    fetch changes into changed_artifact, delta;
    exit when not found;
    -- Where this statement reads the artifact's row, the value it would insert is that row's
    -- count and the delta, and the conflict with the row stores the row's own count and the
    -- delta in its place, so a write of an artifact that has a row reads none of its versions.
    -- Where it reads no row, the value is the artifact's count(*).
    insert into public.artifact_version_counts as kept (artifact_id, version_count)
    values (changed_artifact, coalesce(
      (select stored.version_count + delta
         from public.artifact_version_counts stored
        where stored.artifact_id = changed_artifact),
      (select pg_catalog.count(*)
         from public.artifact_versions v
        where v.artifact_id = changed_artifact)))
    on conflict (artifact_id) do update
      set version_count = kept.version_count + delta;
  end loop;
  close changes;
  return null;
end $$;
