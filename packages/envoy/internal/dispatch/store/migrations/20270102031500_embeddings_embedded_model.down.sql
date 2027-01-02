-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. The coverage pass of this release does not read the index.
drop index concurrently if exists embeddings_embedded_model;
