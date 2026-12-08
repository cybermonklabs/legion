-- pgmigrate:non-transactional
-- 20261208053705_search_items_name_bm25.up.sql — the BM25 index over search_items' names whose
-- scores order the title list search's keyword half fuses beside its body list, built
-- concurrently (api/search_bm25.go, searchBM25ReadSQL). The list reads one partial index a kind
-- (20261208133624_search_items_name_bm25_issue, 20261208133625_search_items_name_bm25_document)
-- and scores what they answer on this one, which no list scans.
--
-- Why a list of its own. An issue's title and a document's name say what the item is about, so a
-- match there should weigh more than one in a body. Within one BM25 index the name is a few words
-- of a longer text, and length normalisation lets a two-word message holding the word score level
-- with an issue titled with it. Fused by rank, an item whose title holds the query takes a place
-- in this list too, so it stands above an item the body list alone holds at the same place.
--
-- What it indexes. search_items.name, which an issue and a document have and a comment, an ask and
-- a message leave empty (store/search_items.go, searchItemSources), so the index is partial on a
-- non-empty name and holds those two kinds alone. It indexes the expression `name || ''` rather
-- than the column so that no scan of a kind's names can choose it, which
-- 20261208053703_search_items_bm25 says why.
--
-- What it costs at boot, why it is exempt from the census's size limit, and what a failed build
-- leaves are 20261206023337_embeddings_cosine_message_block's.
create index concurrently if not exists search_items_name_bm25
    on search_items using bm25 ((name || ''))
    with (text_config = 'english')
    where name <> '';
