-- pgmigrate:non-transactional
-- A changed block owner must find the workflow tuples to its blocks without reading every other tuple.
create index concurrently if not exists workflow_tuples_block_owner
    on public.workflow_tuples (split_part(to_id, '#', 1) collate "C")
    where to_kind in ('block', 'comment_block', 'ask_block', 'message_block')
      and (split_part(to_id, '#', 1) collate "C") is not null;
