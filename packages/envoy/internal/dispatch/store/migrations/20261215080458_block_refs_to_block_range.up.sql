-- pgmigrate:non-transactional
-- replaces: 20261215080458_block_refs_to_block_range.up.sql sha256:528f18e5938a6ece02d9a6ededcad1f8d2134d94e78e52e281d24468e05cc21d
create index concurrently if not exists block_refs_to_block_range on block_refs (to_kind, to_id collate "C")
    where to_kind in ('block', 'comment_block', 'message_block', 'ask_block');
