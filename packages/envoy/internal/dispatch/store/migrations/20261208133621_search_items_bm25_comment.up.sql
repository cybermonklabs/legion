-- pgmigrate:non-transactional
-- 20261208133621_search_items_bm25_comment.up.sql - the BM25 index over the text of search_items' comments, which the body list of
-- search's keyword half reads for that kind. Why there is one a kind, and what it costs, are
-- 20261208133619_search_items_bm25_issue's.
create index concurrently if not exists search_items_bm25_comment
    on search_items using bm25 (text)
    with (text_config = 'english')
    where kind = 'comment';
