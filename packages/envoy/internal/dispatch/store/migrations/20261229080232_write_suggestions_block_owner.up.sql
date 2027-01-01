-- pgmigrate:non-transactional
-- A changed block owner must find suggestions that name its blocks, also when no node exists for a block. The condition
-- on the owner keeps a search by another column from walking this whole index.
create index concurrently if not exists write_suggestions_block_owner
    on public.write_suggestions (split_part(suggested_id, '#', 1) collate "C") where suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')
        and split_part(suggested_id, '#', 1) collate "C" is not null;
