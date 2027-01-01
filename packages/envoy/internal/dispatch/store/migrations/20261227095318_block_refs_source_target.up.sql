-- pgmigrate:non-transactional
-- Plain source and target keys keep mention-suppression probes indexed under row security.
create index concurrently if not exists block_refs_source_target
    on public.block_refs (artifact_id, to_kind, to_id);
