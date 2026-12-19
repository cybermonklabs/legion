-- pgmigrate:non-transactional
-- 20261219002209_block_refs_to_document.up.sql — the index that finds the block references naming
-- a block of one document.
--
-- dispatch_reread_document_citations (20261219002210) re-reads, when a document is written,
-- renamed or removed, the target of every reference that names a block of it, `<address>#<block>`
-- with to_kind block or document_block. block_refs_to (0121_block_graph) leads by to_kind and
-- to_id, which serves a whole id but not the address before the `#`, and block_refs held 1,303,188
-- rows on 2026-11-28, so without this index each document's insert would walk the table. It is
-- partial, over the block kinds alone, so the other references cost it nothing.
--
-- It is built `concurrently`, outside the runner's transaction, because block_refs is written by
-- every block index of a document: a plain build holds SHARE on it for one read of the table, which
-- blocks those writes until it ends, where a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot; its
-- .down.sql drops it by hand.
create index concurrently if not exists block_refs_to_document on block_refs (split_part(to_id, '#', 1))
	where to_kind in ('block', 'document_block');
