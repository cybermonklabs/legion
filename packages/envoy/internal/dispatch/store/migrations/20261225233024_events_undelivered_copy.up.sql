-- pgmigrate:non-transactional
-- Summary repair finds only the terminal records for its verified role and exact source event ids.
-- The build is deferred and concurrent; until it is valid the same predicate remains correct without it.
create index concurrently if not exists events_undelivered_copy
    on public.events ((payload ->> 'role'), (payload ->> 'event_id'))
    where type = 'role.undelivered';
