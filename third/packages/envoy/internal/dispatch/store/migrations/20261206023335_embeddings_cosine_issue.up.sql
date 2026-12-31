-- pgmigrate:non-transactional
-- replaces: 20261206023335_embeddings_cosine_issue.up.sql sha256:58878d2ccf940879a40c6bcd62baf266d2f860d4833f4b37bf5bb9056f736351
-- replaces: 20261206023335_embeddings_cosine_issue.up.sql sha256:625043d133d4fbb7529800008048ff771af7a5234a1f2ede1ee7a1bd1fa89488
-- 20261206023335_embeddings_cosine_issue.up.sql — the HNSW index of the issues' vectors alone,
-- which search's issue arm (meaning_issue_candidates) orders by, built concurrently.
create index concurrently if not exists embeddings_cosine_issue
    on embeddings using hnsw (embedding vector_cosine_ops)
    where kind = 'issue' and embedding is not null;
