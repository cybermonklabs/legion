-- pgmigrate:non-transactional
-- replaces: 20261215080500_comment_block_refs_to_block_range.up.sql sha256:7eb4156f364e35b3a9f985e6e5094f2356ea964e124cee1683bdd050dcdc7cc7
create index concurrently if not exists comment_block_refs_to_block_range on comment_block_refs (to_kind, to_id collate "C")
    where to_kind in ('block', 'comment_block', 'message_block', 'ask_block');
