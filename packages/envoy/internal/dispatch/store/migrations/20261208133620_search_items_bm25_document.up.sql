-- pgmigrate:non-transactional
-- 20261208133620_search_items_bm25_document.up.sql - the BM25 index over the text of search_items' documents, which the body list of
-- search's keyword half reads for that kind. Why there is one a kind, and what it costs, are
-- 20261208133619_search_items_bm25_issue's.
create index concurrently if not exists search_items_bm25_document
    on search_items using bm25 (text)
    with (text_config = 'english')
    where kind = 'document';
