-- pgmigrate:non-transactional
-- replaces: 20261206023337_embeddings_cosine_message_block.up.sql sha256:1ca37508fb912af50df1294377c29cdb2f24ab0d7de78bfe926f46cc50d3c985
-- replaces: 20261206023337_embeddings_cosine_message_block.up.sql sha256:c16873585bb7a87ea5f55bc395014366b706fa966b2dbfb462803ed3bcbcce65
-- 20261206023337_embeddings_cosine_message_block.up.sql — the HNSW index of the message windows'
-- vectors alone, which search's message arm (meaning_message_candidates) orders by, built
-- concurrently.
create index concurrently if not exists embeddings_cosine_message_block
    on embeddings using hnsw (embedding vector_cosine_ops)
    where kind = 'message_block' and embedding is not null;
