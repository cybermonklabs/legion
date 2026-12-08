-- pgmigrate:non-transactional
-- 20261208133625_search_items_name_bm25_document.up.sql - the BM25 index over the names of search_items' documents, which the title list
-- of search's keyword half reads for that kind, as the body list reads one index a kind
-- (20261208133619_search_items_bm25_issue says why). Its hits are ordered together by their scores on
-- 20261208053705_search_items_name_bm25, the index over every name, which no list scans.
create index concurrently if not exists search_items_name_bm25_document
    on search_items using bm25 (name)
    with (text_config = 'english')
    where kind = 'document' and name <> '';
