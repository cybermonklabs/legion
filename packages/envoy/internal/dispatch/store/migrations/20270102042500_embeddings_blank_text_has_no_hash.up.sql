-- 20270102042500_embeddings_blank_text_has_no_hash.up.sql
--
-- embedded_hash says that a text has a vector. A server of an older release gave a hash to a blank text too, and left
-- the vector of the text before it in meaning_vectors. Clearing the hash takes that vector with it
-- (meaning_vectors_clear). The next migration drops embeddings.embedding under a lock that no write passes, and this
-- scan would hold that lock for its whole length.
update public.embeddings set embedded_hash = null, model = null, embedded_at = null
 where embedded_hash is not null and text_snapshot !~ '[^[:space:]]';
