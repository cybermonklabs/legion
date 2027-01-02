-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- Plain source and target keys keep mention-suppression probes indexed under row security.
-- squawk-ignore require-concurrent-index-creation
create index message_block_refs_source_target
    on public.message_block_refs (message_id, to_kind, to_id);
