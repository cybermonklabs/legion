-- pgmigrate:non-transactional
-- Plain source and target keys keep mention-suppression probes indexed under row security.
create index concurrently if not exists message_block_refs_source_target
    on public.message_block_refs (message_id, to_kind, to_id);
