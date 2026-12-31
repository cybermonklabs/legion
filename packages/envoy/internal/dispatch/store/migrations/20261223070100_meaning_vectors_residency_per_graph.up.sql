-- meaning_vectors_residency keyed by graph: each partition holds one graph for each graph kind
-- (store.MeaningGraphKinds), and the prewarm records each graph by its own row
-- (store.RecordMeaningVectorResidency), which removes a rebuilt graph's old row when it records the
-- new one. partition_oid stays a column, indexed for that removal and for a partition's rows.
--
-- The table is unlogged and the next prewarm pass writes it again, so its rows are truncated rather
-- than carried: a row keyed by partition named a graph that this release no longer builds. No
-- release before this one writes the table, so none writes a row by the old key during a roll or
-- after a rollback; one of this release reads nothing it lacks until its pass records it.
-- Rolling back past this migration is its down file.
set local lock_timeout = '500ms';

truncate public.meaning_vectors_residency;

alter table public.meaning_vectors_residency
  -- squawk-ignore ban-drop-constraint
  drop constraint meaning_vectors_residency_pkey,
  -- squawk-ignore adding-serial-primary-key-field
  add primary key (graph_oid),
  -- The truncate above leaves no row for the check to scan.
  -- squawk-ignore adding-not-nullable-field
  alter column partition_oid set not null;

-- squawk-ignore require-concurrent-index-creation
create index meaning_vectors_residency_partition_idx on public.meaning_vectors_residency (partition_oid);
