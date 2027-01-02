-- 20270102042500_embeddings_blank_text_has_no_hash.up.sql
--
-- The next migration drops embeddings.embedding. A vector stored before meaning_vectors existed has its copy there only
-- once the fill is done; each later store wrote both. The check stands here because the next migration locks
-- embeddings against every read and so may touch no other table.
do $$
begin
  if exists (select from public.meaning_vectors_fill where not done)
     and exists (select from public.embeddings where embedding is not null) then
    raise exception 'dispatch: the copies of the search vectors are not complete, so embeddings.embedding must stay'
      using hint = 'Run the release before this one until the log says "dispatch: meaning vector fill finished", then upgrade again.';
  end if;
end $$;

-- embedded_hash says that a text has a vector. A server of an older release gave a hash to a blank text too, and left
-- the vector of the text before it in meaning_vectors. Clearing the hash takes that vector with it
-- (meaning_vectors_clear). The next migration drops embeddings.embedding under a lock that no write passes, and this
-- scan would hold that lock for its whole length.
update public.embeddings set embedded_hash = null, model = null, embedded_at = null
 where embedded_hash is not null and text_snapshot !~ '[^[:space:]]';
