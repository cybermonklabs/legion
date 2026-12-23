-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index: without it
-- dispatch_reread_document_citations walks block_refs for a document's block references.
drop index concurrently if exists block_refs_to_document;
