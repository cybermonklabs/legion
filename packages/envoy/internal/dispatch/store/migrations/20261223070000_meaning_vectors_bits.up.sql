-- 20261223070000_meaning_vectors_bits.up.sql: the columns the document and comment graphs index,
-- and the prefix left to the three kinds whose graphs read it.
--
-- Each partition of meaning_vectors holds one HNSW graph on document_bits and one on comment_bits
-- (store.MeaningGraphKinds). Each column is the sign bits of the vector's first 1,024 values on
-- its own kind, and null on every other kind and on a window that repeats another window of its
-- owner word for word (text_repeat, kept by meaning_vectors_set_repeats, migration
-- 20261223070001). pgvector's HNSW skips a null at build and at insert, so each graph holds its
-- kind's windows that are not repeats with no predicate and no expression, and PostgreSQL marks its
-- concurrent build and rebuild safe: no other index build in the database waits for these graphs,
-- whose builds take hours at ten times. The columns are stored, so a walk's Hamming distance reads
-- 136 bytes of the row and no TOAST, and they keep MAIN storage, in the row.
--
-- embedding_prefix is null on document and comment windows: no reader of those windows reads it,
-- and on those windows it would take about a third of their TOAST.
--
-- The rewrite below holds ACCESS EXCLUSIVE on meaning_vectors and each partition, which every
-- vector write of the five kinds waits for. So the table is emptied first where its fill has never
-- run: nothing reads the table until the fill is done, and the fill writes each vector again from
-- the start. Never run means not done, at an empty position; progress_at says nothing of it, since
-- the migration that added the column set it. The block locks the fill's row before it reads the
-- position, and before it locks the table, the order a fill batch takes the two in. Where the fill
-- has begun, the rows stay and the rewrite copies them.
--
-- Each partition gets vacuum_index_cleanup = on: by default a vacuum skips a table's indexes where
-- dead rows stand on fewer than 2% of its pages, and would then leave their dead entries in the
-- partition's graphs. The partition pass gives a later partition the same option. A partitioned
-- table takes no storage option of its own.
--
-- text_repeat comes before the rewrite, with a constant default, which writes the catalog alone.
-- The release before reads neither new column and reads the prefix of the three kinds alone.
set local lock_timeout = '500ms';

do $$
declare
  v_never_run boolean;
begin
  select not f.done and f.kind = '' and f.id = '' into v_never_run
    from public.meaning_vectors_fill f where f.singleton for update;
  if v_never_run then
    truncate public.meaning_vectors;
  end if;
end;
$$;

alter table public.meaning_vectors add column text_repeat boolean not null default false;

alter table public.meaning_vectors
  -- No reader of this release or the one before reads a document or comment row's prefix.
  -- squawk-ignore ban-drop-not-null
  alter column embedding_prefix drop not null,
  alter column embedding_prefix set expression as (
    case when kind in ('issue', 'ask_part', 'message_block')
         then public.subvector(embedding, 1, 1024)::public.halfvec(1024) end),
  -- The two generated columns make the one rewrite the header weighs, over no row where the fill
  -- has never run.
  -- squawk-ignore adding-field-with-default
  add column document_bits bit(1024) storage main generated always as (
    case when kind = 'document_block' and not text_repeat
         then public.binary_quantize(public.subvector(embedding, 1, 1024))::bit(1024) end) stored,
  -- squawk-ignore adding-field-with-default
  add column comment_bits bit(1024) storage main generated always as (
    case when kind = 'comment_block' and not text_repeat
         then public.binary_quantize(public.subvector(embedding, 1, 1024))::bit(1024) end) stored;

do $$
declare
  v_partition regclass;
begin
  for v_partition in
    select i.inhrelid::regclass from pg_catalog.pg_inherits i where i.inhparent = 'public.meaning_vectors'::regclass
  loop
    execute format('alter table %s set (vacuum_index_cleanup = on)', v_partition);
  end loop;
end;
$$;
