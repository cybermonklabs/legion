-- 20270102061000_embeddings_blank_text_has_no_hash.up.sql
--
-- The next migration drops embeddings.embedding, and a vector that stands there alone would go with it. These checks
-- stand here because the next migration locks embeddings against every read: it may touch no other table and scan
-- nothing.
do $$
declare
  v_uncopied bigint;
begin
  if exists (select from public.meaning_vectors_fill where not done)
     and exists (select from public.embeddings where embedding is not null) then
    raise exception 'dispatch: the copies of the search vectors are not complete, so embeddings.embedding must stay'
      using hint = 'Run the release before this one until the log says "dispatch: meaning vector fill finished", then upgrade again.';
  end if;
  -- meaning_vectors_owner answers nothing for an owner that is deleted or has no project. Its texts have no copy on
  -- purpose, because no search may find them. It reads tables for each text, so it is asked last. The join reads every
  -- row and leaves the texts out, which are gigabytes. Each row that is left looks up its own by the key.
  with uncopied as materialized (
    select e.kind, e.id from public.embeddings e
     where e.embedding is not null and e.embedded_hash is not null
       and not exists (select from public.meaning_vectors v where v.kind = e.kind and v.id = e.id and v.model = e.model)
  )
  select count(*) into v_uncopied from uncopied u
   where (select e.text_snapshot from public.embeddings e where e.kind = u.kind and e.id = u.id) ~ '[^[:space:]]'
     and exists (select from public.meaning_vectors_owner(u.kind, u.id));
  if v_uncopied > 0 then
    raise exception 'dispatch: % search vectors stand in embeddings.embedding alone, so the column must stay', v_uncopied
      using hint = 'On the release before this one, call public.meaning_vectors_owner_copy(kind, split_part(id, ''#'', 1), id) for each of them, then upgrade again.';
  end if;
end $$;

-- embedded_hash says that a text has a vector. A server of an older release gave a hash to a blank text too, and left
-- the vector of the text before it in meaning_vectors. Clearing the hash takes that vector with it
-- (meaning_vectors_clear). The next migration drops embeddings.embedding under a lock that no write passes, and this
-- scan would hold that lock for its whole length.
update public.embeddings set embedded_hash = null, model = null, embedded_at = null
 where embedded_hash is not null and text_snapshot !~ '[^[:space:]]';

-- The next migration adds embeddings_vector_whole unproven and drops the column, and the one after it proves the
-- check. A row that breaks the check would stop the release there, with the column gone.
do $$
declare
  v_half bigint;
begin
  select count(*) into v_half from public.embeddings where num_nulls(embedded_hash, model, embedded_at) not in (0, 3);
  if v_half > 0 then
    raise exception 'dispatch: % rows of embeddings have some of embedded_hash, model and embedded_at and not all three', v_half
      using hint = 'On the release before this one, set all three or none of them in each such row, then upgrade again.';
  end if;
end $$;
