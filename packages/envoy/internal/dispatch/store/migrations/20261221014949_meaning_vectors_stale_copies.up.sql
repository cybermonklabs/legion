-- 20261221014949_meaning_vectors_stale_copies.up.sql: the progress of the background sweep that
-- deletes the copies an earlier release left unreadable (store.SweepStaleMeaningVectorCopies, which
-- the maintenance pass runs): every copy whose owner is not, as it is now, of the copy's
-- partition's project.
--
-- One delete statement of every such copy would not fit the migration runner: on the corpus clone
-- (2026-12-19, 350,809 copies in 22 partitions) one took 21.4 s deleting 2,666 stale copies and
-- 15.3 s with nothing left to delete: 72% of its cost is the scan, about 43.6 µs a copy on a loaded
-- box, so at production's 6.6M copies about 290 s, beside the runner's 5-minute statement bound,
-- though production holds nothing for it to delete (read through INFRA's controller, 2026-12-19).
-- So the sweep reads the copies in owner order a batch at a time, each batch in a transaction of
-- its own, and records its cursor here, so a restart resumes where it stopped and a finished sweep
-- costs one read of this row a pass.
--
-- One row: the owner order's last (kind, owner_id) a batch finished, null before the first, and
-- done once a batch found no owner after it. The table is new, so the migration locks no existing
-- table.
create table public.meaning_vectors_stale_sweep (
  singleton boolean primary key default true check (singleton),
  after_kind text,
  after_owner text,
  done boolean not null default false,
  done_at timestamptz,
  check ((after_kind is null) = (after_owner is null))
);
insert into public.meaning_vectors_stale_sweep default values;
