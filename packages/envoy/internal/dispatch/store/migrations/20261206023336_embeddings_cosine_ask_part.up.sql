-- pgmigrate:non-transactional
-- replaces: 20261206023336_embeddings_cosine_ask_part.up.sql sha256:cb09871515243dce8cd23840869321cb217e818c39ec996760670e72c6293c6b
-- replaces: 20261206023336_embeddings_cosine_ask_part.up.sql sha256:c1144f9f53fefb44a7e29c1b210a3c0d8307f611001f7962e364a6fd4130e2e9
-- 20261206023336_embeddings_cosine_ask_part.up.sql — the HNSW index of the asks' window vectors
-- alone, which search's ask arm (meaning_ask_candidates) and the related-item check's
-- cross-project leg (relatedOtherProjectsSQL) order by, built concurrently.
create index concurrently if not exists embeddings_cosine_ask_part
    on embeddings using hnsw (embedding vector_cosine_ops)
    where kind = 'ask_part' and embedding is not null;
