-- The four HNSW indexes of production's embeddings, pgvector defaults (m 16, ef_construction 64), as
-- 0072_embeddings_core and 20261206023335/36/37 create them.
create index embeddings_cosine on embeddings using hnsw (embedding vector_cosine_ops)
  where embedding is not null;
create index embeddings_cosine_issue on embeddings using hnsw (embedding vector_cosine_ops)
  where kind = 'issue' and embedding is not null;
create index embeddings_cosine_ask_part on embeddings using hnsw (embedding vector_cosine_ops)
  where kind = 'ask_part' and embedding is not null;
create index embeddings_cosine_message_block on embeddings using hnsw (embedding vector_cosine_ops)
  where kind = 'message_block' and embedding is not null;
