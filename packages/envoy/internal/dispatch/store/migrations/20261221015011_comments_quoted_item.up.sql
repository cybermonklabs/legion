-- pgmigrate:non-transactional
-- The comments quoting a block of one item, by that item's id (comment_quoted_item,
-- 20261221015005), which comment_list_mark_scope reads on every write that marks a comment: each
-- comment whose scope reads a marked item, the item whose block it quotes among them, is marked
-- too. Without it each such write reads every comment that quotes any block.
--
-- It is a performance index: no constraint and no later migration depends on it. A failed
-- concurrent build leaves an INVALID index of this name on comments, which the runner drops with
-- DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists comments_quoted_item
    on comments (public.comment_quoted_item(replies_to_block)) where replies_to_block is not null;
