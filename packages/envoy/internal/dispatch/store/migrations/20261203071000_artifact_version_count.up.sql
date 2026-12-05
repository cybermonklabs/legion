-- 20261203071000_artifact_version_count.up.sql — kept version count on artifacts.
--
-- INFRA-7290: /api/v2 document rows need each document's version count without reading every row
-- of artifact_versions. artifacts.version_count stores that count, kept by triggers in the
-- database so a pod of an older build during a rolling deploy keeps it too.
--
-- The column is nullable with no default, so ALTER TABLE writes only the catalog and leaves every
-- pre-migration row null; store.FillVersionCounts fills those null rows in committed batches at
-- boot before the process listens (cmd/dispatch/main.go).
--
-- Three ordinary triggers maintain the count:
--   - artifacts_version_count_default (BEFORE INSERT FOR EACH ROW on artifacts): sets a null
--     version_count on a new row to 0.
--   - artifact_versions_version_count_insert (AFTER INSERT FOR EACH STATEMENT on
--     artifact_versions, referencing new_rows): adds each artifact's inserted row count to
--     artifacts.version_count.
--   - artifact_versions_version_count_delete (AFTER DELETE FOR EACH STATEMENT on
--     artifact_versions, referencing old_rows): subtracts each artifact's deleted row count from
--     artifacts.version_count.
--
-- No trigger on UPDATE of artifact_versions: no writer changes artifact_id on an existing version.
--
-- A null version_count (an artifact stored before this migration that the boot fill has not
-- reached) is counted by the trigger itself: `coalesce(version_count + delta, count(*))`, the
-- count(*) read by the trigger's own statement, which sees the writer's new rows and every
-- committed one. The update takes the artifacts row's lock, so writers of one artifact take it one
-- at a time, and a writer that waited reads the row its predecessor committed: no longer null, it
-- adds its delta. store.FillVersionCounts fills the rest with a plain update of the rows still
-- null, which waits on a row a writer holds and then finds it no longer null, and takes no row
-- lock of its own beyond its update's (api/lock_level_test.go, TestNoForUpdateOnOwnerTables).
--
-- Locking: functions come first (pg_proc only, no table locks), then artifacts (ACCESS EXCLUSIVE
-- for ADD COLUMN, then CREATE TRIGGER on the same already-locked table), then artifact_versions
-- (SHARE ROW EXCLUSIVE for CREATE TRIGGER). set local lock_timeout = '500ms' is shorter than
-- deadlock_timeout (1 s) so against any live writer taking the two tables in the reverse order
-- this migration gives up first with 55P03 having applied nothing and pgmigrate retries it.
--
-- Pre-deploy census: every statement is a catalog-only kind (set, create function, alter table
-- adding a nullable column with no default, create trigger), so the census exempts the migration
-- from CensusTableLimit regardless of the size of artifacts or artifact_versions.
set local lock_timeout = '500ms';

create or replace function public.artifacts_version_count_default() returns trigger
language plpgsql as $$
begin
  if new.version_count is null then
    new.version_count := 0;
  end if;
  return new;
end $$;

create or replace function public.artifact_versions_version_count() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    update public.artifacts a
       set version_count = coalesce(a.version_count + d.delta,
             (select pg_catalog.count(*)::integer from public.artifact_versions v where v.artifact_id = a.id))
      from (
        select artifact_id, pg_catalog.count(*)::integer as delta
          from new_rows
         group by artifact_id
         order by artifact_id
      ) d
     where a.id = d.artifact_id;
  else
    update public.artifacts a
       set version_count = coalesce(a.version_count - d.delta,
             (select pg_catalog.count(*)::integer from public.artifact_versions v where v.artifact_id = a.id))
      from (
        select artifact_id, pg_catalog.count(*)::integer as delta
          from old_rows
         group by artifact_id
         order by artifact_id
      ) d
     where a.id = d.artifact_id;
  end if;
  return null;
end $$;

alter table public.artifacts
  add column version_count integer;

create trigger artifacts_version_count_default
  before insert on public.artifacts
  for each row
  when (new.version_count is null)
  execute function public.artifacts_version_count_default();

create trigger artifact_versions_version_count_insert
  after insert on public.artifact_versions
  referencing new table as new_rows
  for each statement
  execute function public.artifact_versions_version_count();

create trigger artifact_versions_version_count_delete
  after delete on public.artifact_versions
  referencing old table as old_rows
  for each statement
  execute function public.artifact_versions_version_count();
