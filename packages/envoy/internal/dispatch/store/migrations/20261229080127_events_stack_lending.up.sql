-- pgmigrate:non-transactional
-- The log holds millions of events, and few of them copy a row about a GitHub repository.
create index concurrently if not exists events_stack_lending
    on public.events using gin ((jsonb_path_query_array(payload, '$.lending[*].lower') || jsonb_path_query_array(payload, '$.lending[*].lender')) jsonb_path_ops) with (fastupdate = off)
    where type = 'merge_window.stack_lending_changed';
