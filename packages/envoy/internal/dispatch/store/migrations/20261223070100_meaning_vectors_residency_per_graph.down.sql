drop index public.meaning_vectors_residency_partition_idx;
truncate public.meaning_vectors_residency;
alter table public.meaning_vectors_residency
  drop constraint meaning_vectors_residency_pkey,
  add primary key (partition_oid);
