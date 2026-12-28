-- pgmigrate:non-transactional
-- Plain source and target keys keep mention-suppression probes indexed under row security.
create index concurrently if not exists ask_block_refs_source_target
    on public.ask_block_refs (ask_id, to_kind, to_id);
