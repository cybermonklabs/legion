alter table public.meaning_vectors drop column document_bits, drop column comment_bits;
alter table public.meaning_vectors
  alter column embedding_prefix set expression as (public.subvector(embedding, 1, 1024)::public.halfvec(1024)),
  alter column embedding_prefix set not null;
alter table public.meaning_vectors drop column text_repeat;
alter table public.meaning_vectors_default reset (vacuum_index_cleanup);
