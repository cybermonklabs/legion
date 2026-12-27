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
-- text_repeat comes first, with a constant default, which writes the catalog alone. The second
-- statement rewrites meaning_vectors and each partition under ACCESS EXCLUSIVE, which every vector
-- write of the five kinds waits for: it runs while no partition has a graph, before the first graph
-- build, so it rewrites only the copies the triggers made. The release before reads neither new
-- column and reads the prefix of the three kinds alone.
set local lock_timeout = '500ms';

alter table public.meaning_vectors add column text_repeat boolean not null default false;

alter table public.meaning_vectors
  -- No reader of this release or the one before reads a document or comment row's prefix.
  -- squawk-ignore ban-drop-not-null
  alter column embedding_prefix drop not null,
  alter column embedding_prefix set expression as (
    case when kind in ('issue', 'ask_part', 'message_block')
         then public.subvector(embedding, 1, 1024)::public.halfvec(1024) end),
  -- The two generated columns make the one rewrite the header weighs: it runs before the first
  -- graph build, over the copies the triggers made.
  -- squawk-ignore adding-field-with-default
  add column document_bits bit(1024) storage main generated always as (
    case when kind = 'document_block' and not text_repeat
         then public.binary_quantize(public.subvector(embedding, 1, 1024))::bit(1024) end) stored,
  -- squawk-ignore adding-field-with-default
  add column comment_bits bit(1024) storage main generated always as (
    case when kind = 'comment_block' and not text_repeat
         then public.binary_quantize(public.subvector(embedding, 1, 1024))::bit(1024) end) stored;
