-- pgmigrate:non-transactional
-- 20270102031500_embeddings_embedded_model.up.sql
--
-- The index behind the coverage pass's question whether any vector is of another embedding model
-- (embedqueue.foreignRows). It is embeddings_vector_model with one change: a row counts as embedded by
-- embedded_hash, which stands wherever a vector does, and no longer by the vector itself. So it stands on
-- when the column of the vectors goes, which takes embeddings_vector_model with it.
--
-- It ships a release before the statements that need it. On a database whose embeddings is larger than the
-- run builds in place, the background job of a process whose roles include `worker` builds it only once
-- that process serves (store/background-index-builds.md), and without it the pass reads the whole table.
--
-- It is built `concurrently`, outside the runner's transaction, because every stored vector writes
-- embeddings: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on.
create index concurrently if not exists embeddings_embedded_model
    on embeddings (model)
    where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and embedded_hash is not null;
