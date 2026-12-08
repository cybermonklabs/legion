-- pgmigrate:non-transactional
-- 20261208133619_search_items_bm25_issue.up.sql - the BM25 index over the text of search_items' issues, one of the five, one a
-- kind, that the body list of search's keyword half reads (api/search_bm25.go, searchBM25ReadSQL).
--
-- Why one a kind. The body list holds the best contracts.SearchKindDepth matches of each kind the
-- search asks for. One index over every kind answers its best matches whatever their kind, and a
-- kind it holds few of among a common word's matches is then filtered out row by row: on a corpus
-- of 74,500 items where every item held the words, reading 100 asks through it read and dropped
-- 72,400 other rows and took 440 ms, where this index answers them in its first 100. Each index is
-- partial on its kind, so a query names it by name, as a partial bm25 index needs (to_bm25query's
-- second argument), and repeats its predicate.
--
-- Its scores are on its own kind's corpus statistics, so the read orders the five lists' hits
-- together by their scores on 20261208053703_search_items_bm25, the index over every kind
-- (searchBM25ReadSQL), which no list scans.
--
-- What it costs at boot, why it is exempt from the census's size limit, and what a failed build
-- leaves are 20261206023337_embeddings_cosine_message_block's.
create index concurrently if not exists search_items_bm25_issue
    on search_items using bm25 (text)
    with (text_config = 'english')
    where kind = 'issue';
