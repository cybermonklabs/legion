do $$
declare
  v_partition regclass;
begin
  for v_partition in
    select i.inhrelid::regclass from pg_catalog.pg_inherits i where i.inhparent = 'public.meaning_vectors'::regclass
  loop
    execute format('alter table %s reset (vacuum_index_cleanup)', v_partition);
  end loop;
end;
$$;
alter table public.meaning_vectors drop column document_bits, drop column comment_bits;
alter table public.meaning_vectors
  alter column embedding_prefix set expression as (public.subvector(embedding, 1, 1024)::public.halfvec(1024)),
  alter column embedding_prefix set not null;
alter table public.meaning_vectors drop column text_repeat;
